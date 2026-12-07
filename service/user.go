package service

import (
	"errors"
	"math/rand"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"github.com/ymg2006/rustdesk-api/v2/model"
	"github.com/ymg2006/rustdesk-api/v2/utils"
	"gorm.io/gorm"
)

type UserService struct {
}

// InfoById gets user information based on user id
func (us *UserService) InfoById(id uint) *model.User {
	u := &model.User{}
	DB.Where("id = ?", id).First(u)
	return u
}

// InfoByUsername gets user information based on user name
func (us *UserService) InfoByUsername(un string) *model.User {
	u := &model.User{}
	DB.Where("username = ?", un).First(u)
	return u
}

// InfoByEmail retrieves user information based on email address
func (us *UserService) InfoByEmail(email string) *model.User {
	u := &model.User{}
	DB.Where("email = ?", email).First(u)
	return u
}

// InfoByOpenid gets user information based on openid
func (us *UserService) InfoByOpenid(openid string) *model.User {
	u := &model.User{}
	DB.Where("openid = ?", openid).First(u)
	return u
}

// InfoByUsernamePassword gets user information based on username and password
func (us *UserService) InfoByUsernamePassword(username, password string) *model.User {
	if Config.Ldap.Enable {
		u, err := AllService.LdapService.Authenticate(username, password)
		if err == nil {
			return u
		}
		Logger.Errorf("LDAP authentication failed, %v", err)
		Logger.Warn("Fallback to local database")
	}
	u := &model.User{}
	DB.Where("username = ?", username).First(u)
	if u.Id == 0 {
		return u
	}
	ok, newHash, err := utils.VerifyPassword(u.Password, password)
	if err != nil || !ok {
		return &model.User{}
	}
	if newHash != "" {
		DB.Model(u).Update("password", newHash)
		u.Password = newHash
	}
	return u
}

// InfoByAccesstoken gets user information based on accesstoken
// fingerprint is the source fingerprint calculated by the caller (IP+User-Agent hash); passing an empty string means skipping verification
// (Used for client rustauth and public interfaces, these scenarios do not bind sources).
func (us *UserService) InfoByAccessToken(token string, fingerprint string) (*model.User, *model.UserToken) {
	u := &model.User{}
	ut := &model.UserToken{}
	DB.Where("token = ?", token).First(ut)
	if ut.Id == 0 {
		return u, ut
	}
	if ut.ExpiredAt < time.Now().Unix() {
		return u, ut
	}
	// Source fingerprint verification: When the caller provides a fingerprint and the fingerprint also exists in the record, it must be consistent.
	// Otherwise, it will be deemed that the token has been stolen by a different location/different device and will be refused release (you need to log in again).
	if fingerprint != "" && ut.Fingerprint != "" && fingerprint != ut.Fingerprint {
		return u, ut
	}
	DB.Where("id = ?", ut.UserId).First(u)
	return u, ut
}

// GenerateToken Generate token
func (us *UserService) GenerateToken(u *model.User) string {
	if len(Jwt.Key) > 0 {
		return Jwt.GenerateToken(u.Id)
	}
	return utils.Md5(u.Username + time.Now().String())
}

// Login Login
func (us *UserService) Login(u *model.User, llog *model.LoginLog) *model.UserToken {
	token := us.GenerateToken(u)
	// Calculate the source fingerprint (User-Agent only) for subsequent verification of the request source to prevent token theft.
	// Note: IP is not used because under nginx reverse generation/IPv4-IPv6 dual stack, different requests in the same session
	// c.ClientIP() will change, causing the fingerprint to be misjudged as being stolen from another place and rejected (403).
	fp := utils.Md5(llog.UserAgent)
	ut := &model.UserToken{
		UserId:      u.Id,
		Token:       token,
		DeviceUuid:  llog.Uuid,
		DeviceId:    llog.DeviceId,
		ExpiredAt:   us.UserTokenExpireTimestamp(),
		Fingerprint: fp,
	}
	if err := DB.Create(ut).Error; err != nil {
		return nil
	}
	llog.UserTokenId = ut.UserId
	DB.Create(llog)
	if llog.Uuid != "" {
		AllService.PeerService.UuidBindUserId(llog.DeviceId, llog.Uuid, u.Id)
	}
	return ut
}

