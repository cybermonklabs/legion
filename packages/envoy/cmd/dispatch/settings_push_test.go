package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_PUSH_VAPID_KEY": func(t *testing.T) {
		const key = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE"
		const public = "BGsX0fLhLEJH-Lzm5WOkQPJ3A32BLeszoPShOUXYmMKWT-NC4v4af5uO5-tKfA-eFivOM1drMV7Oy7ZAaDe_UfU"
		unset := resolveWith(t, nil)
		if unset.Push.key != nil || appContextOptions(unset, routes.AppContextOptions{}).PushPublicKey != "" {
			t.Fatal("a server with no configured key offers push")
		}
		for _, env := range []map[string]string{
			{"DISPATCH_PUSH_VAPID_KEY": key},
			{"DISPATCH_PUSH_VAPID_KEY": "an invalid value that must not be used", "DISPATCH_PUSH_VAPID_KEY_FILE": writeFile(t, "vapid", key+"\n")},
		} {
			boot := resolveWith(t, env)
			if boot.Push.key == nil || appContextOptions(boot, routes.AppContextOptions{}).PushPublicKey != public {
				t.Fatal("the configured key did not reach the sender and the API")
			}
		}
		const invalid = "not-a-key-must-not-be-logged"
		_, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_PUSH_VAPID_KEY": invalid}))
		if err == nil || !strings.Contains(err.Error(), "DISPATCH_PUSH_VAPID_KEY") || strings.Contains(err.Error(), invalid) {
			t.Fatalf("invalid push key refusal: %v", err)
		}
		for _, hooks := range []string{"", "1"} {
			env := map[string]string{"DISPATCH_PUSH_VAPID_KEY": key, "DISPATCH_TEST_HOOKS": hooks}
			out, errOut := requireConfigCheck(t, env, 0, "config check: OK")
			env["DISPATCH_PARENT_STATUS_RULE_PROJECTS"] = "invalid-secret"
			migrated := releaseResult(t, env, 1, "DISPATCH_PARENT_STATUS_RULE_PROJECTS: invalid", "migrate")
			if strings.Contains(out+errOut+migrated, key) {
				t.Errorf("config check or migrate printed the push key (DISPATCH_TEST_HOOKS=%q)", hooks)
			}
		}
	},
	"DISPATCH_PUSH_ENDPOINT_ORIGINS": func(t *testing.T) {
		const name = "DISPATCH_PUSH_ENDPOINT_ORIGINS"
		boot := resolveWith(t, map[string]string{name: " https://push.example.test, http://127.0.0.1:8901, http://[::1]:8902 "})
		want := []string{"https://push.example.test", "http://127.0.0.1:8901", "http://[::1]:8902"}
		if got := appContextOptions(boot, routes.AppContextOptions{}).PushEndpointOrigins; !slices.Equal(got, want) {
			t.Fatalf("allowed origins = %v, want %v", got, want)
		}
		for _, invalid := range []string{"http://not-loopback.example.test", "https://example.test/path", "https://example.test?token=secret"} {
			refusedWith(t, map[string]string{name: invalid}, name)
		}
	},
})
