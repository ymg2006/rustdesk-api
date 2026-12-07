package router

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	jwtlib "github.com/golang-jwt/jwt/v5"
	"github.com/ymg2006/rustdesk-api/v2/global"
	"github.com/ymg2006/rustdesk-api/v2/lib/jwt"
	"github.com/ymg2006/rustdesk-api/v2/lib/lock"
	"github.com/ymg2006/rustdesk-api/v2/model"
	"github.com/ymg2006/rustdesk-api/v2/service"
	"github.com/ymg2006/rustdesk-api/v2/utils"
	"gorm.io/gorm"
)

// Real discovery, RS256/JWKS, code exchange, PKCE and UserInfo over loopback HTTP.
// No production settings, credentials or identity-provider accounts are used.
type oidcFixture struct {
	server                 *httptest.Server
	key                    *rsa.PrivateKey
	nonce, challenge, mode string
	mu                     sync.Mutex
	exchanges              int
}

func newOIDCFixture(t *testing.T) *oidcFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &oidcFixture{key: key}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"issuer": f.server.URL, "authorization_endpoint": f.server.URL + "/authorize",
				"token_endpoint": f.server.URL + "/token", "userinfo_endpoint": f.server.URL + "/userinfo",
				"jwks_uri": f.server.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"},
			})
		case "/jwks":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"keys": []interface{}{map[string]string{
				"kty": "RSA", "use": "sig", "kid": "fixture", "alg": "RS256",
				"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
			}}})
		case "/token":
			_ = r.ParseForm()
			f.mu.Lock()
			f.exchanges++
			f.mu.Unlock()
			hash := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if f.mode == "exchange" || r.Form.Get("code") != "fixture-code" ||
				base64.RawURLEncoding.EncodeToString(hash[:]) != f.challenge || f.mode == "pkce" {
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"sensitive-provider-detail"}`))
				return
			}
			claims := jwtlib.MapClaims{"iss": f.server.URL, "aud": "fixture-client", "sub": "subject-1",
				"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": f.nonce}
			accessHash := sha256.Sum256([]byte("fixture-access"))
			claims["at_hash"] = base64.RawURLEncoding.EncodeToString(accessHash[:len(accessHash)/2])
			switch f.mode {
			case "issuer":
				claims["iss"] = "https://wrong.example"
			case "audience":
				claims["aud"] = "wrong-client"
			case "expired":
				claims["exp"] = time.Now().Add(-time.Hour).Unix()
			case "nonce":
				claims["nonce"] = "wrong-nonce"
			case "empty-sub":
				claims["sub"] = ""
			case "access-hash":
				claims["at_hash"] = "invalid-access-token-hash"
			case "missing-nonce":
				delete(claims, "nonce")
			}
			token := jwtlib.NewWithClaims(jwtlib.SigningMethodRS256, claims)
			token.Header["kid"] = "fixture"
			signed, _ := token.SignedString(key)
			if f.mode == "signature" {
				signed += "corrupt"
			}
			data := map[string]interface{}{"access_token": "fixture-access", "token_type": "Bearer", "expires_in": 3600, "id_token": signed}
			if f.mode == "missing-id-token" {
				delete(data, "id_token")
			}
			_ = json.NewEncoder(w).Encode(data)
		case "/userinfo":
			if f.mode == "userinfo" {
				w.WriteHeader(503)
				_, _ = w.Write([]byte(`{"sub":"subject-1"}`))
				return
			}
			if f.mode == "invalid-json" {
				_, _ = w.Write([]byte(`{`))
				return
			}
			sub := "subject-1"
			if f.mode == "subject" {
				sub = "other-subject"
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"sub": sub, "name": "Fixture User",
				"preferred_username": "admin", "email": "fixture@example.test", "email_verified": true})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func oidcRouter(t *testing.T, autoRegister bool) (*gin.Engine, *gorm.DB, *oidcFixture) {
	g, db := compatibilityRouter(t)
	if err := db.AutoMigrate(&model.Oauth{}, &model.UserThird{}, &model.LoginLog{}, &model.Group{}); err != nil {
		t.Fatal(err)
	}
	oldJWT, oldLock := service.Jwt, service.Lock
	service.Jwt = jwt.NewJwt("", time.Hour)
	service.Lock = lock.NewLocal()
	t.Cleanup(func() { service.Jwt, service.Lock = oldJWT, oldLock })
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	g.LoadHTMLGlob("resources/templates/*.html")
	f := newOIDCFixture(t)
	pkce := true
	if err := db.Create(&model.Oauth{Op: "fixture", OauthType: model.OauthTypeOidc, Issuer: f.server.URL,
		ClientId: "fixture-client", ClientSecret: "fixture-secret", AutoRegister: &autoRegister,
		PkceEnable: &pkce, PkceMethod: model.PKCEMethodS256}).Error; err != nil {
		t.Fatal(err)
	}
	return g, db, f
}

func beginOIDC(t *testing.T, g *gin.Engine, f *oidcFixture, client bool) string {
	t.Helper()
	path := "/api/admin/oidc/auth"
	if client {
		path = "/api/oidc/auth"
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", path, strings.NewReader(`{"op":"fixture","deviceInfo":{"type":"desktop","os":"windows"}}`))
	r.Header.Set("Content-Type", "application/json")
	g.ServeHTTP(w, r)
	var result map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !client {
		result = result["data"].(map[string]interface{})
	}
	state := result["code"].(string)
	u, err := url.Parse(result["url"].(string))
	if err != nil {
		t.Fatal(err)
	}
	f.nonce, f.challenge = u.Query().Get("nonce"), u.Query().Get("code_challenge")
	if f.nonce == "" || f.challenge == "" || u.Query().Get("code_challenge_method") != "S256" {
		t.Fatal("Missing nonce/PKCE")
	}
	if result["expires_in"] != float64(service.OauthTransactionTTL) {
		t.Fatal("missing server lifetime")
	}
	t.Cleanup(func() { service.AllService.OauthService.DeleteOauthCache(state) })
	return state
}

func oidcRequest(g *gin.Engine, path, cookie string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("User-Agent", "web-compatibility-test")
	r.Header.Set("X-Forwarded-Proto", "https")
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: "access_token", Value: cookie})
	}
	g.ServeHTTP(w, r)
	return w
}

func TestOIDCCallbackCompletionCookieAndAuthorization(t *testing.T) {
	for _, role := range []string{"admin", "user"} {
		t.Run(role, func(t *testing.T) {
			g, db, f := oidcRouter(t, false)
			seedWebSession(t, db, 2, role, "local-recovery")
			if err := service.AllService.OauthService.BindOauthUser(2, &model.OauthUser{OpenId: "subject-1"}, "fixture"); err != nil {
				t.Fatal(err)
			}
			state := beginOIDC(t, g, f, false)
			// Reproduce the original missing-cookie response before completion.
			if res := webRequest(t, g, "GET", "/api/admin/user/current", "", ""); res.Code != 401 {
				t.Fatal(res)
			}
			callback := oidcRequest(g, "/api/oidc/callback?state="+state+"&code=fixture-code", "")
			if callback.Code != 302 || callback.Header().Get("Location") != "/_admin/#/auth/complete" {
				t.Fatalf("callback did not select completion: %d", callback.Code)
			}
			query := oidcRequest(g, "/api/admin/oidc/auth-query?code="+state, "")
			cookies := query.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("No cookie: %s", query.Body.String())
			}
			cookie := cookies[0]
			if cookie.Name != "access_token" || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" || cookie.Domain != "" || cookie.MaxAge <= 0 {
				t.Fatal("incorrect cookie attributes")
			}
			if strings.Contains(query.Body.String(), cookie.Value) {
				t.Fatal("session exposed to JavaScript")
			}
			if res := webRequest(t, g, "GET", "/api/admin/user/current", "", cookie.Value); res.Code != 0 {
				t.Fatal(res)
			}
			res := webRequest(t, g, "GET", "/api/admin/user/list", "", cookie.Value)
			if (role == "admin" && res.Code != 0) || (role == "user" && res.Code != 403) {
				t.Fatal("role boundary changed")
			}
			if len(oidcRequest(g, "/api/admin/oidc/auth-query?code="+state, "").Result().Cookies()) != 0 {
				t.Fatal("transaction replay")
			}
			// Reload retries must return the very same session, proven by its cookie.
			resumed := oidcRequest(g, "/api/admin/oidc/auth-query?code="+state, cookie.Value).Result().Cookies()
			if len(resumed) != 1 || resumed[0].Value != cookie.Value {
				t.Fatal("could not resume completed transaction")
			}
			if len(oidcRequest(g, "/api/admin/oidc/auth-query?code="+state, "local-recovery").Result().Cookies()) != 0 {
				t.Fatal("unrelated session resumed transaction")
			}
			if res := webRequest(t, g, "POST", "/api/admin/logout", "", cookie.Value); res.Code != 0 {
				t.Fatal(res)
			}
			if res := webRequest(t, g, "GET", "/api/admin/user/current", "", cookie.Value); res.Code != 401 {
				t.Fatal("logout failed")
			}
			if len(oidcRequest(g, "/api/admin/oidc/auth-query?code="+state, cookie.Value).Result().Cookies()) != 0 {
				t.Fatal("revoked session resumed")
			}
		})
	}
}

func TestOIDCRegistrationBindingAndDuplicates(t *testing.T) {
	for _, auto := range []bool{false, true} {
		t.Run(fmt.Sprint(auto), func(t *testing.T) {
			g, db, f := oidcRouter(t, auto)
			seedWebSession(t, db, 1, "admin", "local-admin")
			state := beginOIDC(t, g, f, false)
			w := oidcRequest(g, "/api/oidc/callback?state="+state+"&code=fixture-code", "")
			if !auto {
				if w.Header().Get("Location") != "/_admin/#/oauth/bind/"+state {
					t.Fatal("explicit binding route missing")
				}
				info := webRequest(t, g, "GET", "/api/admin/oauth/info?code="+state, "", "local-admin")
				data, _ := json.Marshal(info.Data)
				for _, secret := range []string{"nonce", "verifier", "open_id"} {
					if strings.Contains(string(data), secret) {
						t.Fatal("binding leaks identity credentials")
					}
				}
				if res := webRequest(t, g, "POST", "/api/admin/oauth/bindConfirm", `{"code":"`+state+`"}`, "local-admin"); res.Code != 0 {
					t.Fatal(res)
				}
				if res := webRequest(t, g, "POST", "/api/admin/oauth/bindConfirm", `{"code":"`+state+`"}`, "local-admin"); res.Code == 0 {
					t.Fatal("binding replay")
				}
				if res := webRequest(t, g, "POST", "/api/admin/oauth/unbind", `{"op":"fixture"}`, "local-admin"); res.Code != 0 {
					t.Fatal(res)
				}
			} else {
				user := service.AllService.UserService.InfoByOauthId("fixture", "subject-1")
				if user == nil || user.Id == 1 || user.Role != "user" || user.GroupId != 1 {
					t.Fatal("registration changed local admin")
				}
				// Existing usernames get a distinct ordinary account; no role is taken from claims.
				if user.Username == "local-admin" {
					t.Fatal("username collision")
				}
				if err := service.AllService.OauthService.UnBindOauthUser(user.Id, "fixture"); err != nil {
					t.Fatal(err)
				}
				for _, verified := range []bool{false, true} {
					err, _ := service.AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "duplicate", Email: "FIXTURE@example.test", VerifiedEmail: verified}, "fixture")
					if err == nil || err.Error() != "OauthExplicitBindingRequired" {
						t.Fatal("implicit email linking allowed")
					}
				}
			}
		})
	}
}

func TestOIDCRejectsInvalidProviderResponses(t *testing.T) {
	for _, mode := range []string{"exchange", "pkce", "missing-id-token", "signature", "issuer", "audience", "expired", "nonce", "missing-nonce", "access-hash", "userinfo", "invalid-json", "subject", "empty-sub"} {
		t.Run(mode, func(t *testing.T) {
			g, _, f := oidcRouter(t, true)
			f.mode = mode
			state := beginOIDC(t, g, f, false)
			w := oidcRequest(g, "/api/oidc/callback?state="+state+"&code=fixture-code", "")
			if w.Header().Get("Location") != "/_admin/#/auth/complete" {
				t.Fatal("failure did not reach completion UI")
			}
			query := oidcRequest(g, "/api/admin/oidc/auth-query?code="+state, "")
			if len(query.Result().Cookies()) != 0 || !strings.Contains(query.Body.String(), "OauthFailed") {
				t.Fatal("invalid identity accepted")
			}
			if strings.Contains(query.Body.String(), "sensitive-provider-detail") {
				t.Fatal("provider detail leaked")
			}
		})
	}
}

func TestOIDCTransactionExpiryCancellationAndConcurrentConsumption(t *testing.T) {
	g, db, f := oidcRouter(t, true)
	seedWebSession(t, db, 2, "user", "ordinary")
	for _, disabled := range []bool{false, true} {
		state := beginOIDC(t, g, f, false)
		item := service.AllService.OauthService.GetOauthCache(state)
		item.UserId = 2
		if disabled {
			db.Model(&model.User{}).Where("id = ?", 2).Update("status", model.COMMON_STATUS_DISABLED)
		} else {
			item.ExpiresAt = time.Now().Add(-time.Second).Unix()
		}
		service.AllService.OauthService.SetOauthCache(state, item, 0)
		if len(oidcRequest(g, "/api/admin/oidc/auth-query?code="+state, "").Result().Cookies()) != 0 {
			t.Fatal("expired/disabled login allowed")
		}
	}
	db.Model(&model.User{}).Where("id = ?", 2).Update("status", model.COMMON_STATUS_ENABLE)
	state := beginOIDC(t, g, f, false)
	item := service.AllService.OauthService.GetOauthCache(state)
	item.UserId = 2
	service.AllService.OauthService.SetOauthCache(state, item, 0)
	var wg sync.WaitGroup
	results := make(chan bool, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- len(oidcRequest(g, "/api/admin/oidc/auth-query?code="+state, "").Result().Cookies()) == 1
		}()
	}
	wg.Wait()
	close(results)
	count := 0
	for ok := range results {
		if ok {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%d sessions issued for one transaction", count)
	}
	state = beginOIDC(t, g, f, false)
	if res := webRequest(t, g, "POST", "/api/admin/oidc/cancel", `{"code":"`+state+`"}`, ""); res.Code != 0 {
		t.Fatal(res)
	}
	if service.AllService.OauthService.GetOauthCache(state) != nil {
		t.Fatal("cancelled transaction persisted")
	}
	state = beginOIDC(t, g, f, false)
	_ = oidcRequest(g, "/api/oidc/callback?state="+state+"&error=access_denied", "")
	if len(oidcRequest(g, "/api/admin/oidc/auth-query?code="+state, "").Result().Cookies()) != 0 {
		t.Fatal("cancelled login accepted")
	}
}

func TestOIDCDesktopMobileCompatibilityAndCallbackReplay(t *testing.T) {
	g, _, f := oidcRouter(t, true)
	service.Jwt = jwt.NewJwt("fixture-server-key", time.Hour)
	state := beginOIDC(t, g, f, true)
	_ = oidcRequest(g, "/api/oidc/callback?state="+state+"&code=fixture-code", "")
	_ = oidcRequest(g, "/api/oidc/callback?state="+state+"&code=fixture-code", "")
	f.mu.Lock()
	exchanges := f.exchanges
	f.mu.Unlock()
	if exchanges != 1 {
		t.Fatal("callback exchanged twice")
	}
	if len(oidcRequest(g, "/api/admin/oidc/auth-query?code="+state, "").Result().Cookies()) != 0 {
		t.Fatal("client transaction used as admin")
	}
	w := oidcRequest(g, "/api/oidc/auth-query?code="+state, "")
	var result struct {
		AccessToken string `json:"access_token"`
		Type        string `json:"type"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.AccessToken == "" || result.Type != "access_token" {
		t.Fatal("native client contract changed")
	}
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("client token contract changed")
	}
	// hbbs accepts HS256 with the shared API key, user_id and exp, not the provider's RS256 token.
	var claims struct {
		UserID uint32 `json:"user_id"`
		jwtlib.RegisteredClaims
	}
	parsed, err := jwtlib.ParseWithClaims(result.AccessToken, &claims, func(token *jwtlib.Token) (interface{}, error) {
		return []byte("fixture-server-key"), nil
	}, jwtlib.WithValidMethods([]string{"HS256"}), jwtlib.WithExpirationRequired())
	if err != nil || !parsed.Valid || claims.UserID == 0 {
		t.Fatal("OIDC login did not return the hbbs JWT contract")
	}
}

