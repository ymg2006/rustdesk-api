package jwt

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"github.com/golang-jwt/jwt/v5"
	"time"
)

type Jwt struct {
	Key                 []byte
	TokenExpireDuration time.Duration
}

type UserClaims struct {
	UserId uint `json:"user_id"`
	jwt.RegisteredClaims
}

func NewJwt(key string, tokenExpireDuration time.Duration) *Jwt {
	return &Jwt{
		Key:                 []byte(key),
		TokenExpireDuration: tokenExpireDuration,
	}
}

func (s *Jwt) GenerateToken(userId uint) string {
	if len(s.Key) == 0 {
		fmt.Println("jwt key is nil")
		return ""
	}
	t := jwt.NewWithClaims(jwt.SigningMethodHS256,
		UserClaims{
			UserId: userId,
			RegisteredClaims: jwt.RegisteredClaims{
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(s.TokenExpireDuration)),
			},
		})
	token, err := t.SignedString(s.Key)
	if err != nil {
		fmt.Printf("jwt token generate error: %v", err)
		return ""
	}
	return token
}

func (s *Jwt) ParseToken(tokenString string) (uint, error) {
	token, err := jwt.ParseWithClaims(tokenString, &UserClaims{}, func(token *jwt.Token) (interface{}, error) {
		// SECURITY: Explicitly verify the signature algorithm to prevent algorithm confusion.
		// If it is not verified, the attacker can change alg to "none" or use the RSA public key to disguise it as an HMAC key to forge the token.
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return s.Key, nil
	})
	if err != nil {
		return 0, err
	}
	if claims, ok := token.Claims.(*UserClaims); ok && token.Valid {
		return claims.UserId, nil
	}
	return 0, err
}

// MfaClaims is a temporary token (short-lived) used for two-step login verification.
type MfaClaims struct {
	UserId uint `json:"user_id"`
	jwt.RegisteredClaims
}

// GenerateMfaToken generates a temporary MFA token, valid for 5 minutes
// Its derived signing key keeps an unfinished challenge out of the hbbs access-token trust domain.
func (s *Jwt) GenerateMfaToken(userId uint) string {
	if len(s.Key) == 0 {
		return ""
	}
	t := jwt.NewWithClaims(jwt.SigningMethodHS256, MfaClaims{
		UserId: userId,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(5 * time.Minute)),
		},
	})
	token, err := t.SignedString(s.mfaSigningKey())
	if err != nil {
		return ""
	}
	return token
}

// ParseMfaToken parses MFA temporary token
func (s *Jwt) ParseMfaToken(tokenString string) (uint, error) {
	if len(s.Key) == 0 {
		return 0, fmt.Errorf("MFA signing key is not configured")
	}
	token, err := jwt.ParseWithClaims(tokenString, &MfaClaims{}, func(token *jwt.Token) (interface{}, error) {
		// SECURITY: Same as above, the MFA temporary token also needs to verify the signature algorithm to prevent forgery.
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return s.mfaSigningKey(), nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())
	if err != nil {
		return 0, err
	}
	if claims, ok := token.Claims.(*MfaClaims); ok && token.Valid {
		return claims.UserId, nil
	}
	return 0, err
}

func (s *Jwt) mfaSigningKey() []byte {
	mac := hmac.New(sha256.New, s.Key)
	_, _ = mac.Write([]byte("rustdesk-api:mfa-token:v1"))
	return mac.Sum(nil)
}