// CurUser gets the current user
func (us *UserService) CurUser(c *gin.Context) *model.User {
	user, _ := c.Get("curUser")
	u, ok := user.(*model.User)
	if !ok {
		return nil
	}
	return u
}

func (us *UserService) List(page, pageSize uint, where func(tx *gorm.DB)) (res *model.UserList) {
	res = &model.UserList{}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.User{})
	if where != nil {
		where(tx)
	}
	tx.Count(&res.Total)
	tx.Scopes(Paginate(page, pageSize))
	tx.Find(&res.Users)
	return
}

func (us *UserService) ListByIds(ids []uint) (res []*model.User) {
	DB.Where("id in ?", ids).Find(&res)
	return res
}

// ListByGroupId gets the user list based on the group id
func (us *UserService) ListByGroupId(groupId, page, pageSize uint) (res *model.UserList) {
	res = us.List(page, pageSize, func(tx *gorm.DB) {
		tx.Where("group_id = ?", groupId)
	})
	return
}

// ListIdsByGroupId Get the user ID list based on the group ID
func (us *UserService) ListIdsByGroupId(groupId uint) (ids []uint) {
	DB.Model(&model.User{}).Where("group_id = ?", groupId).Pluck("id", &ids)
	return ids

}

// ListIdAndNameByGroupId gets the list of user id and user name based on group id
func (us *UserService) ListIdAndNameByGroupId(groupId uint) (res []*model.User) {
	DB.Model(&model.User{}).Where("group_id = ?", groupId).Select("id, username").Find(&res)
	return res
}

// CheckUserEnable determines whether the user is disabled
func (us *UserService) CheckUserEnable(u *model.User) bool {
	return u.Status == model.COMMON_STATUS_ENABLE
}

// IsUserExpired determines whether the user has expired
func (us *UserService) IsUserExpired(u *model.User) bool {
	return u.ExpiredAt > 0 && u.ExpiredAt < time.Now().Unix()
}

// Create
func (us *UserService) Create(u *model.User) error {
	// The initial username should be formatted, and the username should be unique
	if us.IsUsernameExists(u.Username) {
		return errors.New("UsernameExists")
	}
	u.Username = us.formatUsername(u.Username)
	// Set default role
	if u.Role == "" {
		u.Role = "user"
	}
	var err error
	u.Password, err = utils.EncryptPassword(u.Password)
	if err != nil {
		return err
	}
	res := DB.Create(u).Error
	return res
}

// GetUuidByToken gets uuid based on token and user
func (us *UserService) GetUuidByToken(u *model.User, token string) string {
	ut := &model.UserToken{}
	err := DB.Where("user_id = ? and token = ?", u.Id, token).First(ut).Error
	if err != nil {
		return ""
	}
	return ut.DeviceUuid
}

// Logout -> delete token, unbind uuid
func (us *UserService) Logout(u *model.User, token string) error {
	uuid := us.GetUuidByToken(u, token)
	err := DB.Where("user_id = ? and token = ?", u.Id, token).Delete(&model.UserToken{}).Error
	if err != nil {
		return err
	}
	if uuid != "" {
		AllService.PeerService.UuidUnbindUserId(uuid, u.Id)
	}
	return nil
}

