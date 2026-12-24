package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
<<<<<<< ours
||||||| base
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
=======
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
>>>>>>> theirs
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_WEB_DIST": func(t *testing.T) {
		if dir, err := defaultWebDistDir(resolveWith(t, map[string]string{"DISPATCH_WEB_DIST": "/srv/dispatch/dist"}).WebDist); err != nil || dir != "/srv/dispatch/dist" {
			t.Errorf("web dist = %q, %v", dir, err)
		}
	},
	"DISPATCH_RUM_APPLICATION_ID": rumSettingReachesShell("DISPATCH_RUM_APPLICATION_ID", "applicationId"),
	"DISPATCH_RUM_CLIENT_TOKEN":   rumSettingReachesShell("DISPATCH_RUM_CLIENT_TOKEN", "clientToken"),
	"DISPATCH_RUM_SITE":           rumSiteReachesIntake,
	"DISPATCH_RUM_ENV":            rumSettingReachesShell("DISPATCH_RUM_ENV", "env"),
	"DISPATCH_API_V1_END": func(t *testing.T) {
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
		for _, invalid := range []string{"2027-01-01", "2027-01-01T00:00:00", "next year"} {
			refusedWith(t, map[string]string{"DISPATCH_API_V1_END": invalid}, fmt.Sprintf("DISPATCH_API_V1_END=%q is not an RFC 3339 time", invalid))
		}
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
	"DISPATCH_DEV_EMBEDDER": func(t *testing.T) {
		boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_EMBEDDER": "1"}))
		if err != nil {
			t.Fatalf("DISPATCH_DEV_EMBEDDER=1 under dev sign-in: %v", err)
		}
		embedder, err := newEmbedder(context.Background(), boot.Embedder)
		if err != nil || embedder == nil || embedder.Identity() != embed.NewDev().Identity() {
			t.Fatalf("newEmbedder = %v, %v, want the dev embedder", embedder, err)
		}
		refusedWith(t, map[string]string{"DISPATCH_DEV_EMBEDDER": "1"}, "DISPATCH_DEV_EMBEDDER is read only with DISPATCH_DEV_SIGNIN=1")
	},
<<<<<<< ours
||||||| base
	"DISPATCH_TEST_HOOKS": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.TestHooksEnabled {
			t.Error("DISPATCH_TEST_HOOKS=1: hooks off")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "true"}); boot.TestHooksEnabled {
			t.Error("DISPATCH_TEST_HOOKS=true: hooks on, want only 1 to mount them")
		}
		t.Run("router", func(t *testing.T) {
			for _, hook := range []string{"/api/v1/live/_test/disconnect", "/api/v1/live/_test/rotate"} {
				for value, want := range map[string]int{"1": http.StatusOK, "": http.StatusNotFound} {
					request := signedIn(t, httptest.NewRequest(http.MethodPost, hook, nil), "alice")
					request.Header.Set("Sec-Fetch-Site", "same-origin")
					response := httptest.NewRecorder()
					routerFor(t, resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": value}), routes.AppContextOptions{}).ServeHTTP(response, request)
					if response.Code != want {
						t.Errorf("DISPATCH_TEST_HOOKS=%q: POST %s answered %d %s, want %d", value, hook, response.Code, response.Body.String(), want)
					}
				}
			}
		})
	},
	"DISPATCH_TEST_SETTLE_DELAY": func(t *testing.T) {
		const longDelay = 30 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":        "1",
			"DISPATCH_TEST_SETTLE_DELAY": longDelay.String(),
		})
		if boot.SettleDelay != longDelay {
			t.Errorf("DISPATCH_TEST_SETTLE_DELAY: SettleDelay = %v, want %v", boot.SettleDelay, longDelay)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SETTLE_DELAY": invalid},
				fmt.Sprintf("DISPATCH_TEST_SETTLE_DELAY=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_SETTLE_DELAY": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_MARK_WAIT": func(t *testing.T) {
		const shortWait = 250 * time.Millisecond
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":     "1",
			"DISPATCH_TEST_MARK_WAIT": shortWait.String(),
		})
		if boot.MarkWait != shortWait {
			t.Errorf("DISPATCH_TEST_MARK_WAIT: MarkWait = %v, want %v", boot.MarkWait, shortWait)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MARK_WAIT": invalid},
				fmt.Sprintf("DISPATCH_TEST_MARK_WAIT=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_MARK_WAIT": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_UNRECORDED_MARK_TTL": func(t *testing.T) {
		const shortTTL = 4 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":               "1",
			"DISPATCH_TEST_UNRECORDED_MARK_TTL": shortTTL.String(),
		})
		if boot.UnrecordedMarkTTL != shortTTL {
			t.Errorf("DISPATCH_TEST_UNRECORDED_MARK_TTL: UnrecordedMarkTTL = %v, want %v", boot.UnrecordedMarkTTL, shortTTL)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_UNRECORDED_MARK_TTL": invalid},
				fmt.Sprintf("DISPATCH_TEST_UNRECORDED_MARK_TTL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_UNRECORDED_MARK_TTL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_ROUTE_ROSTER_TTL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.RouteRosterTTL != 0 {
			t.Errorf("DISPATCH_TEST_ROUTE_ROSTER_TTL unset: RouteRosterTTL = %v, want 0 (the server's own five seconds)", boot.RouteRosterTTL)
		}
		const longTTL = time.Minute
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":            "1",
			"DISPATCH_TEST_ROUTE_ROSTER_TTL": longTTL.String(),
		})
		if boot.RouteRosterTTL != longTTL {
			t.Errorf("DISPATCH_TEST_ROUTE_ROSTER_TTL: RouteRosterTTL = %v, want %v", boot.RouteRosterTTL, longTTL)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.RouteRosterTTL != longTTL {
			t.Errorf("DISPATCH_TEST_ROUTE_ROSTER_TTL: the router is handed RouteRosterTTL = %v, want %v", options.RouteRosterTTL, longTTL)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROUTE_ROSTER_TTL": invalid},
				fmt.Sprintf("DISPATCH_TEST_ROUTE_ROSTER_TTL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_ROUTE_ROSTER_TTL": "1m"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_CREDENTIAL_CHECK": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CredentialCheck != 0 {
			t.Errorf("DISPATCH_TEST_CREDENTIAL_CHECK unset: CredentialCheck = %v, want 0 (the server's own one second)", boot.CredentialCheck)
		}
		const longCheck = 15 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":            "1",
			"DISPATCH_TEST_CREDENTIAL_CHECK": longCheck.String(),
		})
		if boot.CredentialCheck != longCheck {
			t.Errorf("DISPATCH_TEST_CREDENTIAL_CHECK: CredentialCheck = %v, want %v", boot.CredentialCheck, longCheck)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.CredentialCheck != longCheck {
			t.Errorf("DISPATCH_TEST_CREDENTIAL_CHECK: the router is handed CredentialCheck = %v, want %v", options.CredentialCheck, longCheck)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CREDENTIAL_CHECK": invalid},
				fmt.Sprintf("DISPATCH_TEST_CREDENTIAL_CHECK=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_CREDENTIAL_CHECK": "15s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.ListenerTakeoverWindow != 0 {
			t.Errorf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW unset: ListenerTakeoverWindow = %v, want 0 (the server's own twelve seconds)", boot.ListenerTakeoverWindow)
		}
		const shortWindow = time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                    "1",
			"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": shortWindow.String(),
		})
		if boot.ListenerTakeoverWindow != shortWindow {
			t.Errorf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW: ListenerTakeoverWindow = %v, want %v", boot.ListenerTakeoverWindow, shortWindow)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.ListenerTakeoverWindow != shortWindow {
			t.Errorf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW: the router is handed ListenerTakeoverWindow = %v, want %v", options.ListenerTakeoverWindow, shortWindow)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": invalid},
				fmt.Sprintf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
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
	"DISPATCH_TEST_GOING_FROZEN_SEARCH": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.GoingFrozenSearch != nil {
			t.Error("DISPATCH_TEST_GOING_FROZEN_SEARCH unset: GoingFrozenSearch is set, want nil (the local search)")
		}
		frozenFile := func(answer string) string {
			path := filepath.Join(t.TempDir(), "frozen-search.jsonl")
			line := `{"project":"INFRA","words":"What is the status of INFRA-1588?","reads":[{"read_at":"2026-12-20T01:26:06Z","answer":` + answer + `}]}`
			if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
				t.Fatalf("write the frozen search: %v", err)
			}
			return path
		}
		held := frozenFile(`{"results":[],"total":0,"limit":20,"offset":0,"took_ms":1500}`)
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_GOING_FROZEN_SEARCH": held})
		if boot.GoingFrozenSearch == nil {
			t.Fatal("DISPATCH_TEST_GOING_FROZEN_SEARCH set: GoingFrozenSearch is nil")
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.GoingFrozenSearch != boot.GoingFrozenSearch {
			t.Error("DISPATCH_TEST_GOING_FROZEN_SEARCH: the router is not handed the frozen search")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1",
			"DISPATCH_TEST_GOING_FROZEN_SEARCH": frozenFile(`{"results":[],"took_ms":900,"degraded":"meaning_timeout"}`)},
			"read 1 is degraded (meaning_timeout)")
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1",
			"DISPATCH_TEST_GOING_FROZEN_SEARCH": filepath.Join(t.TempDir(), "absent.jsonl")}, "no such file")
		refusedWith(t, map[string]string{"DISPATCH_TEST_GOING_FROZEN_SEARCH": held}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_HORIZON_STALL_AFTER": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.HorizonStallAfter != 0 {
			t.Errorf("DISPATCH_TEST_HORIZON_STALL_AFTER unset: HorizonStallAfter = %v, want 0 (the horizon's own horizonStallAfter, five seconds)", boot.HorizonStallAfter)
		}
		const quick = 250 * time.Millisecond
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":               "1",
			"DISPATCH_TEST_HORIZON_STALL_AFTER": quick.String(),
		})
		if boot.HorizonStallAfter != quick {
			t.Errorf("DISPATCH_TEST_HORIZON_STALL_AFTER: HorizonStallAfter = %v, want %v", boot.HorizonStallAfter, quick)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.HorizonStallAfter != quick {
			t.Errorf("DISPATCH_TEST_HORIZON_STALL_AFTER: the router is handed HorizonStallAfter = %v, want %v", options.HorizonStallAfter, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HORIZON_STALL_AFTER": invalid},
				fmt.Sprintf("DISPATCH_TEST_HORIZON_STALL_AFTER=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HORIZON_STALL_AFTER": "250ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_HORIZON_WARN_EVERY": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.HorizonWarnEvery != 0 {
			t.Errorf("DISPATCH_TEST_HORIZON_WARN_EVERY unset: HorizonWarnEvery = %v, want 0 (the horizon's own horizonWarnEvery, thirty seconds)", boot.HorizonWarnEvery)
		}
		const quick = 250 * time.Millisecond
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":              "1",
			"DISPATCH_TEST_HORIZON_WARN_EVERY": quick.String(),
		})
		if boot.HorizonWarnEvery != quick {
			t.Errorf("DISPATCH_TEST_HORIZON_WARN_EVERY: HorizonWarnEvery = %v, want %v", boot.HorizonWarnEvery, quick)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.HorizonWarnEvery != quick {
			t.Errorf("DISPATCH_TEST_HORIZON_WARN_EVERY: the router is handed HorizonWarnEvery = %v, want %v", options.HorizonWarnEvery, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HORIZON_WARN_EVERY": invalid},
				fmt.Sprintf("DISPATCH_TEST_HORIZON_WARN_EVERY=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HORIZON_WARN_EVERY": "250ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_EDIT_NOTICE_QUIET": func(t *testing.T) {
		const shortQuiet = 3 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":             "1",
			"DISPATCH_TEST_EDIT_NOTICE_QUIET": shortQuiet.String(),
		})
		if boot.EditNoticeQuiet != shortQuiet {
			t.Errorf("DISPATCH_TEST_EDIT_NOTICE_QUIET: EditNoticeQuiet = %v, want %v", boot.EditNoticeQuiet, shortQuiet)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_EDIT_NOTICE_QUIET": invalid},
				fmt.Sprintf("DISPATCH_TEST_EDIT_NOTICE_QUIET=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_EDIT_NOTICE_QUIET": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_RECONCILE_AT_START": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_RECONCILE_AT_START": "1"}); !boot.ReconcileAtStart {
			t.Error("DISPATCH_TEST_RECONCILE_AT_START=1: ReconcileAtStart false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_RECONCILE_AT_START": "true"}); boot.ReconcileAtStart {
			t.Error("DISPATCH_TEST_RECONCILE_AT_START=true: ReconcileAtStart true, want only 1 to set it")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_RECONCILE_AT_START": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_HOLD_DECISIONS_STEP": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HOLD_DECISIONS_STEP": "1"}); !boot.HoldDecisionsStep {
			t.Error("DISPATCH_TEST_HOLD_DECISIONS_STEP=1: HoldDecisionsStep false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HOLD_DECISIONS_STEP": "true"}); boot.HoldDecisionsStep {
			t.Error("DISPATCH_TEST_HOLD_DECISIONS_STEP=true: HoldDecisionsStep true, want only 1 to set it")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOLD_DECISIONS_STEP": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.ArchitectureImportAtStart {
			t.Error("DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START unset: ArchitectureImportAtStart true")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "1"}); !boot.ArchitectureImportAtStart {
			t.Error("DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START=1: ArchitectureImportAtStart false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "true"}); boot.ArchitectureImportAtStart {
			t.Error("DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START=true: ArchitectureImportAtStart true, want only 1 to set it")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "1"}, "DISPATCH_TEST_HOOKS=1 required")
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
	},
	"DISPATCH_TEST_CI_RECONCILE_AT_START": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.CIReconcileAtStart {
			t.Error("DISPATCH_TEST_CI_RECONCILE_AT_START unset: CIReconcileAtStart true")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CI_RECONCILE_AT_START": "1"}); !boot.CIReconcileAtStart {
			t.Error("DISPATCH_TEST_CI_RECONCILE_AT_START=1: CIReconcileAtStart false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CI_RECONCILE_AT_START": "true"}); boot.CIReconcileAtStart {
			t.Error("DISPATCH_TEST_CI_RECONCILE_AT_START=true: CIReconcileAtStart true, want only 1 to set it")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_CI_RECONCILE_AT_START": "1"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_CI_RECONCILE_AT_START")
	},
	"DISPATCH_TEST_CI_RECONCILE_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CIReconcileInterval != 0 {
			t.Errorf("DISPATCH_TEST_CI_RECONCILE_INTERVAL unset: CIReconcileInterval = %v, want 0 (cireconcile.Interval's five minutes)", boot.CIReconcileInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                 "1",
			"DISPATCH_TEST_CI_RECONCILE_INTERVAL": quick.String(),
		})
		if boot.CIReconcileInterval != quick {
			t.Errorf("DISPATCH_TEST_CI_RECONCILE_INTERVAL: CIReconcileInterval = %v, want %v", boot.CIReconcileInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CI_RECONCILE_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_CI_RECONCILE_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_CI_RECONCILE_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.CIReconcilePassDeadline.IsZero() {
			t.Errorf("DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE unset: CIReconcilePassDeadline = %q, want the zero value (the pass bound at its interval)", boot.CIReconcilePassDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 7, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": want.String()})
			if got := boot.CIReconcilePassDeadline; got.String() != want.String() {
				t.Errorf("DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE=%q: CIReconcilePassDeadline = %q, want %q", want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "90s", "0", "2026-12-07"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": invalid},
				fmt.Sprintf("DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE=%q (expected an RFC 3339 moment, or none for no end)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": "none"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE")
	},
	"DISPATCH_TEST_INTAKE_TAKE_DEADLINE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.IntakeTakeDeadline.IsZero() {
			t.Errorf("DISPATCH_TEST_INTAKE_TAKE_DEADLINE unset: IntakeTakeDeadline = %q, want the zero value (each try at production's bounds)", boot.IntakeTakeDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 17, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_INTAKE_TAKE_DEADLINE": want.String()})
			if got := boot.IntakeTakeDeadline; got.String() != want.String() {
				t.Errorf("DISPATCH_TEST_INTAKE_TAKE_DEADLINE=%q: IntakeTakeDeadline = %q, want %q", want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "5s", "0", "2026-12-17"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_INTAKE_TAKE_DEADLINE": invalid},
				fmt.Sprintf("DISPATCH_TEST_INTAKE_TAKE_DEADLINE=%q (expected an RFC 3339 moment, or none for no end)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_INTAKE_TAKE_DEADLINE": "none"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_INTAKE_TAKE_DEADLINE")
	},
	"DISPATCH_TEST_ROOM_QUERY_DEADLINE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.RoomQueryDeadline.IsZero() {
			t.Errorf("DISPATCH_TEST_ROOM_QUERY_DEADLINE unset: RoomQueryDeadline = %q, want the zero value (the room queries' 500 ms budget)", boot.RoomQueryDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 21, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROOM_QUERY_DEADLINE": want.String()})
			if got := boot.RoomQueryDeadline; got.String() != want.String() {
				t.Errorf("DISPATCH_TEST_ROOM_QUERY_DEADLINE=%q: RoomQueryDeadline = %q, want %q", want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "500ms", "0", "2026-12-21"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROOM_QUERY_DEADLINE": invalid},
				fmt.Sprintf("DISPATCH_TEST_ROOM_QUERY_DEADLINE=%q (expected an RFC 3339 moment, or none for no end)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_ROOM_QUERY_DEADLINE": "none"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_ROOM_QUERY_DEADLINE")
	},
	"DISPATCH_TEST_ENVOY_CALL_DEADLINE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.EnvoyCallDeadline.IsZero() {
			t.Errorf("DISPATCH_TEST_ENVOY_CALL_DEADLINE unset: EnvoyCallDeadline = %q, want the zero value (each call's window)", boot.EnvoyCallDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 19, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ENVOY_CALL_DEADLINE": want.String()})
			if got := boot.EnvoyCallDeadline; got.String() != want.String() {
				t.Errorf("DISPATCH_TEST_ENVOY_CALL_DEADLINE=%q: EnvoyCallDeadline = %q, want %q", want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "5s", "0", "2026-12-19"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ENVOY_CALL_DEADLINE": invalid},
				fmt.Sprintf("DISPATCH_TEST_ENVOY_CALL_DEADLINE=%q (expected an RFC 3339 moment, or none for no end)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_ENVOY_CALL_DEADLINE": "none"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_ENVOY_CALL_DEADLINE")

		var reads atomic.Int32
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reads.Add(1)
			_, _ = w.Write([]byte("[]"))
		}))
		defer listener.Close()
		agents := func(overrides map[string]string) *httptest.ResponseRecorder {
			t.Helper()
			overrides["DISPATCH_TEST_HOOKS"] = "1"
			overrides["ENVOY_URL"] = listener.URL
			response := httptest.NewRecorder()
			routerFor(t, resolveWith(t, overrides), routes.AppContextOptions{Store: storetest.Open(t)}).
				ServeHTTP(response, signedIn(t, httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil), "alice"))
			return response
		}
		past := clock.DeadlineAt(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC), true)
		if response := agents(map[string]string{"DISPATCH_TEST_ENVOY_CALL_DEADLINE": past.String()}); response.Code != http.StatusServiceUnavailable ||
			!strings.Contains(response.Body.String(), "the end "+past.String()) || reads.Load() != 0 {
			t.Errorf("DISPATCH_TEST_ENVOY_CALL_DEADLINE=%q: GET /api/v1/agents answered %d %s after %d listener reads, want 503 naming the call's end and no read",
				past, response.Code, response.Body.String(), reads.Load())
		}
		if response := agents(map[string]string{}); response.Code != http.StatusOK || reads.Load() != 1 {
			t.Errorf("unset: GET /api/v1/agents answered %d %s after %d listener reads, want 200 after one", response.Code, response.Body.String(), reads.Load())
		}
	},
	"DISPATCH_TEST_REDELIVERY_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.RedeliveryInterval != 0 {
			t.Errorf("DISPATCH_TEST_REDELIVERY_INTERVAL unset: RedeliveryInterval = %v, want 0 (redeliver.Interval's two minutes)", boot.RedeliveryInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":               "1",
			"DISPATCH_TEST_REDELIVERY_INTERVAL": quick.String(),
		})
		if boot.RedeliveryInterval != quick {
			t.Errorf("DISPATCH_TEST_REDELIVERY_INTERVAL: RedeliveryInterval = %v, want %v", boot.RedeliveryInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_REDELIVERY_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_REDELIVERY_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_REDELIVERY_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.DeliveryReconcileInterval != 0 {
			t.Errorf("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL unset: DeliveryReconcileInterval = %v, want 0 (delivery.ReconcileInterval's five minutes)", boot.DeliveryReconcileInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                       "1",
			"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": quick.String(),
		})
		if boot.DeliveryReconcileInterval != quick {
			t.Errorf("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL: DeliveryReconcileInterval = %v, want %v", boot.DeliveryReconcileInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.ParentPullRequestReadEvery != 0 {
			t.Errorf("DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY unset: ParentPullRequestReadEvery = %v, want 0 (delivery.ParentPullRequestReadEvery's hour)", boot.ParentPullRequestReadEvery)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                          "1",
			"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": quick.String(),
		})
		if boot.ParentPullRequestReadEvery != quick {
			t.Errorf("DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY: ParentPullRequestReadEvery = %v, want %v", boot.ParentPullRequestReadEvery, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": invalid},
				fmt.Sprintf("DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.MaintenanceSweepInterval != 0 {
			t.Errorf("DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL unset: MaintenanceSweepInterval = %v, want 0 (api.MaintenanceSweepInterval's minute)", boot.MaintenanceSweepInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                      "1",
			"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": quick.String(),
		})
		if boot.MaintenanceSweepInterval != quick {
			t.Errorf("DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL: MaintenanceSweepInterval = %v, want %v", boot.MaintenanceSweepInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_PROCESS_HEARTBEAT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.ProcessHeartbeat != 0 {
			t.Errorf("DISPATCH_TEST_PROCESS_HEARTBEAT unset: ProcessHeartbeat = %v, want 0 (processes.HeartbeatInterval's five seconds)", boot.ProcessHeartbeat)
		}
		const quick = 500 * time.Millisecond
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":             "1",
			"DISPATCH_TEST_PROCESS_HEARTBEAT": quick.String(),
		})
		if boot.ProcessHeartbeat != quick {
			t.Errorf("DISPATCH_TEST_PROCESS_HEARTBEAT: ProcessHeartbeat = %v, want %v", boot.ProcessHeartbeat, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_PROCESS_HEARTBEAT": invalid},
				fmt.Sprintf("DISPATCH_TEST_PROCESS_HEARTBEAT=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_PROCESS_HEARTBEAT": "500ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.SearchFillReadTimeout != 0 {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT unset: SearchFillReadTimeout = %v, want 0 (searchFillBounds' client deadline, four seconds past the statement timeout)", boot.SearchFillReadTimeout)
		}
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                    "1",
			"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": stagedPastTheRun.String(),
		})
		if boot.SearchFillReadTimeout != stagedPastTheRun {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT: SearchFillReadTimeout = %v, want %v", boot.SearchFillReadTimeout, stagedPastTheRun)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "6s"},
			`DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT="6s" (expected longer than 6s`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "1.5s"},
			`DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT="1.5s" (expected longer than 1.5s`)
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "2s"}); boot.SearchFillReadTimeout != 2*time.Second {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=2s past a 1.5s statement timeout: SearchFillReadTimeout = %v, want 2s", boot.SearchFillReadTimeout)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CoverageFillTimeout != 0 {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT unset: CoverageFillTimeout = %v, want 0 (embedqueue's own)", boot.CoverageFillTimeout)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": "1s"})
		if boot.CoverageFillTimeout != time.Second {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT: CoverageFillTimeout = %v, want 1s", boot.CoverageFillTimeout)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_COVERAGE_FILL_BACKOFF": func(t *testing.T) {
		const name = "DISPATCH_TEST_COVERAGE_FILL_BACKOFF"
		t.Run("unset", func(t *testing.T) {
			if boot := resolveWith(t, nil); boot.CoverageFillBackoff != 0 {
				t.Errorf("%s unset: CoverageFillBackoff = %v, want 0 (embedqueue's own)", name, boot.CoverageFillBackoff)
			}
		})
		for _, want := range []time.Duration{100 * time.Millisecond, 10 * time.Second} {
			t.Run(want.String(), func(t *testing.T) {
				boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()})
				if boot.CoverageFillBackoff != want {
					t.Errorf("%s: CoverageFillBackoff = %v, want %v", name, boot.CoverageFillBackoff, want)
				}
			})
		}
		t.Run("without_hooks", func(t *testing.T) {
			refusedWith(t, map[string]string{name: "100ms"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		})
		t.Run("above_maximum", func(t *testing.T) {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "11s"},
				name+`="11s" (expected at most 10s`)
		})
		t.Run("nonpositive", func(t *testing.T) {
			for _, invalid := range []string{"0s", "-1s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
					fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
			}
		})
	},
	"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CoverageStatementTimeout != 0 {
			t.Errorf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT unset: CoverageStatementTimeout = %v, want 0 (embedqueue's 10 s)", boot.CoverageStatementTimeout)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": "200ms"})
		if boot.CoverageStatementTimeout != 200*time.Millisecond {
			t.Errorf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT: CoverageStatementTimeout = %v, want 200ms", boot.CoverageStatementTimeout)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": "200ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_COVERAGE_FILL_FAILURES": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CoverageFillFailures != 0 {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_FAILURES unset: CoverageFillFailures = %d, want 0", boot.CoverageFillFailures)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_FAILURES": "2"})
		if boot.CoverageFillFailures != 2 {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_FAILURES: CoverageFillFailures = %d, want 2", boot.CoverageFillFailures)
		}
		for _, invalid := range []string{"two", "-1", "0", "1.5"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_FAILURES": invalid},
				fmt.Sprintf("DISPATCH_TEST_COVERAGE_FILL_FAILURES=%q (expected a positive integer)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_FILL_FAILURES": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{})
		if boot.SearchFillLockTimeout != 0 {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT unset: SearchFillLockTimeout = %v, want 0 (searchFillTableLockTimeout's five seconds)", boot.SearchFillLockTimeout)
		}
		if got, want := searchFillBounds(boot.SearchFillLockTimeout), (searchFillReadBounds{lock: 5 * time.Second, statement: 6 * time.Second, client: 10 * time.Second}); got != want {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT unset: the reads' bounds are %+v, want a deployment's %+v", got, want)
		}
		const quick = 500 * time.Millisecond
		boot = resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                    "1",
			"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": quick.String(),
		})
		if got, want := searchFillBounds(boot.SearchFillLockTimeout), (searchFillReadBounds{lock: quick, statement: quick + time.Second, client: quick + 5*time.Second}); got != want {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=%s: the reads' bounds are %+v, want %+v", quick, got, want)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "1ms"}); boot.SearchFillLockTimeout != time.Millisecond {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=1ms: SearchFillLockTimeout = %v, want 1ms", boot.SearchFillLockTimeout)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "999us"},
			`DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT="999us" (expected at least 1ms`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_BOOT_REPAIR_RETRY": func(t *testing.T) {
		const name = "DISPATCH_TEST_BOOT_REPAIR_RETRY"
		if boot := resolveWith(t, nil); boot.BootRepairRetry != 0 {
			t.Errorf("%s unset: BootRepairRetry = %v, want 0", name, boot.BootRepairRetry)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "100ms"})
		if boot.BootRepairRetry != 100*time.Millisecond {
			t.Errorf("%s: BootRepairRetry = %v, want 100ms", name, boot.BootRepairRetry)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "100ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY": func(t *testing.T) {
		const name = "DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY"
		if boot := resolveWith(t, nil); boot.SearchFillStandbyRetry != 0 {
			t.Errorf("%s unset: SearchFillStandbyRetry = %v, want 0 (the default interval)", name, boot.SearchFillStandbyRetry)
		}
		for _, want := range []time.Duration{500 * time.Millisecond, 10 * time.Second} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()}); boot.SearchFillStandbyRetry != want {
				t.Errorf("%s=%s: SearchFillStandbyRetry = %v, want %v", name, want, boot.SearchFillStandbyRetry, want)
			}
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "11s"},
			name+`="11s" (expected at most 10s`)
		refusedWith(t, map[string]string{name: "500ms"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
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
	"DISPATCH_TEST_HTTP_DRAIN": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.HTTPDrain != 0 {
			t.Errorf("DISPATCH_TEST_HTTP_DRAIN unset: HTTPDrain = %v, want 0 (httpDrainBeforeDocuments' eleven seconds)", boot.HTTPDrain)
		}
		const quick = 2 * time.Second
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HTTP_DRAIN": quick.String()}); boot.HTTPDrain != quick {
			t.Errorf("DISPATCH_TEST_HTTP_DRAIN: HTTPDrain = %v, want %v", boot.HTTPDrain, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HTTP_DRAIN": invalid},
				fmt.Sprintf("DISPATCH_TEST_HTTP_DRAIN=%q (expected a positive Go duration)", invalid))
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HTTP_DRAIN": "11s"}); boot.HTTPDrain != 11*time.Second {
			t.Errorf("DISPATCH_TEST_HTTP_DRAIN=11s: HTTPDrain = %v, want 11s", boot.HTTPDrain)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HTTP_DRAIN": "11.001s"},
			`DISPATCH_TEST_HTTP_DRAIN="11.001s" (expected at most 11s`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_HTTP_DRAIN": "2s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_POOL_BUDGET": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.PoolBudget != 0 {
			t.Errorf("DISPATCH_TEST_POOL_BUDGET unset: PoolBudget = %d, want 0 (production's pool sizes)", boot.PoolBudget)
		}
		least := store.MinBudget()
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_POOL_BUDGET": " " + strconv.Itoa(least) + " "}); boot.PoolBudget != least {
			t.Errorf("DISPATCH_TEST_POOL_BUDGET=%d: PoolBudget = %d", least, boot.PoolBudget)
		}
		for _, invalid := range []string{"x", "-19", "19.5", "+19", strconv.Itoa(least - 1)} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_POOL_BUDGET": invalid},
				fmt.Sprintf("DISPATCH_TEST_POOL_BUDGET=%q (expected a whole number of connections, at least store.MinBudget's %d)", invalid, least))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_POOL_BUDGET": "19"}, "DISPATCH_TEST_HOOKS=1 required")
		database := storetest.Open(t)
		databaseURL := databaseURLOf(t, database) + "&pool_max_conn_idle_time=7m&pool_health_check_period=13s"
		scaled, err := store.ScaledPoolSizes(least)
		if err != nil {
			t.Fatal(err)
		}
		for value, want := range map[string]store.PoolSizes{strconv.Itoa(least): scaled, "": database.Pool.Sizes()} {
			opened, err := openServerStore(context.Background(), resolveWith(t, map[string]string{
				"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_POOL_BUDGET": value, "DATABASE_URL": databaseURL,
			}))
			if err != nil {
				t.Fatalf("DISPATCH_TEST_POOL_BUDGET=%q: open the database: %v", value, err)
			}
			rooms, err := opened.Pool.Rooms()
			if err != nil {
				opened.Pool.Close()
				t.Fatal(err)
			}
			opened.Pool.Close()
			if got := opened.Pool.Sizes(); got != want {
				t.Errorf("DISPATCH_TEST_POOL_BUDGET=%q: the server opened its pools at %+v, want %+v", value, got, want)
			}
			for name, cfg := range map[string]*pgxpool.Config{"shared": opened.Pool.Config(), "rooms": rooms.Config()} {
				if cfg.MaxConnIdleTime != 7*time.Minute || cfg.HealthCheckPeriod != 13*time.Second {
					t.Errorf("DISPATCH_TEST_POOL_BUDGET=%q with idle unset on %s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want the URL's 7m and 13s",
						value, name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod)
				}
			}
		}
	},
	"DISPATCH_TEST_POOL_IDLE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.PoolIdle != 0 {
			t.Errorf("DISPATCH_TEST_POOL_IDLE unset: PoolIdle = %v, want 0 (DATABASE_URL's idle settings, else pgxpool's)", boot.PoolIdle)
		}
		const idle15s = 15 * time.Second
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_POOL_IDLE": " 15s "}); boot.PoolIdle != idle15s {
			t.Errorf("DISPATCH_TEST_POOL_IDLE=15s: PoolIdle = %v, want %v", boot.PoolIdle, idle15s)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_POOL_IDLE": invalid},
				fmt.Sprintf("DISPATCH_TEST_POOL_IDLE=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_POOL_IDLE": "15s"}, "DISPATCH_TEST_HOOKS=1 required")

		database := storetest.Open(t)
		databaseURL := databaseURLOf(t, database) + "&pool_max_conn_idle_time=7m&pool_health_check_period=13s"
		ctx := testwait.Context(t)

		omitted, err := openServerStore(ctx, resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS": "1", "DATABASE_URL": databaseURL,
		}))
		if err != nil {
			t.Fatalf("openServerStore without DISPATCH_TEST_POOL_IDLE: %v", err)
		}
		t.Cleanup(omitted.Pool.Close)
		omittedRooms, err := omitted.Pool.Rooms()
		if err != nil {
			t.Fatal(err)
		}
		for name, cfg := range map[string]*pgxpool.Config{"shared": omitted.Pool.Config(), "rooms": omittedRooms.Config()} {
			if cfg.MaxConnIdleTime != 7*time.Minute || cfg.HealthCheckPeriod != 13*time.Second {
				t.Errorf("DISPATCH_TEST_POOL_IDLE unset on %s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want the URL's 7m and 13s",
					name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod)
			}
		}
		if got, want := omitted.Pool.Sizes(), database.Pool.Sizes(); got != want {
			t.Errorf("DISPATCH_TEST_POOL_IDLE unset: Sizes=%+v, want %+v", got, want)
		}

		idleOnly, err := openServerStore(ctx, resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_POOL_IDLE": "15s", "DATABASE_URL": databaseURL,
		}))
		if err != nil {
			t.Fatalf("openServerStore with DISPATCH_TEST_POOL_IDLE=15s: %v", err)
		}
		t.Cleanup(idleOnly.Pool.Close)
		if got, want := idleOnly.Pool.Sizes(), database.Pool.Sizes(); got != want {
			t.Errorf("DISPATCH_TEST_POOL_IDLE=15s alone: Sizes=%+v, want production %+v", got, want)
		}
		idleOnlyRooms, err := idleOnly.Pool.Rooms()
		if err != nil {
			t.Fatal(err)
		}
		for name, cfg := range map[string]*pgxpool.Config{"shared": idleOnly.Pool.Config(), "rooms": idleOnlyRooms.Config()} {
			if cfg.MaxConnIdleTime != idle15s || cfg.HealthCheckPeriod != 3*time.Second {
				t.Errorf("DISPATCH_TEST_POOL_IDLE=15s on %s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want 15s and 3s",
					name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod)
			}
		}

		least := store.MinBudget()
		scaled, err := store.ScaledPoolSizes(least)
		if err != nil {
			t.Fatal(err)
		}
		const shortIdle = 100 * time.Millisecond
		both, err := openServerStore(ctx, resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":       "1",
			"DISPATCH_TEST_POOL_BUDGET": strconv.Itoa(least),
			"DISPATCH_TEST_POOL_IDLE":   shortIdle.String(),
			"DATABASE_URL":              databaseURL,
		}))
		if err != nil {
			t.Fatalf("openServerStore with budget and idle: %v", err)
		}
		t.Cleanup(both.Pool.Close)
		if got := both.Pool.Sizes(); got != scaled {
			t.Fatalf("budget+idle Sizes=%+v, want %+v", got, scaled)
		}
		bothRooms, err := both.Pool.Rooms()
		if err != nil {
			t.Fatal(err)
		}
		for name, cfg := range map[string]*pgxpool.Config{"shared": both.Pool.Config(), "rooms": bothRooms.Config()} {
			if cfg.MaxConnIdleTime != shortIdle || cfg.HealthCheckPeriod != time.Second {
				t.Fatalf("budget+idle %s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want %v and 1s",
					name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod, shortIdle)
			}
		}
	},
	"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": func(t *testing.T) {
		production := silenceBounds{clock: clock.Real(), probeTimeout: store.HealthProbeTimeout, pause: drainPollInterval}
		if boot := resolveWith(t, map[string]string{}); boot.ShutdownProbe != 0 || shutdownProbes(boot.ShutdownProbe) != production {
			t.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT unset: ShutdownProbe = %v and the shutdown's probes %+v, want 0 and production's %+v (store.HealthProbeTimeout and drainPollInterval between two, on the wall clock)",
				boot.ShutdownProbe, shutdownProbes(boot.ShutdownProbe), production)
		}
		const quick = 120 * time.Millisecond
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": quick.String()}); boot.ShutdownProbe != quick ||
			shutdownProbes(boot.ShutdownProbe) != (silenceBounds{clock: clock.Real(), probeTimeout: quick, pause: 15 * time.Millisecond}) {
			t.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=%s: ShutdownProbe = %v and the shutdown's probes %+v, want %v and a probe of %v with an eighth of it, 15ms, between two, on the wall clock",
				quick, boot.ShutdownProbe, shutdownProbes(boot.ShutdownProbe), quick, quick)
		}
		if got, want := shutdownProbes(4*time.Second), (silenceBounds{clock: clock.Real(), probeTimeout: 4 * time.Second, pause: drainPollInterval}); got != want {
			t.Errorf("a 4s shutdown probe gives the shutdown's probes %+v, want %+v: the pause is never longer than drainPollInterval", got, want)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": "2s"}); boot.ShutdownProbe != 2*time.Second {
			t.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=2s: ShutdownProbe = %v, want 2s", boot.ShutdownProbe)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": "2.001s"},
			`DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT="2.001s" (expected at most 2s`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": "120ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.SearchFillReleaseTimeout != 0 {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT unset: SearchFillReleaseTimeout = %v, want 0 (the fill's hold renewal interval, five seconds)", boot.SearchFillReleaseTimeout)
		}
		const quick = 90 * time.Millisecond
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": quick.String()}); boot.SearchFillReleaseTimeout != quick {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT: SearchFillReleaseTimeout = %v, want %v", boot.SearchFillReleaseTimeout, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": "5s"}); boot.SearchFillReleaseTimeout != 5*time.Second {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=5s: SearchFillReleaseTimeout = %v, want 5s", boot.SearchFillReleaseTimeout)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": "5.001s"},
			`DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT="5.001s" (expected at most 5s`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": "90ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_RATE_READING_BEFORE_RESET": func(t *testing.T) {
		const name = "DISPATCH_TEST_RATE_READING_BEFORE_RESET"
		if boot := resolveWith(t, nil); boot.RateReadingBeforeReset != 0 {
			t.Errorf("%s unset: RateReadingBeforeReset = %v, want 0 (the default lead)", name, boot.RateReadingBeforeReset)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "60s"}); boot.RateReadingBeforeReset != time.Minute {
			t.Errorf("%s=60s: RateReadingBeforeReset = %v, want 60s", name, boot.RateReadingBeforeReset)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "61s"},
			name+`="61s" (expected at most 1m0s`)
		refusedWith(t, map[string]string{name: "60s"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_OIDC_DISCOVERY_RETRY": func(t *testing.T) {
		const name = "DISPATCH_TEST_OIDC_DISCOVERY_RETRY"
		t.Run("unset", func(t *testing.T) {
			if boot := resolveWith(t, nil); boot.OIDCDiscoveryRetry != 0 {
				t.Errorf("%s unset: OIDCDiscoveryRetry = %v, want 0 (the default waits)", name, boot.OIDCDiscoveryRetry)
			}
		})
		t.Run("accepted", func(t *testing.T) {
			for _, want := range []time.Duration{100 * time.Millisecond, time.Second} {
				if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()}); boot.OIDCDiscoveryRetry != want {
					t.Errorf("%s=%s: OIDCDiscoveryRetry = %v, want %v", name, want, boot.OIDCDiscoveryRetry, want)
				}
			}
		})
		t.Run("requires hooks", func(t *testing.T) {
			refusedWith(t, map[string]string{name: "100ms"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		})
		t.Run("rejects above bound", func(t *testing.T) {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "2s"},
				name+`="2s" (expected at most 1s,`)
		})
		t.Run("rejects invalid", func(t *testing.T) {
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
					fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
			}
		})
	},
	"DISPATCH_TEST_ROSTER_UNCACHED": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROSTER_UNCACHED": "1"}); !boot.ListenerRosterUncached {
			t.Error("DISPATCH_TEST_ROSTER_UNCACHED=1: ListenerRosterUncached false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROSTER_UNCACHED": "true"}); boot.ListenerRosterUncached {
			t.Error("DISPATCH_TEST_ROSTER_UNCACHED=true: ListenerRosterUncached true, want only 1 to set it")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_ROSTER_UNCACHED": "1"}, "DISPATCH_TEST_HOOKS=1 required")
		t.Run("router", func(t *testing.T) {
			for value, want := range map[string]int32{"1": 2, "": 1} {
				var calls atomic.Int32
				listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					_, _ = w.Write([]byte("[]"))
				}))
				t.Cleanup(listener.Close)
				router := routerFor(t, resolveWith(t, map[string]string{
					"DISPATCH_TEST_HOOKS":           "1",
					"DISPATCH_TEST_ROSTER_UNCACHED": value,
					"ENVOY_URL":                     listener.URL,
				}), routes.AppContextOptions{Store: storetest.Open(t), Lifetime: t.Context()})
				for range 2 {
					response := httptest.NewRecorder()
					router.ServeHTTP(response, signedIn(t, httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil), "alice"))
					if response.Code != http.StatusOK {
						t.Fatalf("DISPATCH_TEST_ROSTER_UNCACHED=%q: GET /api/v1/agents: %d %s", value, response.Code, response.Body.String())
					}
				}
				if got := calls.Load(); got != want {
					t.Errorf("DISPATCH_TEST_ROSTER_UNCACHED=%q: two GET /api/v1/agents called the listener %d times, want %d", value, got, want)
				}
			}
		})
	},
	"DISPATCH_TEST_EMBEDDER_OFF": func(t *testing.T) {
		if boot := resolveWith(t, azureEmbedEnvironment(map[string]string{
			"DISPATCH_TEST_HOOKS":        "1",
			"DISPATCH_TEST_EMBEDDER_OFF": "1",
		})); !boot.EmbedderOff {
			t.Error("DISPATCH_TEST_EMBEDDER_OFF=1: EmbedderOff false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_EMBEDDER_OFF": "true"}); boot.EmbedderOff {
			t.Error("DISPATCH_TEST_EMBEDDER_OFF=true: EmbedderOff true, want only 1 to set it")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.EmbedderOff {
			t.Error("unset: EmbedderOff true")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_EMBEDDER_OFF": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_CREATE_STAGED": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CREATE_STAGED": "1"}); !boot.CreateStaged {
			t.Error("DISPATCH_TEST_CREATE_STAGED=1: CreateStaged false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CREATE_STAGED": "true"}); boot.CreateStaged {
			t.Error("DISPATCH_TEST_CREATE_STAGED=true: CreateStaged true, want only 1 to set it")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.CreateStaged {
			t.Error("unset: CreateStaged true")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_CREATE_STAGED": "1"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_CREATE_STAGED")
	},
=======
	"DISPATCH_TEST_HOOKS": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.TestHooksEnabled {
			t.Error("DISPATCH_TEST_HOOKS=1: hooks off")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "true"}); boot.TestHooksEnabled {
			t.Error("DISPATCH_TEST_HOOKS=true: hooks on, want only 1 to mount them")
		}
		t.Run("router", func(t *testing.T) {
			for _, hook := range []string{"/api/v1/live/_test/disconnect", "/api/v1/live/_test/rotate"} {
				for value, want := range map[string]int{"1": http.StatusOK, "": http.StatusNotFound} {
					request := signedIn(t, httptest.NewRequest(http.MethodPost, hook, nil), "alice")
					request.Header.Set("Sec-Fetch-Site", "same-origin")
					response := httptest.NewRecorder()
					routerFor(t, resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": value}), routes.AppContextOptions{}).ServeHTTP(response, request)
					if response.Code != want {
						t.Errorf("DISPATCH_TEST_HOOKS=%q: POST %s answered %d %s, want %d", value, hook, response.Code, response.Body.String(), want)
					}
				}
			}
		})
	},
	"DISPATCH_TEST_CUTOVER_HOLD_DIR": func(t *testing.T) {
		const name = "DISPATCH_TEST_CUTOVER_HOLD_DIR"
		dir := t.TempDir()
		refusedWith(t, map[string]string{name: dir}, "DISPATCH_TEST_HOOKS=1 required")
		if !startup.CutoverTestHooks {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: dir}, "requires a build with the testhooks tag")
			return
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "relative"}, "must name an absolute directory")
		if got := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: dir}).TestCutoverHoldDirectory; got != dir {
			t.Errorf("cutover hold directory = %q, want %q", got, dir)
		}
	},
	"DISPATCH_TEST_SETTLE_DELAY": func(t *testing.T) {
		const longDelay = 30 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":        "1",
			"DISPATCH_TEST_SETTLE_DELAY": longDelay.String(),
		})
		if boot.SettleDelay != longDelay {
			t.Errorf("DISPATCH_TEST_SETTLE_DELAY: SettleDelay = %v, want %v", boot.SettleDelay, longDelay)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SETTLE_DELAY": invalid},
				fmt.Sprintf("DISPATCH_TEST_SETTLE_DELAY=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_SETTLE_DELAY": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD": func(t *testing.T) {
		const name = "DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.SettlementResumePeriod != 0 {
			t.Errorf("unset %s = %s, want 0 to keep the production cadence", name, boot.SettlementResumePeriod)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "5s"})
		if boot.SettlementResumePeriod != 5*time.Second {
			t.Errorf("%s: period = %s, want 5s", name, boot.SettlementResumePeriod)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "5s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_STREAM_KEEP_PERIOD": func(t *testing.T) {
		const name = "DISPATCH_TEST_STREAM_KEEP_PERIOD"
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "2s"})
		if boot.StreamKeepPeriod != 2*time.Second {
			t.Errorf("%s: period = %s, want 2s", name, boot.StreamKeepPeriod)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "0s"}, `DISPATCH_TEST_STREAM_KEEP_PERIOD="0s" (expected a positive Go duration)`)
		refusedWith(t, map[string]string{name: "2s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_MARK_WAIT": func(t *testing.T) {
		const shortWait = 250 * time.Millisecond
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":     "1",
			"DISPATCH_TEST_MARK_WAIT": shortWait.String(),
		})
		if boot.MarkWait != shortWait {
			t.Errorf("DISPATCH_TEST_MARK_WAIT: MarkWait = %v, want %v", boot.MarkWait, shortWait)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MARK_WAIT": invalid},
				fmt.Sprintf("DISPATCH_TEST_MARK_WAIT=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_MARK_WAIT": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_UNRECORDED_MARK_TTL": func(t *testing.T) {
		const shortTTL = 4 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":               "1",
			"DISPATCH_TEST_UNRECORDED_MARK_TTL": shortTTL.String(),
		})
		if boot.UnrecordedMarkTTL != shortTTL {
			t.Errorf("DISPATCH_TEST_UNRECORDED_MARK_TTL: UnrecordedMarkTTL = %v, want %v", boot.UnrecordedMarkTTL, shortTTL)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_UNRECORDED_MARK_TTL": invalid},
				fmt.Sprintf("DISPATCH_TEST_UNRECORDED_MARK_TTL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_UNRECORDED_MARK_TTL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_ROUTE_ROSTER_TTL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.RouteRosterTTL != 0 {
			t.Errorf("DISPATCH_TEST_ROUTE_ROSTER_TTL unset: RouteRosterTTL = %v, want 0 (the server's own five seconds)", boot.RouteRosterTTL)
		}
		const longTTL = time.Minute
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":            "1",
			"DISPATCH_TEST_ROUTE_ROSTER_TTL": longTTL.String(),
		})
		if boot.RouteRosterTTL != longTTL {
			t.Errorf("DISPATCH_TEST_ROUTE_ROSTER_TTL: RouteRosterTTL = %v, want %v", boot.RouteRosterTTL, longTTL)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.RouteRosterTTL != longTTL {
			t.Errorf("DISPATCH_TEST_ROUTE_ROSTER_TTL: the router is handed RouteRosterTTL = %v, want %v", options.RouteRosterTTL, longTTL)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROUTE_ROSTER_TTL": invalid},
				fmt.Sprintf("DISPATCH_TEST_ROUTE_ROSTER_TTL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_ROUTE_ROSTER_TTL": "1m"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_CREDENTIAL_CHECK": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CredentialCheck != 0 {
			t.Errorf("DISPATCH_TEST_CREDENTIAL_CHECK unset: CredentialCheck = %v, want 0 (the server's own one second)", boot.CredentialCheck)
		}
		const longCheck = 15 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":            "1",
			"DISPATCH_TEST_CREDENTIAL_CHECK": longCheck.String(),
		})
		if boot.CredentialCheck != longCheck {
			t.Errorf("DISPATCH_TEST_CREDENTIAL_CHECK: CredentialCheck = %v, want %v", boot.CredentialCheck, longCheck)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.CredentialCheck != longCheck {
			t.Errorf("DISPATCH_TEST_CREDENTIAL_CHECK: the router is handed CredentialCheck = %v, want %v", options.CredentialCheck, longCheck)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CREDENTIAL_CHECK": invalid},
				fmt.Sprintf("DISPATCH_TEST_CREDENTIAL_CHECK=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_CREDENTIAL_CHECK": "15s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.ListenerTakeoverWindow != 0 {
			t.Errorf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW unset: ListenerTakeoverWindow = %v, want 0 (the server's own twelve seconds)", boot.ListenerTakeoverWindow)
		}
		const shortWindow = time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                    "1",
			"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": shortWindow.String(),
		})
		if boot.ListenerTakeoverWindow != shortWindow {
			t.Errorf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW: ListenerTakeoverWindow = %v, want %v", boot.ListenerTakeoverWindow, shortWindow)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.ListenerTakeoverWindow != shortWindow {
			t.Errorf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW: the router is handed ListenerTakeoverWindow = %v, want %v", options.ListenerTakeoverWindow, shortWindow)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": invalid},
				fmt.Sprintf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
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
	"DISPATCH_TEST_GOING_FROZEN_SEARCH": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.GoingFrozenSearch != nil {
			t.Error("DISPATCH_TEST_GOING_FROZEN_SEARCH unset: GoingFrozenSearch is set, want nil (the local search)")
		}
		frozenFile := func(answer string) string {
			path := filepath.Join(t.TempDir(), "frozen-search.jsonl")
			line := `{"project":"INFRA","words":"What is the status of INFRA-1588?","reads":[{"read_at":"2026-12-20T01:26:06Z","answer":` + answer + `}]}`
			if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
				t.Fatalf("write the frozen search: %v", err)
			}
			return path
		}
		held := frozenFile(`{"results":[],"total":0,"limit":20,"offset":0,"took_ms":1500}`)
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_GOING_FROZEN_SEARCH": held})
		if boot.GoingFrozenSearch == nil {
			t.Fatal("DISPATCH_TEST_GOING_FROZEN_SEARCH set: GoingFrozenSearch is nil")
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.GoingFrozenSearch != boot.GoingFrozenSearch {
			t.Error("DISPATCH_TEST_GOING_FROZEN_SEARCH: the router is not handed the frozen search")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1",
			"DISPATCH_TEST_GOING_FROZEN_SEARCH": frozenFile(`{"results":[],"took_ms":900,"degraded":"meaning_timeout"}`)},
			"read 1 is degraded (meaning_timeout)")
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1",
			"DISPATCH_TEST_GOING_FROZEN_SEARCH": filepath.Join(t.TempDir(), "absent.jsonl")}, "no such file")
		refusedWith(t, map[string]string{"DISPATCH_TEST_GOING_FROZEN_SEARCH": held}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_HORIZON_STALL_AFTER": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.HorizonStallAfter != 0 {
			t.Errorf("DISPATCH_TEST_HORIZON_STALL_AFTER unset: HorizonStallAfter = %v, want 0 (the horizon's own horizonStallAfter, five seconds)", boot.HorizonStallAfter)
		}
		const quick = 250 * time.Millisecond
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":               "1",
			"DISPATCH_TEST_HORIZON_STALL_AFTER": quick.String(),
		})
		if boot.HorizonStallAfter != quick {
			t.Errorf("DISPATCH_TEST_HORIZON_STALL_AFTER: HorizonStallAfter = %v, want %v", boot.HorizonStallAfter, quick)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.HorizonStallAfter != quick {
			t.Errorf("DISPATCH_TEST_HORIZON_STALL_AFTER: the router is handed HorizonStallAfter = %v, want %v", options.HorizonStallAfter, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HORIZON_STALL_AFTER": invalid},
				fmt.Sprintf("DISPATCH_TEST_HORIZON_STALL_AFTER=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HORIZON_STALL_AFTER": "250ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_HORIZON_WARN_EVERY": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.HorizonWarnEvery != 0 {
			t.Errorf("DISPATCH_TEST_HORIZON_WARN_EVERY unset: HorizonWarnEvery = %v, want 0 (the horizon's own horizonWarnEvery, thirty seconds)", boot.HorizonWarnEvery)
		}
		const quick = 250 * time.Millisecond
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":              "1",
			"DISPATCH_TEST_HORIZON_WARN_EVERY": quick.String(),
		})
		if boot.HorizonWarnEvery != quick {
			t.Errorf("DISPATCH_TEST_HORIZON_WARN_EVERY: HorizonWarnEvery = %v, want %v", boot.HorizonWarnEvery, quick)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.HorizonWarnEvery != quick {
			t.Errorf("DISPATCH_TEST_HORIZON_WARN_EVERY: the router is handed HorizonWarnEvery = %v, want %v", options.HorizonWarnEvery, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HORIZON_WARN_EVERY": invalid},
				fmt.Sprintf("DISPATCH_TEST_HORIZON_WARN_EVERY=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HORIZON_WARN_EVERY": "250ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_BLOCK_INDEX_WAKE": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_TEST_BLOCK_INDEX_WAKE": "1"}, "DISPATCH_TEST_HOOKS=1 required")
		if boot := resolveWith(t, map[string]string{}); boot.BlockIndexTestWake {
			t.Error("the block-index wake is enabled without a test setting")
		}
		if boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_BLOCK_INDEX_WAKE": "1",
		}); !boot.BlockIndexTestWake {
			t.Error("the test setting did not enable the block-index wake")
		}
	},
	migrateTestRetryBudgetSetting: func(t *testing.T) {
		refusedWith(t, map[string]string{migrateTestRetryBudgetSetting: "6s"}, "DISPATCH_TEST_HOOKS=1 required")
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", migrateTestRetryBudgetSetting: "0s"}, "expected a positive Go duration")
		if boot := resolveWith(t, map[string]string{}); boot.MigrateTestRetryBudget != 0 {
			t.Errorf("default migration retry budget = %s; want the zero value that keeps production's", boot.MigrateTestRetryBudget)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", migrateTestRetryBudgetSetting: "6s"}); boot.MigrateTestRetryBudget != 6*time.Second {
			t.Errorf("migration retry budget = %s; want 6s", boot.MigrateTestRetryBudget)
		}
	},
	cursorFillBatchSetting: func(t *testing.T) {
		refusedWith(t, map[string]string{cursorFillBatchSetting: "16"}, "DISPATCH_TEST_HOOKS=1 required")
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", cursorFillBatchSetting: "0"}, "expected a positive integer")
		if boot := resolveWith(t, map[string]string{}); boot.CursorFillBatchSize != 0 {
			t.Fatalf("default cursor-fill batch override = %d; want 0 to keep the production batch", boot.CursorFillBatchSize)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", cursorFillBatchSetting: "16"}); boot.CursorFillBatchSize != 16 {
			t.Fatalf("cursor-fill batch override = %d; want 16", boot.CursorFillBatchSize)
		}
	},
	"DISPATCH_TEST_EDIT_NOTICE_QUIET": func(t *testing.T) {
		const shortQuiet = 3 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":             "1",
			"DISPATCH_TEST_EDIT_NOTICE_QUIET": shortQuiet.String(),
		})
		if boot.EditNoticeQuiet != shortQuiet {
			t.Errorf("DISPATCH_TEST_EDIT_NOTICE_QUIET: EditNoticeQuiet = %v, want %v", boot.EditNoticeQuiet, shortQuiet)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_EDIT_NOTICE_QUIET": invalid},
				fmt.Sprintf("DISPATCH_TEST_EDIT_NOTICE_QUIET=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_EDIT_NOTICE_QUIET": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_RECONCILE_AT_START": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_RECONCILE_AT_START": "1"}); !boot.ReconcileAtStart {
			t.Error("DISPATCH_TEST_RECONCILE_AT_START=1: ReconcileAtStart false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_RECONCILE_AT_START": "true"}); boot.ReconcileAtStart {
			t.Error("DISPATCH_TEST_RECONCILE_AT_START=true: ReconcileAtStart true, want only 1 to set it")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_RECONCILE_AT_START": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_MIGRATE_WAIT_ONCE": func(t *testing.T) {
		const name = "DISPATCH_TEST_MIGRATE_WAIT_ONCE"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1"}); !boot.MigrateWaitOnce {
			t.Errorf("%s=1: MigrateWaitOnce false", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "true"}); boot.MigrateWaitOnce {
			t.Errorf("%s=true: MigrateWaitOnce true, want only 1 to set it", name)
		}
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_HOLD_DECISIONS_STEP": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HOLD_DECISIONS_STEP": "1"}); !boot.HoldDecisionsStep {
			t.Error("DISPATCH_TEST_HOLD_DECISIONS_STEP=1: HoldDecisionsStep false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HOLD_DECISIONS_STEP": "true"}); boot.HoldDecisionsStep {
			t.Error("DISPATCH_TEST_HOLD_DECISIONS_STEP=true: HoldDecisionsStep true, want only 1 to set it")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOLD_DECISIONS_STEP": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.ArchitectureImportAtStart {
			t.Error("DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START unset: ArchitectureImportAtStart true")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "1"}); !boot.ArchitectureImportAtStart {
			t.Error("DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START=1: ArchitectureImportAtStart false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "true"}); boot.ArchitectureImportAtStart {
			t.Error("DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START=true: ArchitectureImportAtStart true, want only 1 to set it")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "1"}, "DISPATCH_TEST_HOOKS=1 required")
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
	},
	"DISPATCH_TEST_CI_RECONCILE_AT_START": func(t *testing.T) {
		const name = "DISPATCH_TEST_CI_RECONCILE_AT_START"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.CIReconcileAtStart {
			t.Errorf("%s unset: CIReconcileAtStart true", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1"}); !boot.CIReconcileAtStart {
			t.Errorf("%s=1: CIReconcileAtStart false", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "true"}); boot.CIReconcileAtStart {
			t.Errorf("%s=true: CIReconcileAtStart true, want only 1 to set it", name)
		}
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_CI_RECONCILE_INTERVAL": func(t *testing.T) {
		const name = "DISPATCH_TEST_CI_RECONCILE_INTERVAL"
		if boot := resolveWith(t, nil); boot.CIReconcileInterval != 0 {
			t.Errorf("%s unset: CIReconcileInterval = %v, want zero to use the production interval", name, boot.CIReconcileInterval)
		}
		const quick = 2 * time.Second
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: quick.String()}); boot.CIReconcileInterval != quick {
			t.Errorf("%s: CIReconcileInterval = %v, want %v", name, boot.CIReconcileInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid}, fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "1s"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": func(t *testing.T) {
		const name = "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.CIReconcilePassDeadline.IsZero() {
			t.Errorf("%s unset: CIReconcilePassDeadline = %q, want zero", name, boot.CIReconcilePassDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 7, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()})
			if got := boot.CIReconcilePassDeadline; got.String() != want.String() {
				t.Errorf("%s=%q: CIReconcilePassDeadline = %q, want %q", name, want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "90s", "0", "2026-12-07"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected an RFC 3339 moment, or none for no end)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "none"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE": func(t *testing.T) {
		const name = "DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.DeliveryReconcilePassDeadline.IsZero() {
			t.Errorf("%s unset: DeliveryReconcilePassDeadline = %q, want the zero value (the pass bound at its interval)", name, boot.DeliveryReconcilePassDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 7, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()})
			if got := boot.DeliveryReconcilePassDeadline; got.String() != want.String() {
				t.Errorf("%s=%q: DeliveryReconcilePassDeadline = %q, want %q", name, want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "90s", "0", "2026-12-07"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected an RFC 3339 moment, or none for no end)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "none"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_DELIVERY_SHORT_HOLDS": func(t *testing.T) {
		const name = "DISPATCH_TEST_DELIVERY_SHORT_HOLDS"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1"}); !boot.DeliveryShortHolds {
			t.Errorf("%s=1 did not select shorter delivery holds", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.DeliveryShortHolds {
			t.Errorf("%s unset selected shorter delivery holds", name)
		}
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_DELIVERY_STANDBY_REPORTS": func(t *testing.T) {
		const name = "DISPATCH_TEST_DELIVERY_STANDBY_REPORTS"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1"}); !boot.DeliveryStandbyReports {
			t.Errorf("%s=1 did not select reports of every standby decision", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.DeliveryStandbyReports {
			t.Errorf("%s unset did not keep the normal reporting interval", name)
		}
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_INTAKE_TAKE_DEADLINE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.IntakeTakeDeadline.IsZero() {
			t.Errorf("DISPATCH_TEST_INTAKE_TAKE_DEADLINE unset: IntakeTakeDeadline = %q, want the zero value (each try at production's bounds)", boot.IntakeTakeDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 17, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_INTAKE_TAKE_DEADLINE": want.String()})
			if got := boot.IntakeTakeDeadline; got.String() != want.String() {
				t.Errorf("DISPATCH_TEST_INTAKE_TAKE_DEADLINE=%q: IntakeTakeDeadline = %q, want %q", want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "5s", "0", "2026-12-17"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_INTAKE_TAKE_DEADLINE": invalid},
				fmt.Sprintf("DISPATCH_TEST_INTAKE_TAKE_DEADLINE=%q (expected an RFC 3339 moment, or none for no end)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_INTAKE_TAKE_DEADLINE": "none"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_INTAKE_TAKE_DEADLINE")
	},
	"DISPATCH_TEST_ROOM_QUERY_DEADLINE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.RoomQueryDeadline.IsZero() {
			t.Errorf("DISPATCH_TEST_ROOM_QUERY_DEADLINE unset: RoomQueryDeadline = %q, want the zero value (the room queries' 500 ms budget)", boot.RoomQueryDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 21, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROOM_QUERY_DEADLINE": want.String()})
			if got := boot.RoomQueryDeadline; got.String() != want.String() {
				t.Errorf("DISPATCH_TEST_ROOM_QUERY_DEADLINE=%q: RoomQueryDeadline = %q, want %q", want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "500ms", "0", "2026-12-21"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROOM_QUERY_DEADLINE": invalid},
				fmt.Sprintf("DISPATCH_TEST_ROOM_QUERY_DEADLINE=%q (expected an RFC 3339 moment, or none for no end)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_ROOM_QUERY_DEADLINE": "none"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_ROOM_QUERY_DEADLINE")
	},
	"DISPATCH_TEST_ENVOY_CALL_DEADLINE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.EnvoyCallDeadline.IsZero() {
			t.Errorf("DISPATCH_TEST_ENVOY_CALL_DEADLINE unset: EnvoyCallDeadline = %q, want the zero value (each call's window)", boot.EnvoyCallDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 19, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ENVOY_CALL_DEADLINE": want.String()})
			if got := boot.EnvoyCallDeadline; got.String() != want.String() {
				t.Errorf("DISPATCH_TEST_ENVOY_CALL_DEADLINE=%q: EnvoyCallDeadline = %q, want %q", want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "5s", "0", "2026-12-19"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ENVOY_CALL_DEADLINE": invalid},
				fmt.Sprintf("DISPATCH_TEST_ENVOY_CALL_DEADLINE=%q (expected an RFC 3339 moment, or none for no end)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_ENVOY_CALL_DEADLINE": "none"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_ENVOY_CALL_DEADLINE")

		var reads atomic.Int32
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reads.Add(1)
			_, _ = w.Write([]byte("[]"))
		}))
		defer listener.Close()
		agents := func(overrides map[string]string) *httptest.ResponseRecorder {
			t.Helper()
			overrides["DISPATCH_TEST_HOOKS"] = "1"
			overrides["ENVOY_URL"] = listener.URL
			response := httptest.NewRecorder()
			routerFor(t, resolveWith(t, overrides), routes.AppContextOptions{Store: storetest.Open(t)}).
				ServeHTTP(response, signedIn(t, httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil), "alice"))
			return response
		}
		past := clock.DeadlineAt(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC), true)
		if response := agents(map[string]string{"DISPATCH_TEST_ENVOY_CALL_DEADLINE": past.String()}); response.Code != http.StatusServiceUnavailable ||
			!strings.Contains(response.Body.String(), "the end "+past.String()) || reads.Load() != 0 {
			t.Errorf("DISPATCH_TEST_ENVOY_CALL_DEADLINE=%q: GET /api/v1/agents answered %d %s after %d listener reads, want 503 naming the call's end and no read",
				past, response.Code, response.Body.String(), reads.Load())
		}
		if response := agents(map[string]string{}); response.Code != http.StatusOK || reads.Load() != 1 {
			t.Errorf("unset: GET /api/v1/agents answered %d %s after %d listener reads, want 200 after one", response.Code, response.Body.String(), reads.Load())
		}
	},
	"DISPATCH_TEST_REDELIVERY_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.RedeliveryInterval != 0 {
			t.Errorf("DISPATCH_TEST_REDELIVERY_INTERVAL unset: RedeliveryInterval = %v, want 0 (redeliver.Interval's two minutes)", boot.RedeliveryInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":               "1",
			"DISPATCH_TEST_REDELIVERY_INTERVAL": quick.String(),
		})
		if boot.RedeliveryInterval != quick {
			t.Errorf("DISPATCH_TEST_REDELIVERY_INTERVAL: RedeliveryInterval = %v, want %v", boot.RedeliveryInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_REDELIVERY_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_REDELIVERY_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_REDELIVERY_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.DeliveryReconcileInterval != 0 {
			t.Errorf("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL unset: DeliveryReconcileInterval = %v, want 0 (delivery.ReconcileInterval's five minutes)", boot.DeliveryReconcileInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                       "1",
			"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": quick.String(),
		})
		if boot.DeliveryReconcileInterval != quick {
			t.Errorf("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL: DeliveryReconcileInterval = %v, want %v", boot.DeliveryReconcileInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.ParentPullRequestReadEvery != 0 {
			t.Errorf("DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY unset: ParentPullRequestReadEvery = %v, want 0 (delivery.ParentPullRequestReadEvery's hour)", boot.ParentPullRequestReadEvery)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                          "1",
			"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": quick.String(),
		})
		if boot.ParentPullRequestReadEvery != quick {
			t.Errorf("DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY: ParentPullRequestReadEvery = %v, want %v", boot.ParentPullRequestReadEvery, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": invalid},
				fmt.Sprintf("DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.MaintenanceSweepInterval != 0 {
			t.Errorf("DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL unset: MaintenanceSweepInterval = %v, want 0 (api.MaintenanceSweepInterval's minute)", boot.MaintenanceSweepInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                      "1",
			"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": quick.String(),
		})
		if boot.MaintenanceSweepInterval != quick {
			t.Errorf("DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL: MaintenanceSweepInterval = %v, want %v", boot.MaintenanceSweepInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_PROCESS_HEARTBEAT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.ProcessHeartbeat != 0 {
			t.Errorf("DISPATCH_TEST_PROCESS_HEARTBEAT unset: ProcessHeartbeat = %v, want 0 (processes.HeartbeatInterval's five seconds)", boot.ProcessHeartbeat)
		}
		const quick = 500 * time.Millisecond
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":             "1",
			"DISPATCH_TEST_PROCESS_HEARTBEAT": quick.String(),
		})
		if boot.ProcessHeartbeat != quick {
			t.Errorf("DISPATCH_TEST_PROCESS_HEARTBEAT: ProcessHeartbeat = %v, want %v", boot.ProcessHeartbeat, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_PROCESS_HEARTBEAT": invalid},
				fmt.Sprintf("DISPATCH_TEST_PROCESS_HEARTBEAT=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_PROCESS_HEARTBEAT": "500ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.SearchFillReadTimeout != 0 {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT unset: SearchFillReadTimeout = %v, want 0 (searchFillBounds' client deadline, four seconds past the statement timeout)", boot.SearchFillReadTimeout)
		}
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                    "1",
			"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": stagedPastTheRun.String(),
		})
		if boot.SearchFillReadTimeout != stagedPastTheRun {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT: SearchFillReadTimeout = %v, want %v", boot.SearchFillReadTimeout, stagedPastTheRun)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "6s"},
			`DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT="6s" (expected longer than 6s`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "1.5s"},
			`DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT="1.5s" (expected longer than 1.5s`)
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "2s"}); boot.SearchFillReadTimeout != 2*time.Second {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=2s past a 1.5s statement timeout: SearchFillReadTimeout = %v, want 2s", boot.SearchFillReadTimeout)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CoverageFillTimeout != 0 {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT unset: CoverageFillTimeout = %v, want 0 (embedqueue's own)", boot.CoverageFillTimeout)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": "1s"})
		if boot.CoverageFillTimeout != time.Second {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT: CoverageFillTimeout = %v, want 1s", boot.CoverageFillTimeout)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_COVERAGE_FILL_BACKOFF": func(t *testing.T) {
		const name = "DISPATCH_TEST_COVERAGE_FILL_BACKOFF"
		t.Run("unset", func(t *testing.T) {
			if boot := resolveWith(t, nil); boot.CoverageFillBackoff != 0 {
				t.Errorf("%s unset: CoverageFillBackoff = %v, want 0 (embedqueue's own)", name, boot.CoverageFillBackoff)
			}
		})
		for _, want := range []time.Duration{100 * time.Millisecond, 10 * time.Second} {
			t.Run(want.String(), func(t *testing.T) {
				boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()})
				if boot.CoverageFillBackoff != want {
					t.Errorf("%s: CoverageFillBackoff = %v, want %v", name, boot.CoverageFillBackoff, want)
				}
			})
		}
		t.Run("without_hooks", func(t *testing.T) {
			refusedWith(t, map[string]string{name: "100ms"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		})
		t.Run("above_maximum", func(t *testing.T) {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "11s"},
				name+`="11s" (expected at most 10s`)
		})
		t.Run("nonpositive", func(t *testing.T) {
			for _, invalid := range []string{"0s", "-1s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
					fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
			}
		})
	},
	"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CoverageStatementTimeout != 0 {
			t.Errorf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT unset: CoverageStatementTimeout = %v, want 0 (embedqueue's 10 s)", boot.CoverageStatementTimeout)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": "200ms"})
		if boot.CoverageStatementTimeout != 200*time.Millisecond {
			t.Errorf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT: CoverageStatementTimeout = %v, want 200ms", boot.CoverageStatementTimeout)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": "200ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_COVERAGE_FILL_FAILURES": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CoverageFillFailures != 0 {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_FAILURES unset: CoverageFillFailures = %d, want 0", boot.CoverageFillFailures)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_FAILURES": "2"})
		if boot.CoverageFillFailures != 2 {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_FAILURES: CoverageFillFailures = %d, want 2", boot.CoverageFillFailures)
		}
		for _, invalid := range []string{"two", "-1", "0", "1.5"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_FAILURES": invalid},
				fmt.Sprintf("DISPATCH_TEST_COVERAGE_FILL_FAILURES=%q (expected a positive integer)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_FILL_FAILURES": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{})
		if boot.SearchFillLockTimeout != 0 {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT unset: SearchFillLockTimeout = %v, want 0 (searchFillTableLockTimeout's five seconds)", boot.SearchFillLockTimeout)
		}
		if got, want := searchFillBounds(boot.SearchFillLockTimeout), (searchFillReadBounds{lock: 5 * time.Second, statement: 6 * time.Second, client: 10 * time.Second}); got != want {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT unset: the reads' bounds are %+v, want a deployment's %+v", got, want)
		}
		const quick = 500 * time.Millisecond
		boot = resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                    "1",
			"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": quick.String(),
		})
		if got, want := searchFillBounds(boot.SearchFillLockTimeout), (searchFillReadBounds{lock: quick, statement: quick + time.Second, client: quick + 5*time.Second}); got != want {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=%s: the reads' bounds are %+v, want %+v", quick, got, want)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "1ms"}); boot.SearchFillLockTimeout != time.Millisecond {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=1ms: SearchFillLockTimeout = %v, want 1ms", boot.SearchFillLockTimeout)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "999us"},
			`DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT="999us" (expected at least 1ms`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_BOOT_REPAIR_RETRY": func(t *testing.T) {
		const name = "DISPATCH_TEST_BOOT_REPAIR_RETRY"
		if boot := resolveWith(t, nil); boot.BootRepairRetry != 0 {
			t.Errorf("%s unset: BootRepairRetry = %v, want 0", name, boot.BootRepairRetry)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "100ms"})
		if boot.BootRepairRetry != 100*time.Millisecond {
			t.Errorf("%s: BootRepairRetry = %v, want 100ms", name, boot.BootRepairRetry)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "100ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY": func(t *testing.T) {
		const name = "DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY"
		if boot := resolveWith(t, nil); boot.SearchFillStandbyRetry != 0 {
			t.Errorf("%s unset: SearchFillStandbyRetry = %v, want 0 (the default interval)", name, boot.SearchFillStandbyRetry)
		}
		for _, want := range []time.Duration{500 * time.Millisecond, 10 * time.Second} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()}); boot.SearchFillStandbyRetry != want {
				t.Errorf("%s=%s: SearchFillStandbyRetry = %v, want %v", name, want, boot.SearchFillStandbyRetry, want)
			}
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "11s"},
			name+`="11s" (expected at most 10s`)
		refusedWith(t, map[string]string{name: "500ms"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD": func(t *testing.T) {
		const name = "DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD"
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1"}); !boot.SearchFillShortHold {
			t.Errorf("%s=1 did not select the shorter hold", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.SearchFillShortHold {
			t.Errorf("%s unset selected the shorter hold", name)
		}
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
	"DISPATCH_TEST_HTTP_DRAIN": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.HTTPDrain != 0 {
			t.Errorf("DISPATCH_TEST_HTTP_DRAIN unset: HTTPDrain = %v, want 0 (httpDrainBeforeDocuments' eleven seconds)", boot.HTTPDrain)
		}
		const quick = 2 * time.Second
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HTTP_DRAIN": quick.String()}); boot.HTTPDrain != quick {
			t.Errorf("DISPATCH_TEST_HTTP_DRAIN: HTTPDrain = %v, want %v", boot.HTTPDrain, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HTTP_DRAIN": invalid},
				fmt.Sprintf("DISPATCH_TEST_HTTP_DRAIN=%q (expected a positive Go duration)", invalid))
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HTTP_DRAIN": "11s"}); boot.HTTPDrain != 11*time.Second {
			t.Errorf("DISPATCH_TEST_HTTP_DRAIN=11s: HTTPDrain = %v, want 11s", boot.HTTPDrain)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HTTP_DRAIN": "11.001s"},
			`DISPATCH_TEST_HTTP_DRAIN="11.001s" (expected at most 11s`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_HTTP_DRAIN": "2s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_DELIVERY_COMMIT": func(t *testing.T) {
		seamOf := func(t *testing.T, values map[string]string) func(context.Context, string, string) error {
			t.Helper()
			return appContextOptions(resolveWith(t, values), routes.AppContextOptions{}).BeforeDeliveryCommit
		}
		for _, mode := range []string{"hold", "rollback"} {
			values := map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DELIVERY_COMMIT": mode}
			if boot := resolveWith(t, values); boot.DeliveryCommit != mode {
				t.Errorf("DISPATCH_TEST_DELIVERY_COMMIT=%s: DeliveryCommit = %q", mode, boot.DeliveryCommit)
			}
			if seamOf(t, values) == nil {
				t.Errorf("DISPATCH_TEST_DELIVERY_COMMIT=%s: the router takes no seam, so every delivery write would commit", mode)
			}
		}
		unset := map[string]string{"DISPATCH_TEST_HOOKS": "1"}
		if boot := resolveWith(t, unset); boot.DeliveryCommit != "" {
			t.Errorf("unset: DeliveryCommit = %q", boot.DeliveryCommit)
		}
		if seamOf(t, unset) != nil {
			t.Error("unset: the router takes a seam, want every delivery write committing")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DELIVERY_COMMIT": "1"},
			`DISPATCH_TEST_DELIVERY_COMMIT="1" (expected hold, rollback or unset)`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_DELIVERY_COMMIT": "hold"},
			"DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_DELIVERY_COMMIT")
		rollback := seamOf(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DELIVERY_COMMIT": "rollback"})
		if err := rollback(context.Background(), "comment", "c-1"); err == nil {
			t.Error("rollback: the seam answered no error, so the write would commit")
		}
		hold := seamOf(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DELIVERY_COMMIT": "hold"})
		ended, endRequest := context.WithCancel(context.Background())
		endRequest()
		if err := hold(ended, "comment", "c-2"); err != context.Canceled {
			t.Errorf("hold: the seam of an ended request answered %v, want the request's own error", err)
		}
	},
	"DISPATCH_TEST_POOL_BUDGET": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.PoolBudget != 0 {
			t.Errorf("DISPATCH_TEST_POOL_BUDGET unset: PoolBudget = %d, want 0 (production's pool sizes)", boot.PoolBudget)
		}
		least := store.MinBudget()
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_POOL_BUDGET": " " + strconv.Itoa(least) + " "}); boot.PoolBudget != least {
			t.Errorf("DISPATCH_TEST_POOL_BUDGET=%d: PoolBudget = %d", least, boot.PoolBudget)
		}
		for _, invalid := range []string{"x", "-19", "19.5", "+19", strconv.Itoa(least - 1)} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_POOL_BUDGET": invalid},
				fmt.Sprintf("DISPATCH_TEST_POOL_BUDGET=%q (expected a whole number of connections, at least store.MinBudget's %d)", invalid, least))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_POOL_BUDGET": "19"}, "DISPATCH_TEST_HOOKS=1 required")
		database := storetest.Open(t)
		databaseURL := databaseURLOf(t, database) + "&pool_max_conn_idle_time=7m&pool_health_check_period=13s"
		scaled, err := store.ScaledPoolSizes(least)
		if err != nil {
			t.Fatal(err)
		}
		for value, want := range map[string]store.PoolSizes{strconv.Itoa(least): scaled, "": database.Pool.Sizes()} {
			opened, err := openServerStore(context.Background(), resolveWith(t, map[string]string{
				"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_POOL_BUDGET": value, "DATABASE_URL": databaseURL,
			}))
			if err != nil {
				t.Fatalf("DISPATCH_TEST_POOL_BUDGET=%q: open the database: %v", value, err)
			}
			rooms, err := opened.Pool.Rooms()
			if err != nil {
				opened.Pool.Close()
				t.Fatal(err)
			}
			opened.Pool.Close()
			if got := opened.Pool.Sizes(); got != want {
				t.Errorf("DISPATCH_TEST_POOL_BUDGET=%q: the server opened its pools at %+v, want %+v", value, got, want)
			}
			for name, cfg := range map[string]*pgxpool.Config{"shared": opened.Pool.Config(), "rooms": rooms.Config()} {
				if cfg.MaxConnIdleTime != 7*time.Minute || cfg.HealthCheckPeriod != 13*time.Second {
					t.Errorf("DISPATCH_TEST_POOL_BUDGET=%q with idle unset on %s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want the URL's 7m and 13s",
						value, name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod)
				}
			}
		}
	},
	"DISPATCH_TEST_POOL_IDLE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.PoolIdle != 0 {
			t.Errorf("DISPATCH_TEST_POOL_IDLE unset: PoolIdle = %v, want 0 (DATABASE_URL's idle settings, else pgxpool's)", boot.PoolIdle)
		}
		const idle15s = 15 * time.Second
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_POOL_IDLE": " 15s "}); boot.PoolIdle != idle15s {
			t.Errorf("DISPATCH_TEST_POOL_IDLE=15s: PoolIdle = %v, want %v", boot.PoolIdle, idle15s)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_POOL_IDLE": invalid},
				fmt.Sprintf("DISPATCH_TEST_POOL_IDLE=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_POOL_IDLE": "15s"}, "DISPATCH_TEST_HOOKS=1 required")

		database := storetest.Open(t)
		databaseURL := databaseURLOf(t, database) + "&pool_max_conn_idle_time=7m&pool_health_check_period=13s"
		ctx := testwait.Context(t)

		omitted, err := openServerStore(ctx, resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS": "1", "DATABASE_URL": databaseURL,
		}))
		if err != nil {
			t.Fatalf("openServerStore without DISPATCH_TEST_POOL_IDLE: %v", err)
		}
		t.Cleanup(omitted.Pool.Close)
		omittedRooms, err := omitted.Pool.Rooms()
		if err != nil {
			t.Fatal(err)
		}
		for name, cfg := range map[string]*pgxpool.Config{"shared": omitted.Pool.Config(), "rooms": omittedRooms.Config()} {
			if cfg.MaxConnIdleTime != 7*time.Minute || cfg.HealthCheckPeriod != 13*time.Second {
				t.Errorf("DISPATCH_TEST_POOL_IDLE unset on %s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want the URL's 7m and 13s",
					name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod)
			}
		}
		if got, want := omitted.Pool.Sizes(), database.Pool.Sizes(); got != want {
			t.Errorf("DISPATCH_TEST_POOL_IDLE unset: Sizes=%+v, want %+v", got, want)
		}

		idleOnly, err := openServerStore(ctx, resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_POOL_IDLE": "15s", "DATABASE_URL": databaseURL,
		}))
		if err != nil {
			t.Fatalf("openServerStore with DISPATCH_TEST_POOL_IDLE=15s: %v", err)
		}
		t.Cleanup(idleOnly.Pool.Close)
		if got, want := idleOnly.Pool.Sizes(), database.Pool.Sizes(); got != want {
			t.Errorf("DISPATCH_TEST_POOL_IDLE=15s alone: Sizes=%+v, want production %+v", got, want)
		}
		idleOnlyRooms, err := idleOnly.Pool.Rooms()
		if err != nil {
			t.Fatal(err)
		}
		for name, cfg := range map[string]*pgxpool.Config{"shared": idleOnly.Pool.Config(), "rooms": idleOnlyRooms.Config()} {
			if cfg.MaxConnIdleTime != idle15s || cfg.HealthCheckPeriod != 3*time.Second {
				t.Errorf("DISPATCH_TEST_POOL_IDLE=15s on %s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want 15s and 3s",
					name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod)
			}
		}

		least := store.MinBudget()
		scaled, err := store.ScaledPoolSizes(least)
		if err != nil {
			t.Fatal(err)
		}
		const shortIdle = 100 * time.Millisecond
		both, err := openServerStore(ctx, resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":       "1",
			"DISPATCH_TEST_POOL_BUDGET": strconv.Itoa(least),
			"DISPATCH_TEST_POOL_IDLE":   shortIdle.String(),
			"DATABASE_URL":              databaseURL,
		}))
		if err != nil {
			t.Fatalf("openServerStore with budget and idle: %v", err)
		}
		t.Cleanup(both.Pool.Close)
		if got := both.Pool.Sizes(); got != scaled {
			t.Fatalf("budget+idle Sizes=%+v, want %+v", got, scaled)
		}
		bothRooms, err := both.Pool.Rooms()
		if err != nil {
			t.Fatal(err)
		}
		for name, cfg := range map[string]*pgxpool.Config{"shared": both.Pool.Config(), "rooms": bothRooms.Config()} {
			if cfg.MaxConnIdleTime != shortIdle || cfg.HealthCheckPeriod != time.Second {
				t.Fatalf("budget+idle %s pool: MaxConnIdleTime=%v HealthCheckPeriod=%v, want %v and 1s",
					name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod, shortIdle)
			}
		}
	},
	"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": func(t *testing.T) {
		production := silenceBounds{clock: clock.Real(), probeTimeout: store.HealthProbeTimeout, pause: drainPollInterval}
		if boot := resolveWith(t, map[string]string{}); boot.ShutdownProbe != 0 || shutdownProbes(boot.ShutdownProbe) != production {
			t.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT unset: ShutdownProbe = %v and the shutdown's probes %+v, want 0 and production's %+v (store.HealthProbeTimeout and drainPollInterval between two, on the wall clock)",
				boot.ShutdownProbe, shutdownProbes(boot.ShutdownProbe), production)
		}
		const quick = 120 * time.Millisecond
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": quick.String()}); boot.ShutdownProbe != quick ||
			shutdownProbes(boot.ShutdownProbe) != (silenceBounds{clock: clock.Real(), probeTimeout: quick, pause: 15 * time.Millisecond}) {
			t.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=%s: ShutdownProbe = %v and the shutdown's probes %+v, want %v and a probe of %v with an eighth of it, 15ms, between two, on the wall clock",
				quick, boot.ShutdownProbe, shutdownProbes(boot.ShutdownProbe), quick, quick)
		}
		if got, want := shutdownProbes(4*time.Second), (silenceBounds{clock: clock.Real(), probeTimeout: 4 * time.Second, pause: drainPollInterval}); got != want {
			t.Errorf("a 4s shutdown probe gives the shutdown's probes %+v, want %+v: the pause is never longer than drainPollInterval", got, want)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": "2s"}); boot.ShutdownProbe != 2*time.Second {
			t.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=2s: ShutdownProbe = %v, want 2s", boot.ShutdownProbe)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": "2.001s"},
			`DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT="2.001s" (expected at most 2s`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": "120ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.SearchFillReleaseTimeout != 0 {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT unset: SearchFillReleaseTimeout = %v, want 0 (the fill's hold renewal interval, five seconds)", boot.SearchFillReleaseTimeout)
		}
		const quick = 90 * time.Millisecond
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": quick.String()}); boot.SearchFillReleaseTimeout != quick {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT: SearchFillReleaseTimeout = %v, want %v", boot.SearchFillReleaseTimeout, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": "5s"}); boot.SearchFillReleaseTimeout != 5*time.Second {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=5s: SearchFillReleaseTimeout = %v, want 5s", boot.SearchFillReleaseTimeout)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": "5.001s"},
			`DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT="5.001s" (expected at most 5s`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": "90ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_RATE_READING_BEFORE_RESET": func(t *testing.T) {
		const name = "DISPATCH_TEST_RATE_READING_BEFORE_RESET"
		if boot := resolveWith(t, nil); boot.RateReadingBeforeReset != 0 {
			t.Errorf("%s unset: RateReadingBeforeReset = %v, want 0 (the default lead)", name, boot.RateReadingBeforeReset)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "60s"}); boot.RateReadingBeforeReset != time.Minute {
			t.Errorf("%s=60s: RateReadingBeforeReset = %v, want 60s", name, boot.RateReadingBeforeReset)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "61s"},
			name+`="61s" (expected at most 1m0s`)
		refusedWith(t, map[string]string{name: "60s"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD": func(t *testing.T) {
		const name = "DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD"
		if boot := resolveWith(t, nil); boot.GitHubRatePublishPeriod != 0 {
			t.Fatalf("without %s: period = %s, want the production default", name, boot.GitHubRatePublishPeriod)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1s"}); boot.GitHubRatePublishPeriod != time.Second {
			t.Errorf("%s=1s: period = %s, want 1s", name, boot.GitHubRatePublishPeriod)
		}
		refusedWith(t, map[string]string{name: "1s"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "0s"}, "expected a positive Go duration")
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "61s"}, "expected at most 1m0s")
	},
	"DISPATCH_TEST_OIDC_DISCOVERY_RETRY": func(t *testing.T) {
		const name = "DISPATCH_TEST_OIDC_DISCOVERY_RETRY"
		t.Run("unset", func(t *testing.T) {
			if boot := resolveWith(t, nil); boot.OIDCDiscoveryRetry != 0 {
				t.Errorf("%s unset: OIDCDiscoveryRetry = %v, want 0 (the default waits)", name, boot.OIDCDiscoveryRetry)
			}
		})
		t.Run("accepted", func(t *testing.T) {
			for _, want := range []time.Duration{100 * time.Millisecond, time.Second} {
				if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()}); boot.OIDCDiscoveryRetry != want {
					t.Errorf("%s=%s: OIDCDiscoveryRetry = %v, want %v", name, want, boot.OIDCDiscoveryRetry, want)
				}
			}
		})
		t.Run("requires hooks", func(t *testing.T) {
			refusedWith(t, map[string]string{name: "100ms"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		})
		t.Run("rejects above bound", func(t *testing.T) {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "2s"},
				name+`="2s" (expected at most 1s,`)
		})
		t.Run("rejects invalid", func(t *testing.T) {
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
					fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
			}
		})
	},
	"DISPATCH_TEST_ROSTER_UNCACHED": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROSTER_UNCACHED": "1"}); !boot.ListenerRosterUncached {
			t.Error("DISPATCH_TEST_ROSTER_UNCACHED=1: ListenerRosterUncached false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROSTER_UNCACHED": "true"}); boot.ListenerRosterUncached {
			t.Error("DISPATCH_TEST_ROSTER_UNCACHED=true: ListenerRosterUncached true, want only 1 to set it")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_ROSTER_UNCACHED": "1"}, "DISPATCH_TEST_HOOKS=1 required")
		t.Run("router", func(t *testing.T) {
			for value, want := range map[string]int32{"1": 2, "": 1} {
				var calls atomic.Int32
				listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					_, _ = w.Write([]byte("[]"))
				}))
				t.Cleanup(listener.Close)
				router := routerFor(t, resolveWith(t, map[string]string{
					"DISPATCH_TEST_HOOKS":           "1",
					"DISPATCH_TEST_ROSTER_UNCACHED": value,
					"ENVOY_URL":                     listener.URL,
				}), routes.AppContextOptions{Store: storetest.Open(t), Lifetime: t.Context()})
				for range 2 {
					response := httptest.NewRecorder()
					router.ServeHTTP(response, signedIn(t, httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil), "alice"))
					if response.Code != http.StatusOK {
						t.Fatalf("DISPATCH_TEST_ROSTER_UNCACHED=%q: GET /api/v1/agents: %d %s", value, response.Code, response.Body.String())
					}
				}
				if got := calls.Load(); got != want {
					t.Errorf("DISPATCH_TEST_ROSTER_UNCACHED=%q: two GET /api/v1/agents called the listener %d times, want %d", value, got, want)
				}
			}
		})
	},
	"DISPATCH_TEST_EMBEDDER_OFF": func(t *testing.T) {
		if boot := resolveWith(t, azureEmbedEnvironment(map[string]string{
			"DISPATCH_TEST_HOOKS":        "1",
			"DISPATCH_TEST_EMBEDDER_OFF": "1",
		})); !boot.EmbedderOff {
			t.Error("DISPATCH_TEST_EMBEDDER_OFF=1: EmbedderOff false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_EMBEDDER_OFF": "true"}); boot.EmbedderOff {
			t.Error("DISPATCH_TEST_EMBEDDER_OFF=true: EmbedderOff true, want only 1 to set it")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.EmbedderOff {
			t.Error("unset: EmbedderOff true")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_EMBEDDER_OFF": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_CREATE_STAGED": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CREATE_STAGED": "1"}); !boot.CreateStaged {
			t.Error("DISPATCH_TEST_CREATE_STAGED=1: CreateStaged false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CREATE_STAGED": "true"}); boot.CreateStaged {
			t.Error("DISPATCH_TEST_CREATE_STAGED=true: CreateStaged true, want only 1 to set it")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.CreateStaged {
			t.Error("unset: CreateStaged true")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_CREATE_STAGED": "1"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_CREATE_STAGED")
	},
>>>>>>> theirs
})
