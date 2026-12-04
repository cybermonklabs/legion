package apicode

import "testing"

func TestTheServerCodesAreDeclared(t *testing.T) {
	t.Parallel()
	declared := make(map[string]bool)
	for _, code := range All() {
		declared[code.V1Name()] = true
		declared[code.Name()] = true
	}
	for _, name := range []string{
		"SIGNIN_START_FAILED", "AUTH_PARAMS_INVALID", "AUTH_STATE_INVALID", "SIGNIN_FAILED",
		"SIGNIN_RECORD_FAILED", "SESSION_FAILED", "SIGNIN_SUPERSEDED", "SIGNIN_UNCONFIGURED",
		"EVENT_HEAD_UNAVAILABLE", "EVENT_HEAD_READ_FAILED", "DEV_SIGNIN_FORBIDDEN", "DEV_SIGNIN_INPUT",
		"DASHBOARD_NOT_BUILT", "STATIC_NOT_FOUND", "STATIC_READ_FAILED", "ASSET_STORE_UNAVAILABLE",
		"ASSET_STORE_BUSY", "METHOD_NOT_ALLOWED", "GITHUB_PATH_REFUSED", "GITHUB_TOKEN_UNAVAILABLE",
		"GITHUB_UPSTREAM", "GITHUB_RATE_LIMITED", "TEST_HOOK_TIMEOUT", "TEST_HOOK_UNAVAILABLE",
		"TEST_HOOK_FAILED", "STREAM_UNAVAILABLE",
		"INVALID_FRAME", "TOO_MANY_SUBSCRIPTIONS",
	} {
		if !declared[name] {
			t.Errorf("All() does not declare %s", name)
		}
	}
}
