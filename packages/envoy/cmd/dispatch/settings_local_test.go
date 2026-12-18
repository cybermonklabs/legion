package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_RUM_APPLICATION_ID":     rumSettingReachesShell("DISPATCH_RUM_APPLICATION_ID", "applicationId"),
	"DISPATCH_RUM_CLIENT_TOKEN":       rumSettingReachesShell("DISPATCH_RUM_CLIENT_TOKEN", "clientToken"),
	"DISPATCH_RUM_SITE":               rumSiteReachesIntake,
	"DISPATCH_RUM_ENV":                rumSettingReachesShell("DISPATCH_RUM_ENV", "env"),
	"DISPATCH_TEST_RUM_INTAKE_ORIGIN": rumTestOriginReachesOnlyTheForward,
	"DISPATCH_API_V1_END": func(t *testing.T) {
		// The instant as time.RFC3339 reads it, its offset kept and whitespace at either end
		// ignored; unset or empty, /api/v1 has no end.
		want := time.Date(2027, time.January, 1, 9, 0, 0, 0, time.FixedZone("", 9*60*60))
		boot := resolveWith(t, map[string]string{"DISPATCH_API_V1_END": " 2027-01-01T09:00:00+09:00 "})
		if _, offset := boot.APIV1End.Zone(); !boot.APIV1End.Equal(want) || offset != 9*60*60 {
			t.Errorf("APIV1End = %v (offset %ds), want %v", boot.APIV1End, offset, want)
		}
		for _, unset := range []string{"", " "} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_API_V1_END": unset}); !boot.APIV1End.IsZero() {
				t.Errorf("DISPATCH_API_V1_END=%q: APIV1End = %v, want no end", unset, boot.APIV1End)
			}
		}
		// A value time.RFC3339 does not read refuses the boot, a date alone and a time with no
		// offset among them, rather than serve /api/v1 past an end the deployment set.
		for _, invalid := range []string{"2027-01-01", "2027-01-01T00:00:00", "next year"} {
			refusedWith(t, map[string]string{"DISPATCH_API_V1_END": invalid}, fmt.Sprintf("DISPATCH_API_V1_END=%q is not an RFC 3339 time", invalid))
		}
		// The router main serves holds the /api/v1 paths to it: with the end a day ahead an
		// unknown path's 404 carries Sunset naming it, and with it a day back the path is 410.
		unknownPathUnder := func(end time.Time) *httptest.ResponseRecorder {
			boot := resolveWith(t, map[string]string{"DISPATCH_API_V1_END": end.Format(time.RFC3339)})
			response := httptest.NewRecorder()
			routerFor(t, boot, routes.AppContextOptions{}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/no-such-route", nil))
			return response
		}
		ahead := time.Now().Add(24 * time.Hour).Truncate(time.Second)
		if response := unknownPathUnder(ahead); response.Code != http.StatusNotFound || response.Header().Get("Sunset") != ahead.UTC().Format(http.TimeFormat) {
			t.Errorf("the end a day ahead: GET /api/v1/no-such-route answered %d with Sunset %q, want 404 with %q", response.Code, response.Header().Get("Sunset"), ahead.UTC().Format(http.TimeFormat))
		}
		if response := unknownPathUnder(time.Now().Add(-24 * time.Hour)); response.Code != http.StatusGone || errorCode(response) != "API_V1_ENDED" {
			t.Errorf("the end a day back: GET /api/v1/no-such-route answered %d %s, want 410 API_V1_ENDED", response.Code, response.Body.String())
		}
	},
	"DISPATCH_DEV_SIGNIN": func(t *testing.T) {
		if boot, err := resolveBootConfig(devSignInEnvironment(nil)); err != nil || !boot.DevSignIn {
			t.Errorf("DISPATCH_DEV_SIGNIN=1: DevSignIn %t, %v", boot.DevSignIn, err)
		}
		refusedWith(t, map[string]string{"DISPATCH_DEV_SIGNIN": "yes"}, "DISPATCH_DEV_SIGNIN")
		// The route the flag mounts: a sign-in as any email sets its session cookie, and
		// without the flag the route is not there.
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
		// Without dev sign-in nothing would sign with it, so a boot that sets it is refused.
		refusedWith(t, map[string]string{"DISPATCH_DEV_SIGNIN_SHARED_KEY": "harness-secret"}, "DISPATCH_DEV_SIGNIN_SHARED_KEY")
		// The key set one dev-sign-in process signs cookies with, each in a data dir of its own:
		// always one key, so the registry of live server processes compares one fingerprint.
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
		// Two processes of one harness: a session minted on A authenticates on B.
		a, b := devKey(t, "harness-secret"), devKey(t, "harness-secret")
		if session, ok := auth.VerifySession(cookieOf(t, "alice@example.com", a), b); !ok || session.Login != "alice@example.com" {
			t.Errorf("a cookie process A minted verified on process B as %#v, %t; want alice@example.com", session, ok)
		}
		// The value is never the key itself: a production DISPATCH_SIGNING_KEY pasted here mints
		// nothing its own server accepts, and that server's cookies sign no one in here.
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
		// Another harness's value is another key, and with none each process keeps its own.
		if slices.Equal(devKey(t, "another-harness").Fingerprints(), a.Fingerprints()) {
			t.Error("two shared values derived one key")
		}
		if slices.Equal(devKey(t, "").Fingerprints(), devKey(t, "").Fingerprints()) {
			t.Error("two dev-sign-in processes with no shared value signed with one key")
		}
	},
	"DISPATCH_TEST_DEFINE_BOUND": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.DefineBound != 0 {
			t.Errorf("DISPATCH_TEST_DEFINE_BOUND unset: DefineBound = %v, want 0 (the server's own 150 seconds)", boot.DefineBound)
		}
		const shortBound = 10 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":        "1",
			"DISPATCH_TEST_DEFINE_BOUND": shortBound.String(),
		})
		if boot.DefineBound != shortBound {
			t.Errorf("DISPATCH_TEST_DEFINE_BOUND: DefineBound = %v, want %v", boot.DefineBound, shortBound)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.DefineBound != shortBound {
			t.Errorf("DISPATCH_TEST_DEFINE_BOUND: the router is handed DefineBound = %v, want %v", options.DefineBound, shortBound)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DEFINE_BOUND": "150s"}); boot.DefineBound != 150*time.Second {
			t.Errorf("DISPATCH_TEST_DEFINE_BOUND=150s: DefineBound = %v, want 2m30s", boot.DefineBound)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DEFINE_BOUND": "150.001s"},
			`DISPATCH_TEST_DEFINE_BOUND="150.001s" (expected at most 2m30s`)
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DEFINE_BOUND": invalid},
				fmt.Sprintf("DISPATCH_TEST_DEFINE_BOUND=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_DEFINE_BOUND": "10s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_MERGE_BOT_FAST": func(t *testing.T) {
		const name = "DISPATCH_TEST_MERGE_BOT_FAST"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.MergeBotFast {
			t.Errorf("%s unset: MergeBotFast true", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1"}); !boot.MergeBotFast {
			t.Errorf("%s=1: MergeBotFast false", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "true"}); boot.MergeBotFast {
			t.Errorf("%s=true: MergeBotFast true, want only 1 to set it", name)
		}
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		// Its reader, the bot's pauses under the setting, is TestMergeBotStagingRuntime's fast cases.
	},
	"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND": func(t *testing.T) {
		const name = "DISPATCH_TEST_SEARCH_INDEX_BACKGROUND"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1"}); !boot.SearchIndexBackground {
			t.Errorf("%s=1: SearchIndexBackground false", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "true"}); boot.SearchIndexBackground {
			t.Errorf("%s=true: SearchIndexBackground true, want only 1 to set it", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.SearchIndexBackground {
			t.Errorf("%s unset: SearchIndexBackground true", name)
		}
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		// Its reader, a boot that leaves the search indexes to the background task, is
		// TestABootOnALargeSearchTableBuildsTheSearchIndexesWhileItServes.
	},
	"DISPATCH_TEST_SEARCH_INDEX_RETRY": func(t *testing.T) {
		const name = "DISPATCH_TEST_SEARCH_INDEX_RETRY"
		if boot := resolveWith(t, nil); boot.SearchIndexRetry != 0 {
			t.Errorf("%s unset: SearchIndexRetry = %v, want 0 (api.SearchIndexBuildRetry)", name, boot.SearchIndexRetry)
		}
		for _, want := range []time.Duration{200 * time.Millisecond, time.Minute} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()}); boot.SearchIndexRetry != want {
				t.Errorf("%s=%s: SearchIndexRetry = %v, want %v", name, want, boot.SearchIndexRetry, want)
			}
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "61s"},
			name+`="61s" (expected at most 1m0s`)
		refusedWith(t, map[string]string{name: "500ms"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
})
