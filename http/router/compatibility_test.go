package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/sirupsen/logrus"
	"github.com/ymg2006/rustdesk-api/v2/config"
	"github.com/ymg2006/rustdesk-api/v2/global"
	"github.com/ymg2006/rustdesk-api/v2/http/response"
	"github.com/ymg2006/rustdesk-api/v2/model"
	"github.com/ymg2006/rustdesk-api/v2/service"
	"github.com/ymg2006/rustdesk-api/v2/utils"
	"gorm.io/gorm"
)

// Register both route groups, as the real server does. This catches collisions
// between public client routes and the admin UI routes during upstream merges.
func compatibilityRouter(t *testing.T) (*gin.Engine, *gorm.DB) {
	t.Helper()
	oldDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(filepath.Join("..", "..")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldDir) })
	oldConfig, oldLog := global.Config, global.Logger
	oldValidator := global.Validator
	oldService, oldDB, oldServiceLog, oldServiceConfig := service.AllService, service.DB, service.Logger, service.Config
	t.Cleanup(func() {
		global.Config, global.Logger = oldConfig, oldLog
		global.Validator = oldValidator
		service.AllService, service.DB, service.Logger, service.Config = oldService, oldDB, oldServiceLog, oldServiceConfig
	})
	global.Config = config.Config{}
	global.Logger = logrus.New()
	global.ApiInitValidator()
	service.Logger = global.Logger
	service.Config = &global.Config
	service.AllService = &service.Service{}
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "compatibility.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.AppRelease{}, &model.AccountOpLog{}, &model.ServerCmd{}); err != nil {
		t.Fatal(err)
	}
	service.DB = db
	t.Cleanup(func() {
		sqlDB, _ := db.DB()
		if sqlDB != nil {
			_ = sqlDB.Close()
		}
	})
	gin.SetMode(gin.TestMode)
	g := gin.New()
	Init(g)
	ApiInit(g)
	return g, db
}

func webRequest(t *testing.T, g *gin.Engine, method, path, body, token string) response.Response {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "web-compatibility-test")
	if token != "" {
		r.AddCookie(&http.Cookie{Name: "access_token", Value: token})
	}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("%s %s: HTTP %d: %s", method, path, w.Code, w.Body.String())
	}
	var res response.Response
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("%s: %v: %s", path, err, w.Body.String())
	}
	return res
}

