package jwt

import (
	"testing"
	"time"

	jwtlib "github.com/golang-jwt/jwt/v5"
)

func TestMfaChallengeCannotAuthenticateHbbs(t *testing.T) {
	service := NewJwt("fixture-shared-api-and-hbbs-key", time.Hour)
	challenge := service.GenerateMfaToken(42)
	if id, err := service.ParseMfaToken(challenge); err != nil || id != 42 {
		t.Fatal("MFA challenge no longer works at its intended endpoint")
	}
	// This matches hbbs: HS256, the shared API signing key, user_id and a valid exp.
	verifyConnectionToken := func(raw string) error {
		var claims struct {
			UserID uint32 `json:"user_id"`
			jwtlib.RegisteredClaims
		}
		_, err := jwtlib.ParseWithClaims(raw, &claims, func(*jwtlib.Token) (interface{}, error) {
			return service.Key, nil
		}, jwtlib.WithValidMethods([]string{"HS256"}), jwtlib.WithExpirationRequired())
		return err
	}
	if err := verifyConnectionToken(service.GenerateToken(42)); err != nil {
		t.Fatal("Completed login is no longer compatible with hbbs")
	}
	if err := verifyConnectionToken(challenge); err == nil {
		t.Fatal("Incomplete MFA challenge authenticated a connection")
	}
	if _, err := service.ParseToken(challenge); err == nil {
		t.Fatal("MFA challenge accepted as a full access token")
	}
}

func TestAccessTokenCannotReplaceMfaChallenge(t *testing.T) {
	service := NewJwt("fixture-signing-key", time.Hour)
	if _, err := service.ParseMfaToken(service.GenerateToken(42)); err == nil {
		t.Fatal("Full access token accepted as an MFA challenge")
	}
	other := NewJwt("another-fixture-key", time.Hour)
	if _, err := other.ParseMfaToken(service.GenerateMfaToken(42)); err == nil {
		t.Fatal("MFA challenge accepted with a different configured key")
	}
}

func TestMfaChallengeStillRequiresExpiryAndConfiguredKey(t *testing.T) {
	service := NewJwt("fixture-signing-key", time.Hour)
	claims := MfaClaims{UserId: 42, RegisteredClaims: jwtlib.RegisteredClaims{
		ExpiresAt: jwtlib.NewNumericDate(time.Now().Add(-time.Minute)),
	}}
	expired, err := jwtlib.NewWithClaims(jwtlib.SigningMethodHS256, claims).SignedString(service.mfaSigningKey())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ParseMfaToken(expired); err == nil {
		t.Fatal("Expired MFA challenge accepted")
	}
	withoutExpiry, err := jwtlib.NewWithClaims(jwtlib.SigningMethodHS256, MfaClaims{UserId: 42}).SignedString(service.mfaSigningKey())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ParseMfaToken(withoutExpiry); err == nil {
		t.Fatal("MFA challenge without expiry accepted")
	}
	empty := NewJwt("", time.Hour)
	if empty.GenerateMfaToken(42) != "" {
		t.Fatal("Challenge issued without a configured key")
	}
	if _, err := empty.ParseMfaToken(service.GenerateMfaToken(42)); err == nil {
		t.Fatal("Challenge accepted without a configured key")
	}
}
