package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/sirupsen/logrus"
	"github.com/ymg2006/rustdesk-api/v2/config"
	"github.com/ymg2006/rustdesk-api/v2/model"
	"golang.org/x/oauth2"
)

func TestOauthTransactionCopiesAndAbsoluteDeadline(t *testing.T) {
	os := &OauthService{}
	const key = "fixture-transaction"
	item := &OauthCacheItem{Action: OauthActionTypeLogin}
	os.SetOauthCache(key, item, OauthTransactionTTL)
	t.Cleanup(func() { os.DeleteOauthCache(key) })
	deadline := item.ExpiresAt
	item.UserId = 99
	if os.GetOauthCache(key).UserId != 0 {
		t.Fatal("caller mutated shared transaction")
	}
	copy := os.GetOauthCache(key)
	copy.UserId = 7
	if os.GetOauthCache(key).UserId != 0 {
		t.Fatal("reader mutated shared transaction")
	}
	os.SetOauthCache(key, copy, OauthTransactionTTL)
	if os.GetOauthCache(key).ExpiresAt != deadline {
		t.Fatal("callback extended transaction lifetime")
	}
	copy.ExpiresAt = time.Now().Add(-time.Second).Unix()
	os.SetOauthCache(key, copy, 0)
	if os.GetOauthCache(key) != nil {
		t.Fatal("expired transaction returned before timer cleanup")
	}
	os.RememberCompletion(key, "fixture-session")
	t.Cleanup(func() { os.ForgetCompletion(key) })
	if !os.CanResumeCompletion(key, "fixture-session") || os.CanResumeCompletion(key, "another-session") {
		t.Fatal("receipt not bound to issued cookie")
	}
	v, _ := oauthReceipts.Load(key)
	receipt := *v.(*oauthReceipt)
	receipt.ExpiresAt = time.Now().Add(-time.Second).Unix()
	oauthReceipts.Store(key, &receipt)
	if os.CanResumeCompletion(key, "fixture-session") {
		t.Fatal("expired receipt allowed")
	}
}

func TestOauthProvidersWithoutIDTokensRemainCompatible(t *testing.T) {
	oldConfig, oldLog := Config, Logger
	Config, Logger = &config.Config{}, logrus.New()
	t.Cleanup(func() { Config, Logger = oldConfig, oldLog })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/token" {
			_, _ = w.Write([]byte(`{"access_token":"fixture-token","token_type":"Bearer"}`))
		} else {
			_, _ = w.Write([]byte(`{"id":42,"login":"github-user","username":"linuxdo-user","email":"user@example.test"}`))
		}
	}))
	defer server.Close()
	provider := (&oidc.ProviderConfig{UserInfoURL: server.URL + "/user"}).NewProvider(context.Background())
	cfg := &oauth2.Config{ClientID: "fixture", ClientSecret: "fixture", Endpoint: oauth2.Endpoint{TokenURL: server.URL + "/token"}}
	for _, data := range []interface{}{&model.GithubUser{}, &model.LinuxdoUser{}} {
		if err, _ := (&OauthService{}).callbackBase(cfg, provider, "fixture-code", "", "", data); err != nil {
			t.Fatal(err)
		}
	}
	if err, _ := (&OauthService{}).callbackBase(cfg, provider, "fixture-code", "", "fixture-nonce", &model.OidcUser{}); err == nil {
		t.Fatal("OIDC without ID token accepted")
	}
}
