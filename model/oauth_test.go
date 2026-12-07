package model

import "testing"

func TestOauthPKCEMethodValidation(t *testing.T) {
	for _, method := range []string{"", PKCEMethodS256, PKCEMethodPlain, "S512"} {
		t.Run(method, func(t *testing.T) {
			enabled := true
			provider := &Oauth{OauthType: OauthTypeOidc, PkceEnable: &enabled, PkceMethod: method}
			err := provider.FormatOauthInfo()
			if (method == "S512") != (err != nil) {
				t.Fatalf("unexpected method validation result: %v", err)
			}
			if method == "" && provider.PkceMethod != PKCEMethodS256 {
				t.Fatal("default must remain S256")
			}
		})
	}
}
