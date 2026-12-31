package main

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_RUM_APPLICATION_ID": rumSettingReachesShell("DISPATCH_RUM_APPLICATION_ID", "applicationId"),
	"DISPATCH_RUM_CLIENT_TOKEN":   rumSettingReachesShell("DISPATCH_RUM_CLIENT_TOKEN", "clientToken"),
	"DISPATCH_RUM_SITE":           rumSiteReachesIntake,
	"DISPATCH_RUM_ENV":            rumSettingReachesShell("DISPATCH_RUM_ENV", "env"),
	"DISPATCH_DEV_SIGNIN": func(t *testing.T) {
		if boot, err := resolveBootConfig(devSignInEnvironment(nil)); err != nil || !boot.DevSignIn {
			t.Errorf("DISPATCH_DEV_SIGNIN=1: DevSignIn %t, %v", boot.DevSignIn, err)
		}
		refusedWith(t, map[string]string{"DISPATCH_DEV_SIGNIN": "yes"}, "DISPATCH_DEV_SIGNIN")
		t.Run("router", func(t *testing.T) {
			for value, want := range map[string]int{"1": http.StatusFound, "": http.StatusNotFound} {
				boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_SIGNIN": value}))
				if err != nil {
					t.Fatal(err)
				}
				response := devSignIn(t, boot, "alice@example.com")
				cookieSet := sessionCookieSet(response)
				if response.Code != want || cookieSet != (want == http.StatusFound) {
					t.Errorf("DISPATCH_DEV_SIGNIN=%q: dev sign-in answered %d %s (session cookie set: %t), want %d", value, response.Code, response.Body.String(), cookieSet, want)
				}
			}
		})
	},
	"DISPATCH_DEV_SIGNIN_SHARED_KEY": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_DEV_SIGNIN_SHARED_KEY": "harness-secret"}, "DISPATCH_DEV_SIGNIN_SHARED_KEY")
		devKey := func(t *testing.T, shared string) auth.SigningKeys {
			t.Helper()
			boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_SIGNIN_SHARED_KEY": shared}))
			if err != nil {
				t.Fatalf("dev sign-in with DISPATCH_DEV_SIGNIN_SHARED_KEY=%q: %v", shared, err)
			}
			keys, err := sessionSigningKey(boot, t.TempDir())
			if err != nil || len(keys.Fingerprints()) != 1 {
				t.Fatalf("DISPATCH_DEV_SIGNIN_SHARED_KEY=%q: %d keys, %v; want one", shared, len(keys.Fingerprints()), err)
			}
			return keys
		}
		cookieOf := func(t *testing.T, login string, keys auth.SigningKeys) string {
			t.Helper()
			cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, 0, keys, false))
			if err != nil {
				t.Fatal(err)
			}
			return cookie.Value
		}
		a, b := devKey(t, "harness-secret"), devKey(t, "harness-secret")
		if session, ok := auth.VerifySession(cookieOf(t, "alice@example.com", a), b); !ok || session.Login != "alice@example.com" {
			t.Errorf("a cookie process A minted verified on process B as %#v, %t; want alice@example.com", session, ok)
		}
		production := auth.SingleSigningKey("harness-secret")
		if slices.Equal(a.Fingerprints(), production.Fingerprints()) {
			t.Error("dev sign-in signs with DISPATCH_DEV_SIGNIN_SHARED_KEY's own value")
		}
		if _, ok := auth.VerifySession(cookieOf(t, "alice@example.com", a), production); ok {
			t.Error("a production server keyed with the shared value accepted a dev sign-in cookie")
		}
		if _, ok := auth.VerifySession(cookieOf(t, "alice@example.com", production), a); ok {
			t.Error("a dev-sign-in process accepted a cookie signed with the shared value itself")
		}
		if slices.Equal(devKey(t, "another-harness").Fingerprints(), a.Fingerprints()) {
			t.Error("two shared values derived one key")
		}
		if slices.Equal(devKey(t, "").Fingerprints(), devKey(t, "").Fingerprints()) {
			t.Error("two dev-sign-in processes with no shared value signed with one key")
		}
	},
})