func TestOIDCRejectsInvalidPersistedPKCEMethod(t *testing.T) {
	g, db, f := oidcRouter(t, true)
	if err := db.Model(&model.Oauth{}).Where("op = ?", "fixture").Update("pkce_method", "S512").Error; err != nil {
		t.Fatal(err)
	}
	if err, _, _, _, _ := service.AllService.OauthService.BeginAuth("fixture"); err == nil {
		t.Fatal("invalid PKCE method silently disabled the challenge")
	}
	if err := db.Model(&model.Oauth{}).Where("op = ?", "fixture").Update("pkce_method", "").Error; err != nil {
		t.Fatal(err)
	}
	_ = beginOIDC(t, g, f, false) // Older records with an empty method still use S256.
}

func TestOIDCUsernameAndLocalPasswordRemainIndependent(t *testing.T) {
	g, db, _ := oidcRouter(t, true)
	u := &model.User{Username: "admin", Password: "fixture-password", Role: "admin", GroupId: 7}
	if err := service.AllService.UserService.Create(u); err != nil {
		t.Fatal(err)
	}
	err, registered := service.AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "new-sub", Username: "admin", Email: "new@example.test"}, "fixture")
	if err != nil || registered.Id == u.Id || registered.Username == u.Username || registered.Role != "user" {
		t.Fatal("username merged")
	}
	local := service.AllService.UserService.InfoByUsernamePassword("admin", "fixture-password")
	if local.Id != u.Id || local.Role != "admin" || local.GroupId != 7 {
		t.Fatal("recovery account changed")
	}
	var count int64
	db.Model(&model.User{}).Count(&count)
	if count != 2 {
		t.Fatal("unexpected accounts")
	}
	if ok, _, _ := utils.VerifyPassword(local.Password, "fixture-password"); !ok {
		t.Fatal("local password lost")
	}
	oldLimiter := global.LoginLimiter
	global.LoginLimiter = utils.NewLoginLimiter(utils.SecurityPolicy{CaptchaThreshold: -1})
	t.Cleanup(func() { global.LoginLimiter = oldLimiter })
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/admin/login", strings.NewReader(`{"username":"admin","password":"fixture-password","platform":"windows"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "web-compatibility-test")
	g.ServeHTTP(w, r)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].Secure {
		t.Fatal("local plaintext login cookie changed")
	}
	if res := webRequest(t, g, "GET", "/api/admin/user/current", "", cookies[0].Value); res.Code != 0 {
		t.Fatal("local recovery login failed")
	}
}

