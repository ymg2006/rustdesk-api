package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/ymg2006/rustdesk-api/v2/global"
	"github.com/ymg2006/rustdesk-api/v2/http/request/api"
	"github.com/ymg2006/rustdesk-api/v2/http/response"
	apiResp "github.com/ymg2006/rustdesk-api/v2/http/response/api"
	"github.com/ymg2006/rustdesk-api/v2/model"
	"github.com/ymg2006/rustdesk-api/v2/service"
	"github.com/ymg2006/rustdesk-api/v2/utils"
)

type Oauth struct {
}

// OidcAuth
// @Tags Oauth
// @Summary OidcAuth
// @Description OidcAuth
// @Accept  json
// @Produce  json
// @Success 200 {object} api.LoginRes
// @Failure 500 {object} response.ErrorResponse
// @Router /oidc/auth [post]
func (o *Oauth) OidcAuth(c *gin.Context) {
	f := &api.OidcAuthRequest{}
	err := c.ShouldBindJSON(&f)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}

	oauthService := service.AllService.OauthService

	err, state, verifier, nonce, url := oauthService.BeginAuth(f.Op)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	service.AllService.OauthService.SetOauthCache(state, &service.OauthCacheItem{
		Action:     service.OauthActionTypeLogin,
		Id:         f.Id,
		Op:         f.Op,
		Uuid:       f.Uuid,
		DeviceName: f.DeviceInfo.Name,
		DeviceOs:   f.DeviceInfo.Os,
		DeviceType: f.DeviceInfo.Type,
		Verifier:   verifier,
		Nonce:      nonce,
	}, service.OauthTransactionTTL)
	//fmt.Println("code url", code, url)
	c.JSON(http.StatusOK, gin.H{
		"code":       state,
		"url":        url,
		"expires_in": service.OauthTransactionTTL,
	})
}

func (o *Oauth) OidcAuthQueryPre(c *gin.Context) (*model.User, *model.UserToken) {
	var u *model.User
	var ut *model.UserToken
	q := &api.OidcAuthQuery{}

	// Parse query parameters and handle errors
	if err := c.ShouldBindQuery(q); err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+": "+err.Error())
		return nil, nil
	}

	// Get OAuth cache
	unlock := service.AllService.OauthService.LockTransaction(q.Code)
	defer unlock()
	v := service.AllService.OauthService.GetOauthCache(q.Code)
	if v == nil {
		if strings.HasPrefix(c.FullPath(), "/api/admin/") {
			token, _ := c.Cookie("access_token")
			if service.AllService.OauthService.CanResumeCompletion(q.Code, token) {
				u, ut := service.AllService.UserService.InfoByAccessToken(token, utils.Md5(c.GetHeader("User-Agent")))
				if u.Id != 0 && service.AllService.UserService.CheckUserEnable(u) && !service.AllService.UserService.IsUserExpired(u) {
					return u, ut
				}
			}
		}
		response.Error(c, response.TranslateMsg(c, "OauthExpired"))
		return nil, nil
	}
	if v.Action != service.OauthActionTypeLogin ||
		(strings.HasPrefix(c.FullPath(), "/api/admin/") != (v.DeviceType == model.LoginLogClientWebAdmin)) {
		response.Error(c, response.TranslateMsg(c, "ParamsError"))
		return nil, nil
	}
	if v.Failure != "" {
		service.AllService.OauthService.DeleteOauthCache(q.Code)
		response.Error(c, response.TranslateMsg(c, v.Failure))
		return nil, nil
	}

	// If UserId is 0, it means it is still being authorized.
	if v.UserId == 0 {
		if v.DeviceType == model.LoginLogClientWebAdmin {
			response.Success(c, gin.H{"pending": true})
			return nil, nil
		}
		//fix: 1.4.2 webclient oidc
		c.JSON(http.StatusOK, gin.H{"message": response.TranslateMsg(c, "AuthorizationInProgress"), "error": response.TranslateMsg(c, "NoAuthedOidcFound")})
		return nil, nil
	}

	// Get user information
	u = service.AllService.UserService.InfoById(v.UserId)
	if u == nil || u.Id == 0 || !service.AllService.UserService.CheckUserEnable(u) || service.AllService.UserService.IsUserExpired(u) {
		response.Error(c, response.TranslateMsg(c, "UserNotFound"))
		return nil, nil
	}

	// Delete OAuth cache
	service.AllService.OauthService.DeleteOauthCache(q.Code)
	service.AllService.OauthService.LogTransaction(q.Code, "consumed")

	// Create login log and generate user token
	ut = service.AllService.UserService.Login(u, &model.LoginLog{
		UserId:    u.Id,
		Client:    v.DeviceType,
		DeviceId:  v.Id,
		Uuid:      v.Uuid,
		Ip:        c.ClientIP(),
		UserAgent: c.GetHeader("User-Agent"),
		Type:      model.LoginLogTypeOauth,
		Platform:  v.DeviceOs,
	})

	if ut == nil {
		response.Error(c, response.TranslateMsg(c, "LoginFailed"))
		return nil, nil
	}
	if v.DeviceType == model.LoginLogClientWebAdmin {
		service.AllService.OauthService.RememberCompletion(q.Code, ut.Token)
	}

	// Return user token
	return u, ut
}

