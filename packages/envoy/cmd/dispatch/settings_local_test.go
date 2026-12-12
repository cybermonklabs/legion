package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_WEB_DIST": func(t *testing.T) {
		if dir, err := defaultWebDistDir(resolveWith(t, map[string]string{"DISPATCH_WEB_DIST": "/srv/dispatch/dist"}).WebDist); err != nil || dir != "/srv/dispatch/dist" {
			t.Errorf("web dist = %q, %v", dir, err)
		}
	},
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
	"DISPATCH_DEV_EMBEDDER": func(t *testing.T) {
		// Its reader: the embedder newEmbedder builds, which calls nothing and names itself.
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
	"DISPATCH_TEST_HOOKS": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.TestHooksEnabled {
			t.Error("DISPATCH_TEST_HOOKS=1: hooks off")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "true"}); boot.TestHooksEnabled {
			t.Error("DISPATCH_TEST_HOOKS=true: hooks on, want only 1 to mount them")
		}
		// The routes the flag mounts: the e2e harness's hooks that close every open live socket, as
		// a restart (1012) or the socket's age (4001) does.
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
	"DISPATCH_TEST_AGENT_CEILING": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.AgentCeiling != 0 {
			t.Errorf("unset: AgentCeiling = %d, want 0 (the ceiling the container gives)", boot.AgentCeiling)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_CEILING": " 1048576 "}); boot.AgentCeiling != 1<<20 {
			t.Errorf("DISPATCH_TEST_AGENT_CEILING=1048576: AgentCeiling = %d", boot.AgentCeiling)
		}
		for _, invalid := range []string{"1MiB", "-1", "0"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_CEILING": invalid},
				fmt.Sprintf("DISPATCH_TEST_AGENT_CEILING=%q (expected a positive whole number of bytes)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_CEILING": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_AGENT_GOMEMLIMIT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.AgentLimit != 0 {
			t.Errorf("unset: AgentLimit = %d, want 0 (the GOMEMLIMIT the ceiling gives)", boot.AgentLimit)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_GOMEMLIMIT": " 2097152 "}); boot.AgentLimit != 2<<20 {
			t.Errorf("DISPATCH_TEST_AGENT_GOMEMLIMIT=2097152: AgentLimit = %d", boot.AgentLimit)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_GOMEMLIMIT": "0"},
			`DISPATCH_TEST_AGENT_GOMEMLIMIT="0" (expected a positive whole number of bytes)`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_GOMEMLIMIT": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_AGENT_HOOKS": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_HOOKS": "1"}); !boot.AgentHooks {
			t.Error("DISPATCH_TEST_AGENT_HOOKS=1: the agent's hooks are off")
		}
		if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{Loop: true}); !slices.Contains(env, "DISPATCH_TEST_AGENT_HOOKS=1") {
			t.Errorf("the agent's environment with its hooks on is %v, want DISPATCH_TEST_AGENT_HOOKS=1", env)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_HOOKS": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_AGENT_CALL_HOOK": func(t *testing.T) {
		for raw, want := range map[string][]api.AgentCallRule{
			" panic GET /api/v1/search ":   {{Route: "GET /api/v1/search", Panic: true}},
			"hold 20s POST /api/v1/issues": {{Route: "POST /api/v1/issues", Hold: 20 * time.Second}},
			"hold 20s PATCH /api/v1/issues/A-3; after 1m PATCH /api/v1/issues/A-5": {
				{Route: "PATCH /api/v1/issues/A-3", Hold: 20 * time.Second},
				{Route: "PATCH /api/v1/issues/A-5", Hold: time.Minute, After: true},
			},
		} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_CALL_HOOK": raw}); !slices.Equal(boot.AgentCallHook.Rules, want) {
				t.Errorf("DISPATCH_TEST_AGENT_CALL_HOOK=%q: AgentCallHook = %+v, want %+v", raw, boot.AgentCallHook.Rules, want)
			}
		}
		for _, invalid := range []string{"panic /api/v1/search", "hold soon GET /api/v1/search", "hold 1s get /api/v1/search", "sleep GET /x",
			"hold 1s GET /x;", "after GET /x"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_CALL_HOOK": invalid},
				fmt.Sprintf("DISPATCH_TEST_AGENT_CALL_HOOK=%q", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_CALL_HOOK": "panic GET /x"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_AGENT_SLOTS": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_SLOTS": " 17 "}); boot.AgentSlots != 17 {
			t.Errorf("DISPATCH_TEST_AGENT_SLOTS=17: AgentSlots = %d", boot.AgentSlots)
		}
		for _, invalid := range []string{"0", "65", "many"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_SLOTS": invalid},
				fmt.Sprintf("DISPATCH_TEST_AGENT_SLOTS=%q (expected a whole number of runs from 1 to 64)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_SLOTS": "2"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_AGENT_PROCS": func(t *testing.T) {
		// The server reads the agent's CPUs under its test hooks and starts the agent with them
		// as its GOMAXPROCS; unset, the agent gets as many as the server schedules on, 4 at most.
		if boot := resolveWith(t, map[string]string{}); boot.AgentProcs != 0 {
			t.Errorf("unset: AgentProcs = %d, want 0 (the CPUs the server gives its agent)", boot.AgentProcs)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_PROCS": " 1 "})
		if boot.AgentProcs != 1 {
			t.Errorf("DISPATCH_TEST_AGENT_PROCS=1: AgentProcs = %d", boot.AgentProcs)
		}
		if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{Procs: boot.AgentProcs}); !slices.Contains(env, "GOMAXPROCS=1") {
			t.Errorf("the agent's environment with DISPATCH_TEST_AGENT_PROCS=1 is %v, want GOMAXPROCS=1", env)
		}
		unset := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{})
		if at := slices.IndexFunc(unset, func(entry string) bool { return strings.HasPrefix(entry, "GOMAXPROCS=") }); at < 0 {
			t.Errorf("unset: the agent's environment is %v, want a GOMAXPROCS", unset)
		} else if procs, err := strconv.Atoi(strings.TrimPrefix(unset[at], "GOMAXPROCS=")); err != nil || procs < 1 || procs > agentMaxProcs {
			t.Errorf("unset: the agent's environment holds %s, want 1 to %d", unset[at], agentMaxProcs)
		}
		for _, invalid := range []string{"0", "5", "a quarter"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_PROCS": invalid},
				fmt.Sprintf("DISPATCH_TEST_AGENT_PROCS=%q (expected a whole number of CPUs from 1 to %d)", invalid, agentMaxProcs))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_PROCS": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_AGENT_GROW_AFTER": func(t *testing.T) {
		// The server hands the wait on to its agent, and the agent refuses a value that is no
		// positive Go duration before it calls anything.
		if boot := resolveWith(t, map[string]string{}); boot.AgentGrowAfter != 0 {
			t.Errorf("unset: AgentGrowAfter = %v, want 0 (the agent allocates for its runs alone)", boot.AgentGrowAfter)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_GROW_AFTER": " 5s "})
		if boot.AgentGrowAfter != 5*time.Second {
			t.Errorf("DISPATCH_TEST_AGENT_GROW_AFTER=5s: AgentGrowAfter = %v", boot.AgentGrowAfter)
		}
		if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{GrowAfter: boot.AgentGrowAfter}); !slices.Contains(env, "DISPATCH_TEST_AGENT_GROW_AFTER=5s") {
			t.Errorf("the agent's environment is %v, want DISPATCH_TEST_AGENT_GROW_AFTER=5s", env)
		}
		if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{}); slices.ContainsFunc(env, func(entry string) bool { return strings.HasPrefix(entry, "DISPATCH_TEST_AGENT_GROW_AFTER=") }) {
			t.Errorf("unset: the agent's environment is %v, want no DISPATCH_TEST_AGENT_GROW_AFTER", env)
		}
		for _, invalid := range []string{"soon", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_GROW_AFTER": invalid},
				fmt.Sprintf("DISPATCH_TEST_AGENT_GROW_AFTER=%q (expected a positive Go duration)", invalid))
			var stderr bytes.Buffer
			values := envGetter(map[string]string{"DISPATCH_AGENT_SOCKET": "agent.sock", "DISPATCH_TEST_AGENT_GROW_AFTER": invalid})
			if code := runAgent(context.Background(), values, bytes.NewReader(make([]byte, agentwire.SecretSize)), &stderr); code != 1 ||
				!strings.Contains(stderr.String(), fmt.Sprintf("DISPATCH_TEST_AGENT_GROW_AFTER=%q", invalid)) {
				t.Errorf("the agent with DISPATCH_TEST_AGENT_GROW_AFTER=%s: exit %d, stderr %q; want 1, naming it", invalid, code, stderr.String())
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_GROW_AFTER": "5s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_AGENT_NOW": func(t *testing.T) {
		// The server hands the time on to its agent, whose runs tell their model it as the time
		// now (going/agent's tests hold that), and the agent refuses a value that is no RFC 3339
		// time before it calls anything. Without the test hooks the server refuses to start.
		if boot := resolveWith(t, map[string]string{}); !boot.AgentNow.IsZero() {
			t.Errorf("unset: AgentNow = %v, want zero (the agent's runs read the clock)", boot.AgentNow)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_NOW": " 2026-11-18T12:00:00Z "})
		if want := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC); !boot.AgentNow.Equal(want) {
			t.Errorf("DISPATCH_TEST_AGENT_NOW=2026-11-18T12:00:00Z: AgentNow = %v, want %v", boot.AgentNow, want)
		}
		if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{Now: boot.AgentNow}); !slices.Contains(env, "DISPATCH_TEST_AGENT_NOW=2026-11-18T12:00:00Z") {
			t.Errorf("the agent's environment is %v, want DISPATCH_TEST_AGENT_NOW=2026-11-18T12:00:00Z", env)
		}
		if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{}); slices.ContainsFunc(env, func(entry string) bool { return strings.HasPrefix(entry, "DISPATCH_TEST_AGENT_NOW=") }) {
			t.Errorf("unset: the agent's environment is %v, want no DISPATCH_TEST_AGENT_NOW", env)
		}
		for _, invalid := range []string{"2026-11-18", "noon", "2026-11-18 12:00:00Z", "2026-11-18T12:00:00"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_NOW": invalid},
				fmt.Sprintf("DISPATCH_TEST_AGENT_NOW=%q (expected an RFC 3339 time", invalid))
			var stderr bytes.Buffer
			values := envGetter(map[string]string{"DISPATCH_AGENT_SOCKET": "agent.sock", "DISPATCH_TEST_AGENT_NOW": invalid})
			if code := runAgent(context.Background(), values, bytes.NewReader(make([]byte, agentwire.SecretSize)), &stderr); code != 1 ||
				!strings.Contains(stderr.String(), fmt.Sprintf("DISPATCH_TEST_AGENT_NOW=%q", invalid)) {
				t.Errorf("the agent with DISPATCH_TEST_AGENT_NOW=%s: exit %d, stderr %q; want 1, naming it", invalid, code, stderr.String())
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_NOW": "2026-11-18T12:00:00Z"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_SERVER_HEAP": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.ServerHeap != 0 {
			t.Errorf("unset: ServerHeap = %d, want 0 (the server holds no heap for a test)", boot.ServerHeap)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SERVER_HEAP": " 1048576 "}); boot.ServerHeap != 1<<20 {
			t.Errorf("DISPATCH_TEST_SERVER_HEAP=1048576: ServerHeap = %d", boot.ServerHeap)
		}
		for _, invalid := range []string{"1MiB", "-1", "0"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SERVER_HEAP": invalid},
				fmt.Sprintf("DISPATCH_TEST_SERVER_HEAP=%q (expected a positive whole number of bytes)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_SERVER_HEAP": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_KEEP_CLOSED_ROOMS": func(t *testing.T) {
		// The reader is the server's handler (plantLeaks): with the hook on, a document socket
		// that has closed leaves its room's document kept, and no other request keeps one.
		database := storetest.Open(t)
		kept := func() int {
			closedRoomDocuments.Lock()
			defer closedRoomDocuments.Unlock()
			return len(closedRoomDocuments.documents)
		}
		served := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		const socket = "/ws/doc/0199e2a0-3333-7000-8000-000000000001"
		for _, row := range []struct {
			value, path string
			want        int
		}{{"", socket, 0}, {"true", socket, 0}, {"1", "/api/v1/issues", 0}, {"1", socket, 1}} {
			before := kept()
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_KEEP_CLOSED_ROOMS": row.value})
			if boot.KeepClosedRooms != (row.value == "1") {
				t.Errorf("DISPATCH_TEST_KEEP_CLOSED_ROOMS=%q: KeepClosedRooms = %v, want only 1 to set it", row.value, boot.KeepClosedRooms)
			}
			plantLeaks(served, boot, database).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, row.path, nil))
			if got := kept() - before; got != row.want {
				t.Errorf("DISPATCH_TEST_KEEP_CLOSED_ROOMS=%q: GET %s kept %d documents, want %d", row.value, row.path, got, row.want)
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_KEEP_CLOSED_ROOMS": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_KEEP_REQUEST_MEGABYTES": func(t *testing.T) {
		// The reader is the server's handler (plantLeaks): with the hook on, every request stores
		// one more megabyte.
		stored := func() int {
			requestMegabytes.Lock()
			defer requestMegabytes.Unlock()
			return len(requestMegabytes.stored)
		}
		served := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		for _, row := range []struct {
			value string
			want  int
		}{{"", 0}, {"true", 0}, {"1", 2}} {
			before := stored()
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_KEEP_REQUEST_MEGABYTES": row.value})
			if boot.KeepRequestMegabytes != (row.value == "1") {
				t.Errorf("DISPATCH_TEST_KEEP_REQUEST_MEGABYTES=%q: KeepRequestMegabytes = %v, want only 1 to set it", row.value, boot.KeepRequestMegabytes)
			}
			handler := plantLeaks(served, boot, nil)
			for _, path := range []string{"/healthz", "/api/v1/issues"} {
				handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
			}
			if got := stored() - before; got != row.want {
				t.Errorf("DISPATCH_TEST_KEEP_REQUEST_MEGABYTES=%q: two requests stored %d megabytes, want %d", row.value, got, row.want)
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_KEEP_REQUEST_MEGABYTES": "1"}, "DISPATCH_TEST_HOOKS=1 required")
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
		// The floor: a deadline that is not past the statement timeout the lock timeout gives
		// (searchFillBounds) would end a read before Postgres's own timeouts could.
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
		// The floor: a millisecond is taken, and anything shorter would reach Postgres as 0ms,
		// no lock timeout at all.
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "1ms"}); boot.SearchFillLockTimeout != time.Millisecond {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=1ms: SearchFillLockTimeout = %v, want 1ms", boot.SearchFillLockTimeout)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "999us"},
			`DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT="999us" (expected at least 1ms`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms"}, "DISPATCH_TEST_HOOKS=1 required")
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
		// The ceiling: a deployment's drain is allowed, but a longer drain would let the
		// document service's budget run past the serving exit deadline.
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
		// Its reader: the server opens its database with every pool scaled to the budget, and,
		// without one, at the sizes store.Open gives, which storetest opened this database at.
		// Either way, an omitted idle option preserves the URL's nondefault idle settings.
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

		// Its reader: omitted preserves the URL's nondefault idle settings; set alone keeps
		// production's pool sizes and sets MaxConnIdleTime and HealthCheckPeriod=max(idle/5,1s)
		// on the shared pool and copied separate pools; set alongside DISPATCH_TEST_POOL_BUDGET
		// applies both independently.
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
		// shutdownProbes never lengthens the pause past drainPollInterval, even for a probe the
		// boot refuses.
		if got, want := shutdownProbes(4*time.Second), (silenceBounds{clock: clock.Real(), probeTimeout: 4 * time.Second, pause: drainPollInterval}); got != want {
			t.Errorf("a 4s shutdown probe gives the shutdown's probes %+v, want %+v: the pause is never longer than drainPollInterval", got, want)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		// The ceiling: the store's own bound is taken, and anything longer would name a probe
		// the store cuts to its two seconds (store.HealthProbeTimeout).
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
		// The ceiling: the hold's renewal interval is taken, and anything longer would name a
		// release the fill cuts to that interval (textversions.MaxReleaseTimeout).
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
		// Its reader: two agents lists within the copy's five seconds ask the listener twice
		// with the copy off, once with it on.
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
		// Azure's own environment, the one shape that builds an embedder with no AWS SDK and
		// no model service reachable, so the switch is what decides and not the credentials.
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
		// Its reader, a process that takes the documents putting the elements its manifest stages
		// into a document that holds none, is TestAProcessCreatesAStagedElementOnlyWhenTold,
		// whose two process boots run beside the package's other tests.
	},
})