func TestOIDCExplicitBindingCallbackAndProviderIsolation(t *testing.T) {
	g, db, f := oidcRouter(t, false)
	seedWebSession(t, db, 1, "admin", "local-admin")
	seedWebSession(t, db, 2, "user", "ordinary-user")
	res := webRequest(t, g, "POST", "/api/admin/oauth/bind", `{"op":"fixture"}`, "local-admin")
	if res.Code != 0 {
		t.Fatal(res)
	}
	data := res.Data.(map[string]interface{})
	state := data["code"].(string)
	defer service.AllService.OauthService.DeleteOauthCache(state)
	auth, _ := url.Parse(data["url"].(string))
	f.nonce, f.challenge = auth.Query().Get("nonce"), auth.Query().Get("code_challenge")
	if len(oidcRequest(g, "/api/admin/oidc/auth-query?code="+state, "").Result().Cookies()) != 0 {
		t.Fatal("binding transaction issued login cookie")
	}
	w := oidcRequest(g, "/api/oidc/callback?state="+state+"&code=fixture-code", "")
	if w.Code != 200 || service.AllService.UserService.InfoByOauthId("fixture", "subject-1").Id != 1 {
		t.Fatal("explicit binding failed")
	}
	if err := service.AllService.OauthService.BindOauthUser(2, &model.OauthUser{OpenId: "subject-1"}, "fixture"); err == nil {
		t.Fatal("identity rebound to another account")
	}
	if service.AllService.OauthService.GetOauthCache(state) != nil {
		t.Fatal("binding callback not consumed")
	}
	if err := db.Create(&model.Oauth{Op: "another-provider", OauthType: model.OauthTypeOidc}).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.AllService.OauthService.BindOauthUser(2, &model.OauthUser{OpenId: "subject-1"}, "another-provider"); err != nil {
		t.Fatal("provider namespaces merged")
	}
	if res := webRequest(t, g, "POST", "/api/admin/oauth/unbind", `{"op":"fixture"}`, "local-admin"); res.Code != 0 {
		t.Fatal(res)
	}
	if service.AllService.UserService.InfoByOauthId("fixture", "subject-1") != nil {
		t.Fatal("unbind failed")
	}
	if service.AllService.UserService.InfoByOauthId("another-provider", "subject-1").Id != 2 {
		t.Fatal("unbind affected another provider")
	}
}