func seedWebSession(t *testing.T, db *gorm.DB, id uint, role, token string) {
	t.Helper()
	u := &model.User{IdModel: model.IdModel{Id: id}, Username: token, Role: role, Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(u).Error; err != nil {
		t.Fatal(err)
	}
	ut := &model.UserToken{UserId: id, Token: token, ExpiredAt: time.Now().Add(time.Hour).Unix(), Fingerprint: utils.Md5("web-compatibility-test")}
	if err := db.Create(ut).Error; err != nil {
		t.Fatal(err)
	}
}

func TestWebRoutesRegisterAndKeepAuthContracts(t *testing.T) {
	g, db := compatibilityRouter(t)
	if path := os.Getenv("RUSTDESK_API_ROUTE_INVENTORY"); path != "" {
		routes := make([]map[string]string, 0)
		for _, r := range g.Routes() {
			routes = append(routes, map[string]string{"Method": r.Method, "Path": r.Path})
		}
		data, err := json.Marshal(routes)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	seedWebSession(t, db, 1, "admin", "admin-session")
	seedWebSession(t, db, 2, "user", "user-session")
	for _, path := range []string{"/api/admin/server/info", "/api/admin/config/admin"} {
		if res := webRequest(t, g, "GET", path, "", ""); res.Code != 0 {
			t.Fatalf("public %s: %#v", path, res)
		}
	}
	for _, path := range []string{"/api/admin/user/list", "/api/admin/node/list", "/api/admin/retention/info"} {
		if res := webRequest(t, g, "GET", path, "", ""); res.Code != 401 {
			t.Fatalf("unauthenticated %s: %#v", path, res)
		}
		if res := webRequest(t, g, "GET", path, "", "user-session"); res.Code != 403 {
			t.Fatalf("unauthorized %s: %#v", path, res)
		}
	}
	if res := webRequest(t, g, "GET", "/api/admin/user/list", "", "admin-session"); res.Code != 0 {
		t.Fatalf("admin session: %#v", res)
	}
	// An insufficient-permission response must not invalidate the user's session.
	var count int64
	db.Model(&model.UserToken{}).Where("token = ?", "user-session").Count(&count)
	if count != 1 {
		t.Fatal("403 removed a valid session")
	}
}

func TestWebReleaseUpdateClearsZeroValuesAndReportsErrors(t *testing.T) {
	g, db := compatibilityRouter(t)
	seedWebSession(t, db, 1, "admin", "admin-session")
	v := &model.AppRelease{Version: "1.0", Platform: "windows", Url: "https://example.test/old", Status: 1, ForceUpdate: 1}
	if err := service.AllService.AppReleaseService.Create(v); err != nil {
		t.Fatal(err)
	}
	// Prime the latest-release cache before editing the same release through HTTP.
	service.AllService.AppReleaseService.Latest("windows")
	body := `{"id":1,"version":"1.0","platform":"windows","url":"","status":1,"force_update":0}`
	if res := webRequest(t, g, "POST", "/api/admin/version/update", body, "admin-session"); res.Code != 0 {
		t.Fatalf("update: %#v", res)
	}
	got, err := service.AllService.AppReleaseService.FindByIdWithError(v.Id)
	if err != nil || got.ForceUpdate != 0 || got.Url != "" {
		t.Fatalf("zero fields not persisted: %#v, %v", got, err)
	}
	if err := db.Migrator().DropTable(&model.AppRelease{}); err != nil {
		t.Fatal(err)
	}
	if res := webRequest(t, g, "GET", "/api/admin/version/list", "", "admin-session"); res.Code != 500 {
		t.Fatalf("database failure must be surfaced: %#v", res)
	}
}

func TestWebStatusTogglePreservesAdminRole(t *testing.T) {
	g, db := compatibilityRouter(t)
	seedWebSession(t, db, 1, "admin", "admin-session")
	seedWebSession(t, db, 2, "admin", "other-admin")
	if res := webRequest(t, g, "POST", "/api/admin/user/set_status", `{"id":2,"status":2}`, "admin-session"); res.Code != 0 {
		t.Fatalf("status update: %#v", res)
	}
	u := service.AllService.UserService.InfoById(2)
	if u.Role != "admin" || u.Status != model.COMMON_STATUS_DISABLED {
		t.Fatalf("status toggle changed role: %#v", u)
	}
	if res := webRequest(t, g, "POST", "/api/admin/user/set_status", `{"id":1,"status":2}`, "admin-session"); res.Code == 0 {
		t.Fatal("super admin was disabled")
	}
}

func TestWebCommandEditUsesExistingHandler(t *testing.T) {
	g, db := compatibilityRouter(t)
	seedWebSession(t, db, 1, "admin", "admin-session")
	seedWebSession(t, db, 2, "user", "user-session")
	cmd := &model.ServerCmd{Cmd: "h", Explain: "original", Target: "21115"}
	if err := db.Create(cmd).Error; err != nil {
		t.Fatal(err)
	}
	body := `{"id":1,"cmd":"h","explain":"updated","target":"21115"}`
	if res := webRequest(t, g, "POST", "/api/admin/rustdesk/cmdUpdate", body, "user-session"); res.Code != 403 {
		t.Fatalf("non-admin command edit: %#v", res)
	}
	if res := webRequest(t, g, "POST", "/api/admin/rustdesk/cmdUpdate", body, "admin-session"); res.Code != 0 {
		t.Fatalf("command edit: %#v", res)
	}
	got := service.AllService.ServerCmdService.Info(cmd.Id)
	if got.Explain != "updated" {
		t.Fatalf("command edit did not persist: %#v", got)
	}
}