// OidcAuthQuery
// @Tags Oauth
// @Summary OidcAuthQuery
// @Description OidcAuthQuery
// @Accept  json
// @Produce  json
// @Success 200 {object} api.LoginRes
// @Failure 500 {object} response.ErrorResponse
// @Router /oidc/auth-query [get]
func (o *Oauth) OidcAuthQuery(c *gin.Context) {
	u, ut := o.OidcAuthQueryPre(c)
	if u == nil || ut == nil {
		return
	}
	c.JSON(http.StatusOK, apiResp.LoginRes{
		AccessToken: ut.Token,
		Type:        "access_token",
		User:        *(&apiResp.UserPayload{}).FromUser(u),
	})
}

// OauthCallback callback
// @Tags Oauth
// @Summary OauthCallback
// @Description OauthCallback
// @Accept  json
// @Produce  json
// @Success 200 {object} api.LoginRes
// @Failure 500 {object} response.ErrorResponse
// @Router /oidc/callback [get]
func (o *Oauth) OauthCallback(c *gin.Context) {
	state := c.Query("state")
	if state == "" {
		c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
			"message":     "ParamIsEmpty",
			"sub_message": "state",
		})
		return
	}
	cacheKey := state
	oauthService := service.AllService.OauthService
	unlock := oauthService.LockTransaction(cacheKey)
	defer unlock()
	oauthService.LogTransaction(cacheKey, "callback_received")
	//Get from cache
	oauthCache := oauthService.GetOauthCache(cacheKey)
	if oauthCache == nil {
		c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
			"message": "OauthExpired",
		})
		return
	}
	if oauthCache.CallbackComplete {
		c.HTML(http.StatusOK, "oauth_fail.html", gin.H{"message": "OauthHasBeenSuccess"})
		return
	}
	// Reserve callback processing before exchange; no code or binding may be replayed.
	oauthCache.CallbackComplete = true
	oauthService.SetOauthCache(cacheKey, oauthCache, 0)
	fail := func(reason string) {
		oauthCache.Failure = reason
		oauthCache.Verifier, oauthCache.Nonce = "", ""
		oauthService.SetOauthCache(cacheKey, oauthCache, 0)
		oauthService.LogTransaction(cacheKey, "callback_failed")
		if oauthCache.DeviceType == model.LoginLogClientWebAdmin {
			c.Redirect(http.StatusFound, "/_admin/#/auth/complete")
		} else {
			c.HTML(http.StatusOK, "oauth_fail.html", gin.H{"message": reason})
		}
	}
	if c.Query("error") != "" || c.Query("code") == "" {
		fail("OauthFailed")
		return
	}
	nonce := oauthCache.Nonce
	op := oauthCache.Op
	action := oauthCache.Action
	verifier := oauthCache.Verifier
	var user *model.User
	// Get user information
	code := c.Query("code")
	err, oauthUser := oauthService.Callback(code, verifier, op, nonce)
	if err != nil {
		switch err.Error() {
		case "GetOauthTokenError", "IdTokenVerifyError", "IDTokenClaimsError", "NonceDoesNotMatch", "GetOauthUserInfoError", "DecodeOauthUserInfoError":
			oauthService.LogTransaction(cacheKey, err.Error())
		default:
			oauthService.LogTransaction(cacheKey, "provider_unavailable")
		}
		fail("OauthFailed")
		return
	}
	if oauthUser == nil || oauthUser.OpenId == "" {
		fail("OauthFailed")
		return
	}
	if oauthService.GetOauthCache(cacheKey) == nil {
		fail("OauthExpired")
		return
	}
	oauthCache.Verifier, oauthCache.Nonce = "", ""
	oauthService.LogTransaction(cacheKey, "token_exchange_succeeded")
	oauthService.LogTransaction(cacheKey, "identity_validated")
	oauthService.LogTransaction(cacheKey, "userinfo_retrieved")
	userId := oauthCache.UserId
	openid := oauthUser.OpenId
	if action == service.OauthActionTypeBind {

		//fmt.Println("bind", ty, userData)
		// Check whether this openid has been bound
		utr := oauthService.UserThirdInfo(op, openid)
		if utr.UserId > 0 {
			c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
				"message": "OauthHasBindOtherUser",
			})
			return
		}
		//binding
		user = service.AllService.UserService.InfoById(userId)
		if user == nil || user.Id == 0 || !service.AllService.UserService.CheckUserEnable(user) || service.AllService.UserService.IsUserExpired(user) {
			c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
				"message": "ItemNotFound",
			})
			return
		}
		//binding
		err := oauthService.BindOauthUser(userId, oauthUser, op)
		if err != nil {
			c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
				"message": "BindFail",
			})
			return
		}
		oauthService.DeleteOauthCache(cacheKey)
		oauthService.LogTransaction(cacheKey, "bound")
		c.HTML(http.StatusOK, "oauth_success.html", gin.H{
			"message": "BindSuccess",
		})
		return

	} else if action == service.OauthActionTypeLogin {
		//Log in
		if userId != 0 {
			c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
				"message": "OauthHasBeenSuccess",
			})
			return
		}
		user = service.AllService.UserService.InfoByOauthId(op, openid)
		if user == nil {
			oauthService.LogTransaction(cacheKey, "account_not_bound")
			oauthConfig := oauthService.InfoByOp(op)
			if oauthConfig.AutoRegister == nil || !*oauthConfig.AutoRegister {
				//c.String(http.StatusInternalServerError, "The user has not been bound yet, please bind it first")
				oauthCache.UpdateFromOauthUser(oauthUser)
				oauthService.SetOauthCache(cacheKey, oauthCache, 0)
				oauthService.LogTransaction(cacheKey, "binding_required")
				c.Redirect(http.StatusFound, "/_admin/#/oauth/bind/"+cacheKey)
				return
			}

			//Automatic registration
			err, user = service.AllService.UserService.RegisterByOauth(oauthUser, op)
			if err != nil {
				fail(err.Error())
				return
			}
			oauthService.LogTransaction(cacheKey, "registered")
		}
		if !service.AllService.UserService.CheckUserEnable(user) || service.AllService.UserService.IsUserExpired(user) {
			fail("LoginFailed")
			return
		}
		oauthCache.UserId = user.Id
		oauthService.SetOauthCache(cacheKey, oauthCache, 0)
		// If it is webadmin, jump to webadmin after successful login.
		if oauthCache.DeviceType == model.LoginLogClientWebAdmin {
			oauthService.LogTransaction(cacheKey, "ready")
			c.Redirect(http.StatusFound, "/_admin/#/auth/complete")
			return
		}
		c.HTML(http.StatusOK, "oauth_success.html", gin.H{
			"message": "OauthSuccess",
		})
		return
	} else {
		c.HTML(http.StatusOK, "oauth_fail.html", gin.H{
			"message": "ParamsError",
		})
		return
	}

}

type MessageParams struct {
	Lang  string `json:"lang" form:"lang"`
	Title string `json:"title" form:"title"`
	Msg   string `json:"msg" form:"msg"`
}

func (o *Oauth) Message(c *gin.Context) {
	mp := &MessageParams{}
	if err := c.ShouldBindQuery(mp); err != nil {
		return
	}
	localizer := global.Localizer(mp.Lang)
	res := ""
	if mp.Title != "" {
		title, err := localizer.LocalizeMessage(&i18n.Message{
			ID: mp.Title,
		})
		if err == nil {
			res = utils.StringConcat(";title='", title, "';")
		}

	}
	if mp.Msg != "" {
		msg, err := localizer.LocalizeMessage(&i18n.Message{
			ID: mp.Msg,
		})
		if err == nil {
			res = utils.StringConcat(res, "msg = '", msg, "';")
		}
	}

	//Return js content
	c.Header("Content-Type", "application/javascript")
	c.String(http.StatusOK, res)
}
