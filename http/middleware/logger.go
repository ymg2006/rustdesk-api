package middleware

import (
	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
	"github.com/ymg2006/rustdesk-api/v2/global"
)

// Logger is the logging middleware.
func Logger() gin.HandlerFunc {
	return func(c *gin.Context) {
		global.Logger.WithFields(
			logrus.Fields{
				// Use the registered route: query strings and OAuth path parameters contain credentials.
				"uri":    c.FullPath(),
				"ip":     c.ClientIP(),
				"method": c.Request.Method,
			}).Debug("Request")
		c.Next()
	}
}
