package main

import (
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/sirupsen/logrus"
	"github.com/ymg2006/rustdesk-api/v2/config"
	"github.com/ymg2006/rustdesk-api/v2/global"
	"github.com/ymg2006/rustdesk-api/v2/model"
	"github.com/ymg2006/rustdesk-api/v2/service"
	"gorm.io/gorm"
)

// Old installations may already have the current schema version while missing
// new upstream tables. Upgrade twice, reopening the database between attempts,
// to verify both the fallback migration and persistence across a restart.
func TestDatabaseUpgradePreservesExistingDataAcrossRestart(t *testing.T) {
	oldDB, oldConfig, oldLog := global.DB, global.Config, global.Logger
	oldServiceDB, oldServiceLog, oldServices := service.DB, service.Logger, service.AllService
	t.Cleanup(func() {
		global.DB, global.Config, global.Logger = oldDB, oldConfig, oldLog
		service.DB, service.Logger, service.AllService = oldServiceDB, oldServiceLog, oldServices
	})
	global.Config = config.Config{Gorm: config.Gorm{Type: config.TypeSqlite}}
	global.Logger = logrus.New()
	service.Logger = global.Logger
	service.AllService = &service.Service{}
	dbPath := filepath.Join(t.TempDir(), "upgrade.db")
	for restart := 0; restart < 2; restart++ {
		db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		global.DB, service.DB = db, db
		if restart == 0 {
			if err := db.AutoMigrate(&model.Version{}, &model.User{}, &model.AppRelease{}); err != nil {
				t.Fatal(err)
			}
			admin := true
			for _, row := range []interface{}{
				&model.Version{Version: DatabaseVersion},
				&model.User{Username: "legacy-admin", Role: "user", IsAdmin: &admin},
				&model.User{Username: "regular-user", Role: "user"},
				&model.AppRelease{Version: "retained-release", Platform: "windows", Status: 1},
			} {
				if err := db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := DatabaseAutoUpdate(); err != nil {
			t.Fatalf("restart %d: %v", restart, err)
		}
		service.AllService.MigrateUserRoles()
		service.AllService.EnsureAtLeastOneAdmin()
		admin := service.AllService.UserService.InfoById(1)
		if admin.Username != "legacy-admin" || admin.Role != "admin" || !service.AllService.UserService.IsAdmin(admin) {
			t.Fatalf("restart %d changed admin: %#v", restart, admin)
		}
		if user := service.AllService.UserService.InfoById(2); user.Role != "user" {
			t.Fatalf("regular user was promoted: %#v", user)
		}
		var count int64
		if err := db.Model(&model.AppRelease{}).Where("version = ?", "retained-release").Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("release data lost: count=%d, error=%v", count, err)
		}
		for _, row := range []interface{}{&model.AccountOpLog{}, &model.AddressBookOpLog{}, &model.SystemSetting{}, &model.ServerNode{}, &model.PunchDirectOk{}} {
			if !db.Migrator().HasTable(row) {
				t.Fatalf("missing upstream table %T", row)
			}
		}
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		if err := sqlDB.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