func TestOIDCGoogleAdapterUsesValidatedCompletion(t *testing.T) {
	g, db, f := oidcRouter(t, true)
	if err := db.Model(&model.Oauth{}).Where("op = ?", "fixture").Update("oauth_type", model.OauthTypeGoogle).Error; err != nil {
		t.Fatal(err)
	}
	state := beginOIDC(t, g, f, false)
	_ = oidcRequest(g, "/api/oidc/callback?state="+state+"&code=fixture-code", "")
	if len(oidcRequest(g, "/api/admin/oidc/auth-query?code="+state, "").Result().Cookies()) != 1 {
		t.Fatal("Google OIDC adapter did not complete")
	}
}

func TestOIDCWaitingExpiredAccountsAndInvalidState(t *testing.T) {
	g, db, f := oidcRouter(t, false)
	seedWebSession(t, db, 2, "user", "ordinary-user")
	if err := service.AllService.OauthService.BindOauthUser(2, &model.OauthUser{OpenId: "subject-1"}, "fixture"); err != nil {
		t.Fatal(err)
	}
	state := beginOIDC(t, g, f, false)
	w := oidcRequest(g, "/api/admin/oidc/auth-query?code="+state, "")
	if len(w.Result().Cookies()) != 0 || !strings.Contains(w.Body.String(), `"pending":true`) {
		t.Fatal("waiting transaction treated as a login")
	}
	_ = oidcRequest(g, "/api/oidc/callback?state=unknown&code=fixture-code", "")
	_ = oidcRequest(g, "/api/oidc/callback?code=fixture-code", "")
	f.mu.Lock()
	exchanges := f.exchanges
	f.mu.Unlock()
	if exchanges != 0 {
		t.Fatal("invalid state reached token exchange")
	}
	db.Model(&model.User{}).Where("id = ?", 2).Update("expired_at", time.Now().Add(-time.Hour).Unix())
	_ = oidcRequest(g, "/api/oidc/callback?state="+state+"&code=fixture-code", "")
	if len(oidcRequest(g, "/api/admin/oidc/auth-query?code="+state, "").Result().Cookies()) != 0 {
		t.Fatal("expired account completed login")
	}
}