// Delete delete user and oauth information
func (us *UserService) Delete(u *model.User) error {
	// 超级管理员（id=1 的初始账户）不可删除
	if u.Id == 1 {
		return errors.New("The super admin user (id=1) cannot be deleted")
	}
	userCount := us.getAdminUserCount()
	if userCount <= 1 && us.IsAdmin(u) {
		return errors.New("The last admin user cannot be deleted")
	}
	tx := DB.Begin()
	// Delete user
	if err := tx.Delete(u).Error; err != nil {
		tx.Rollback()
		return err
	}
	// Delete associated OAuth information
	if err := tx.Where("user_id = ?", u.Id).Delete(&model.UserThird{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	//  Delete associated ab
	if err := tx.Where("user_id = ?", u.Id).Delete(&model.AddressBook{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	//  Delete associated abc
	if err := tx.Where("user_id = ?", u.Id).Delete(&model.AddressBookCollection{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	//  Delete associated abcr
	if err := tx.Where("user_id = ?", u.Id).Delete(&model.AddressBookCollectionRule{}).Error; err != nil {
		tx.Rollback()
		return err
	}
	tx.Commit()
	// Delete associated peer
	if err := AllService.PeerService.EraseUserId(u.Id); err != nil {
		Logger.Warn("User deleted successfully, but failed to unlink peer.")
		return nil
	}
	return nil
}

// Update update
func (us *UserService) Update(u *model.User) error {
	currentUser := us.InfoById(u.Id)
	// 超级管理员（id=1 的初始账户）必须始终为管理员：若本次更新试图
	// 降级（role 改为非 admin）或禁用（status=disabled），直接拒绝。
	// 注意 Updates 会跳过零值字段：role/status 未传时保持零值，需以
	// "显式改为非 admin / 显式禁用"为准，故仅当字段非空时才判定。
	if u.Id == 1 {
		roleChanged := u.Role != "" && u.Role != "admin"
		statusDisabled := u.Status == model.COMMON_STATUS_DISABLED
		if roleChanged || statusDisabled {
			return errors.New("The super admin user (id=1) cannot be demoted or disabled")
		}
	}
	// 如果当前用户是管理员并且 IsAdmin 不为空，进行检查
	if us.IsAdmin(currentUser) {
		adminCount := us.getAdminUserCount()
		// If this is the only administrator, make sure administrator privileges cannot be disabled or revoked
		if adminCount <= 1 && (!us.IsAdmin(u) || u.Status == model.COMMON_STATUS_DISABLED) {
			return errors.New("The last admin user cannot be disabled or demoted")
		}
	}
	// Updates will skip zero value fields, use UpdateColumn to ensure expired_at can be cleared to 0
	return DB.Model(u).Updates(u).UpdateColumn("expired_at", u.ExpiredAt).Error
}

// FlushToken Clear token
func (us *UserService) FlushToken(u *model.User) error {
	return DB.Where("user_id = ?", u.Id).Delete(&model.UserToken{}).Error
}

// FlushTokenByUuid clears token
func (us *UserService) FlushTokenByUuid(uuid string) error {
	return DB.Where("device_uuid = ?", uuid).Delete(&model.UserToken{}).Error
}

// FlushTokenByUuids Clear token
func (us *UserService) FlushTokenByUuids(uuids []string) error {
	return DB.Where("device_uuid in (?)", uuids).Delete(&model.UserToken{}).Error
}

// UpdatePassword update password
func (us *UserService) UpdatePassword(u *model.User, password string) error {
	var err error
	u.Password, err = utils.EncryptPassword(password)
	if err != nil {
		return err
	}
	err = DB.Model(u).Update("password", u.Password).Error
	if err != nil {
		return err
	}
	err = us.FlushToken(u)
	return err
}

// IsAdmin Is it an administrator?
func (us *UserService) IsAdmin(u *model.User) bool {
	if u == nil {
		return false
	}
	if u.Role == "admin" {
		return true
	}
	// Downgrade compatibility with old data
	if u.IsAdmin != nil && *u.IsAdmin {
		return true
	}
	return false
}

// CountEnabledAdmins 统计"启用状态的管理员"数量。
//
// 用于防止把最后一个管理员降级/禁用导致后台彻底锁死。
// 判定与 IsAdmin() 一致：role='admin' 或 is_admin=1 任一成立即算管理员。
func (us *UserService) CountEnabledAdmins() int64 {
	var n int64
	DB.Model(&model.User{}).
		Where("(role = ? OR is_admin = ?) AND status = ?", "admin", true, model.COMMON_STATUS_ENABLE).
		Count(&n)
	return n
}

// RootAdmin 返回超级管理员账户：最早创建的管理员（role=admin 且 id 最小）。
// 新建/提升管理员时的二次确认须以该账户凭据授权，而非固定 username="admin"。
func (us *UserService) RootAdmin() *model.User {
	u := &model.User{}
	DB.Where("role = ? OR is_admin = ?", "admin", true).Order("id asc").First(u)
	if u.Id == 0 {
		return nil
	}
	return u
}

// RouteNames
func (us *UserService) RouteNames(u *model.User) []string {
	if us.IsAdmin(u) {
		return model.AdminRouteNames
	}
	return model.UserRouteNames
}

// InfoByOauthId gets user information based on oauth name and openId
func (us *UserService) InfoByOauthId(op string, openId string) *model.User {
	ut := AllService.OauthService.UserThirdInfo(op, openId)
	if ut.Id == 0 {
		return nil
	}
	u := us.InfoById(ut.UserId)
	if u.Id == 0 {
		return nil
	}
	return u
}

// RegisterByOauth Register
func (us *UserService) RegisterByOauth(oauthUser *model.OauthUser, op string) (error, *model.User) {
	Lock.Lock("oauthIdentityBinding")
	defer Lock.UnLock("oauthIdentityBinding")
	if oauthUser == nil || oauthUser.OpenId == "" {
		return errors.New("OauthRegisterFailed"), nil
	}
	ut := AllService.OauthService.UserThirdInfo(op, oauthUser.OpenId)
	if ut.Id != 0 {
		return nil, us.InfoById(ut.UserId)
	}
	err, oauthType := AllService.OauthService.GetTypeByOp(op)
	if err != nil {
		return err, nil
	}
	// Local email addresses have no ownership-verification record. Even a provider-verified
	// email cannot establish ownership of a local account: require authenticated explicit binding.
	oauthUser.Email = strings.ToLower(strings.TrimSpace(oauthUser.Email))
	if oauthUser.Email != "" {
		var count int64
		if err := DB.Model(&model.User{}).Where("LOWER(email) = ?", oauthUser.Email).Count(&count).Error; err != nil {
			return errors.New("OauthRegisterFailed"), nil
		}
		if count > 0 {
			return errors.New("OauthExplicitBindingRequired"), nil
		}
	}

	ut = &model.UserThird{}
	ut.FromOauthUser(0, oauthUser, oauthType, op)
	// The initial username should be formatted
	username := us.formatUsername(oauthUser.Username)
	if username == "" {
		username = "oidc_user"
	}
	usernameUnique := us.GenerateUsernameByOauth(username)
	user := &model.User{
		Username: usernameUnique,
		GroupId:  1,
	}
	oauthUser.ToUser(user, false)
	tx := DB.Begin()
	if tx.Error != nil {
		return errors.New("OauthRegisterFailed"), nil
	}
	if err := tx.Create(user).Error; err != nil {
		tx.Rollback()
		return errors.New("OauthRegisterFailed"), user
	}
	ut.UserId = user.Id
	if err := tx.Create(ut).Error; err != nil {
		tx.Rollback()
		return errors.New("OauthRegisterFailed"), nil
	}
	if err := tx.Commit().Error; err != nil {
		return errors.New("OauthRegisterFailed"), nil
	}
	return nil, user
}

// GenerateUsernameByOauth generates username
func (us *UserService) GenerateUsernameByOauth(name string) string {
	for us.IsUsernameExists(name) {
		name += strconv.Itoa(rand.Intn(10)) // Append a random digit (0-9)
	}
	return name
}

// UserThirdsByUserId
func (us *UserService) UserThirdsByUserId(userId uint) (res []*model.UserThird) {
	DB.Where("user_id = ?", userId).Find(&res)
	return res
}

func (us *UserService) UserThirdInfo(userId uint, op string) *model.UserThird {
	ut := &model.UserThird{}
	DB.Where("user_id = ? and op = ?", userId, op).First(ut)
	return ut
}

// FindLatestUserIdFromLoginLogByUuid Find the last logged in user id based on uuid and device id
func (us *UserService) FindLatestUserIdFromLoginLogByUuid(uuid string, deviceId string) uint {
	llog := &model.LoginLog{}
	DB.Where("uuid = ? and device_id = ?", uuid, deviceId).Order("id desc").First(llog)
	return llog.UserId
}

// IsPasswordEmptyById determines whether the password is empty based on the user ID. It is mainly used for automatic registration of third-party logins.
func (us *UserService) IsPasswordEmptyById(id uint) bool {
	u := &model.User{}
	if DB.Where("id = ?", id).First(u).Error != nil {
		return false
	}
	return u.Password == ""
}

// IsPasswordEmptyByUsername determines whether the password is empty based on the user ID. It is mainly used for automatic registration of third-party logins.
func (us *UserService) IsPasswordEmptyByUsername(username string) bool {
	u := &model.User{}
	if DB.Where("username = ?", username).First(u).Error != nil {
		return false
	}
	return u.Password == ""
}

// IsPasswordEmptyByUser determines whether the password is empty, mainly used for automatic registration of third-party logins
func (us *UserService) IsPasswordEmptyByUser(u *model.User) bool {
	return us.IsPasswordEmptyById(u.Id)
}

// Register, if the username already exists, returns nil
func (us *UserService) Register(username string, email string, password string, status model.StatusCode, expiredAt int64) *model.User {
	u := &model.User{
		Username:  username,
		Email:     email,
		Password:  password,
		GroupId:   1,
		Status:    status,
		ExpiredAt: expiredAt,
	}
	err := us.Create(u)
	if err != nil {
		return nil
	}
	return u
}

func (us *UserService) TokenList(page uint, size uint, f func(tx *gorm.DB)) *model.UserTokenList {
	// Automatically delete expired tokens
	us.DeleteExpiredUserToken()
	res := &model.UserTokenList{}
	res.Page = int64(page)
	res.PageSize = int64(size)
	tx := DB.Model(&model.UserToken{})
	if f != nil {
		f(tx)
	}
	tx.Count(&res.Total)
	tx.Scopes(Paginate(page, size))
	tx.Find(&res.UserTokens)
	return res
}

func (us *UserService) TokenInfoById(id uint) *model.UserToken {
	ut := &model.UserToken{}
	DB.Where("id = ?", id).First(ut)
	return ut
}

func (us *UserService) DeleteToken(l *model.UserToken) error {
	return DB.Delete(l).Error
}

// MigrateUserRoles Migrate the Role field of an existing user (based on the old IsAdmin field)
func (us *UserService) MigrateUserRoles() {
	var count int64
	DB.Model(&model.User{}).Where("role = '' AND is_admin = ?", true).Count(&count)
	if count > 0 {
		Logger.Infof("Migrate%dold data user roles to administrator", count)
		DB.Model(&model.User{}).Where("role = '' AND is_admin = ?", true).Update("role", "admin")
	}
	// Ordinary users: If the role is empty but is_admin=false is also added.
	DB.Model(&model.User{}).Where("role = '' AND (is_admin = ? OR is_admin IS NULL)", false).Update("role", "user")

	// 修复历史不一致：is_admin=1 但 role 不是 admin 的账户。
	//
	// 这类数据来自"两个真值源"时期：初始 admin 建号时只设了 is_admin=1，
	// role 落成 'user'；后续任意一次编辑（用户列表的启用/禁用开关会把整行
	// 数据回传）会按 role 把 is_admin 同步成 0，于是管理员被静默降级。
	// 这里把仍然 is_admin=1 的账户统一成 role='admin'，消除不一致来源。
	res := DB.Model(&model.User{}).
		Where("is_admin = ? AND role <> ?", true, "admin").
		Update("role", "admin")
	if res.Error == nil && res.RowsAffected > 0 {
		Logger.Infof("修复 %d 个 is_admin=1 但 role 不一致的账户", res.RowsAffected)
	}
}

// EnsureAtLeastOneAdmin 兜底自愈：如果系统里已经没有任何可用管理员，
// 把最早创建的账户（通常是 id=1 的初始 admin）恢复为管理员。
//
// 触发场景：管理员被误降级/误禁用后，后台无人可进，只能改数据库才能恢复。
// 有了这一步，重启 api-server 即可自愈，不必手工改库。
// 只在不影响"本来就正常"的实例：有管理员时直接返回。
func (us *UserService) EnsureAtLeastOneAdmin() {
	if us.CountEnabledAdmins() > 0 {
		return
	}
	u := &model.User{}
	DB.Order("id asc").First(u)
	if u.Id == 0 {
		// 一个用户都没有，交给首次初始化流程
		return
	}
	DB.Model(&model.User{}).Where("id = ?", u.Id).Updates(map[string]interface{}{
		"role":     "admin",
		"is_admin": true,
		"status":   model.COMMON_STATUS_ENABLE,
	})
	Logger.Warnf(
		"检测到系统中没有可用管理员，已自动将最早账户恢复为管理员: id=%d username=%s",
		u.Id, u.Username,
	)
	// 该账户此前可能因降级被清过 token，这里一并提示需重新登录
	Logger.Warnf("该账户的历史登录会话可能已被清除，请重新登录后台。")
}

// Helper functions, used for formatting username
func (us *UserService) formatUsername(username string) string {
	username = strings.ReplaceAll(username, " ", "")
	username = strings.ToLower(username)
	return username
}

// helper functions, getAdminUserCount
func (us *UserService) getAdminUserCount() int64 {
	var count int64
	DB.Model(&model.User{}).Where("role = ? OR is_admin = ?", "admin", true).Count(&count)
	return count
}

// UserTokenExpireTimestamp generates user token expiration time
func (us *UserService) UserTokenExpireTimestamp() int64 {
	exp := Config.App.TokenExpire
	if exp == 0 {
		// The default is one day. The web background (BackendUserAuth) does not automatically renew, and you need to log in again when it expires;
		// The client (rustauth) still uses sliding renewal, and active sessions are not affected.
		exp = 24 * time.Hour
	}
	return time.Now().Add(exp).Unix()
}

func (us *UserService) RefreshAccessToken(ut *model.UserToken) {
	ut.ExpiredAt = us.UserTokenExpireTimestamp()
	DB.Model(ut).Update("expired_at", ut.ExpiredAt)
}

func (us *UserService) AutoRefreshAccessToken(ut *model.UserToken) {
	if ut.ExpiredAt-time.Now().Unix() < Config.App.TokenExpire.Milliseconds()/3000 {
		us.RefreshAccessToken(ut)
	}
}

func (us *UserService) BatchDeleteUserToken(ids []uint) error {
	return DB.Where("id in ?", ids).Delete(&model.UserToken{}).Error
}

func (us *UserService) DeleteExpiredUserToken() error {
	return DB.Where("expired_at < ? AND expired_at > 0", time.Now().Unix()).Delete(&model.UserToken{}).Error
}

func (us *UserService) VerifyJWT(token string) (uint, error) {
	return Jwt.ParseToken(token)
}

// IsUsernameExists determines whether the username exists, it will check the internal database and LDAP(if enabled)
func (us *UserService) IsUsernameExists(username string) bool {
	return us.IsUsernameExistsLocal(username) || AllService.LdapService.IsUsernameExists(username)
}

func (us *UserService) IsUsernameExistsLocal(username string) bool {
	u := &model.User{}
	DB.Where("username = ?", username).First(u)
	return u.Id != 0
}

func (us *UserService) IsEmailExistsLdap(email string) bool {
	return AllService.LdapService.IsEmailExists(email)
}

// ===================== MFA (TOTP) =====================

const MfaRecoveryCount = 8

// GenerateMfaRecoveryCodes generates one-time recovery codes
func (us *UserService) GenerateMfaRecoveryCodes() []string {
	codes := make([]string, 0, MfaRecoveryCount)
	for i := 0; i < MfaRecoveryCount; i++ {
		codes = append(codes, utils.RandomString(10))
	}
	return codes
}

// SetMfaSecret Stages TOTP keys (not yet enabled)
func (us *UserService) SetMfaSecret(u *model.User, secret string) error {
	u.MfaSecret = secret
	return DB.Model(u).Update("mfa_secret", secret).Error
}

// EnableMfa enables MFA and generates recovery codes, returning the recovery code list
func (us *UserService) EnableMfa(u *model.User) ([]string, error) {
	codes := us.GenerateMfaRecoveryCodes()
	u.MfaEnabled = true
	u.MfaRecovery = strings.Join(codes, ",")
	err := DB.Model(u).Updates(map[string]interface{}{
		"mfa_enabled":  true,
		"mfa_recovery": u.MfaRecovery,
	}).Error
	return codes, err
}

// DisableMfa turns off MFA and clears keys and recovery codes
func (us *UserService) DisableMfa(u *model.User) error {
	u.MfaEnabled = false
	u.MfaSecret = ""
	u.MfaRecovery = ""
	return DB.Model(u).Updates(map[string]interface{}{
		"mfa_enabled":  false,
		"mfa_secret":   "",
		"mfa_recovery": "",
	}).Error
}

// defaultMfaTotpSkew Built-in default value for the number of clock drift periods (30s per period).
// Fallback to this value (Skew=3 → ±90s) when mfa_totp_skew is not configured in config.yaml or the configuration value is <1.
// The standard library totp.Validate defaults to Skew=1 (only tolerates ±30s). Server/client clock deviation during operation and maintenance,
// Or it may take time for the user to enter the code, and occasionally the code will fail; the default Skew=3 is used as a robustness enhancement, and can be adjusted by config.
// Note: If the "always" verification fails, you should first check whether mfa_secret is correctly dropped into the library and whether the time is synchronized.
// Instead of unlimited relaxation windows masking real code/data issues.
const defaultMfaTotpSkew = 3

// mfaSkew Calculates the final effective TOTP check clock tolerance (number of cycles).
// Priority is given to using the global configuration Config.MfaTotpSkew; if the configuration is empty (Config==nil) or the configuration value <1 (including unconfigured/0),
// Then fall back to defaultMfaTotpSkew to ensure robust behavior and backward compatibility.
func (us *UserService) mfaSkew() int {
	if Config != nil && Config.MfaTotpSkew >= 1 {
		return Config.MfaTotpSkew
	}
	return defaultMfaTotpSkew
}

// VerifyMfaCode Verify TOTP dynamic code
func (us *UserService) VerifyMfaCode(u *model.User, code string) bool {
	// If the secret is empty, it means that the enablement process/Migration is not correctly logged into the library. It is directly rejected and an alarm is issued to facilitate troubleshooting.
	// Avoid silently returning false to make it difficult to locate the root cause of "verification code error".
	if u.MfaSecret == "" {
		Logger.Warnf("[MFA] VerifyMfaCode: u.Id=%d, MFA secret is empty; skipping validation because setup or migration may not have persisted it", u.Id)
		return false
	}
	ok, err := totp.ValidateCustom(code, u.MfaSecret, time.Now().UTC(), totp.ValidateOpts{
		Period:    30,
		Skew:      uint(us.mfaSkew()),
		Digits:    otp.DigitsSix,
		Algorithm: otp.AlgorithmSHA1,
	})
	if err != nil {
		Logger.Warnf("[MFA] VerifyMfaCode: u.Id=%d, validation error: %v", u.Id, err)
		return false
	}
	return ok
}

// VerifyMfaRecovery verifies the recovery code and consumes it (one-time), returns true successfully
func (us *UserService) VerifyMfaRecovery(u *model.User, code string) bool {
	if u.MfaRecovery == "" {
		return false
	}
	codes := strings.Split(u.MfaRecovery, ",")
	for i, c := range codes {
		if c != "" && c == code {
			codes = append(codes[:i], codes[i+1:]...)
			u.MfaRecovery = strings.Join(codes, ",")
			DB.Model(u).Update("mfa_recovery", u.MfaRecovery)
			return true
		}
	}
	return false
}
