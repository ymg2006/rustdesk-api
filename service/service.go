package service

import (
	log "github.com/sirupsen/logrus"
	"github.com/ymg2006/rustdesk-api/v2/config"
	"github.com/ymg2006/rustdesk-api/v2/lib/jwt"
	"github.com/ymg2006/rustdesk-api/v2/lib/lock"
	"github.com/ymg2006/rustdesk-api/v2/model"
	"gorm.io/gorm"
)

type Service struct {
	//AdminService     *AdminService
	//AdminRoleService *AdminRoleService
	*UserService
	*AddressBookService
	*TagService
	*PeerService
	*GroupService
	*OauthService
	*LoginLogService
	*AuditService
	*ShareRecordService
	*ServerCmdService
	*LdapService
	*AppService
	*AppReleaseService
	*DashboardService
	*AlertService
	*NotifyService
	*ClientDownloadService
	*StrategyService
	*ProcessMonitorService
	*ServerStatusService
	*SubscribeService
	*InviteCodeService
	*AnnouncementService
	*AccountOpLogService
	*AddressBookOpLogService
	*LogCleanupService
	*AuditRetentionService
	*StorageRetentionService
	*SettingService
	*PunchExchangeService
	*NodeService
}

type Dependencies struct {
	Config *config.Config
	DB     *gorm.DB
	Logger *log.Logger
	Jwt    *jwt.Jwt
	Lock   *lock.Locker
}

var Config *config.Config
var DB *gorm.DB
var Logger *log.Logger
var Jwt *jwt.Jwt
var Lock lock.Locker

var AllService *Service

func New(c *config.Config, g *gorm.DB, l *log.Logger, j *jwt.Jwt, lo lock.Locker) *Service {
	Config = c
	DB = g
	Logger = l
	Jwt = j
	Lock = lo
	AllService = new(Service)
	AllService.SubscribeService = NewSubscribeService()
	AllService.InviteCodeService = NewInviteCodeService()
	AllService.AnnouncementService = &AnnouncementService{}
	AllService.PunchExchangeService = NewPunchExchangeService()
	// 无状态服务也要显式初始化：虽可对 nil 接收者调用不碰字段的方法，
	// 但那属于依赖巧合，迟早踩坑。
	AllService.SettingService = &SettingService{}
	AllService.AuditRetentionService = &AuditRetentionService{}
	AllService.StorageRetentionService = &StorageRetentionService{}
	AllService.LogCleanupService = &LogCleanupService{}
	AllService.NodeService = &NodeService{}
	return AllService
}

func Paginate(page, pageSize uint) func(db *gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		if page == 0 {
			page = 1
		}
		if pageSize == 0 {
			pageSize = 10
		}
		offset := (page - 1) * pageSize
		return db.Offset(int(offset)).Limit(int(pageSize))
	}
}

func CommonEnable() func(db *gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		return db.Where("status = ?", model.COMMON_STATUS_ENABLE)
	}
}
