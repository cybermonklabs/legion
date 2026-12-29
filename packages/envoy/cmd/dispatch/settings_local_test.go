package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_RUM_APPLICATION_ID":     rumSettingReachesShell("DISPATCH_RUM_APPLICATION_ID", "applicationId"),
	"DISPATCH_RUM_CLIENT_TOKEN":       rumSettingReachesShell("DISPATCH_RUM_CLIENT_TOKEN", "clientToken"),
	"DISPATCH_RUM_SITE":               rumSiteReachesIntake,
	"DISPATCH_RUM_ENV":                rumSettingReachesShell("DISPATCH_RUM_ENV", "env"),
	"DISPATCH_TEST_RUM_INTAKE_ORIGIN": rumTestOriginReachesOnlyTheForward,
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
		t.Run("safe delete switches", func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.SafeDeleteHooks != nil {
				t.Error("without DISPATCH_TEST_HOOKS the boot holds switches of the safe delete, want production's nil")
			}
			for value, want := range map[string]int{"1": http.StatusNoContent, "": http.StatusNotFound} {
				boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": value})
				request := signedIn(t, httptest.NewRequest(http.MethodPut, "/api/v1/artifacts/_test/safe-delete",
					strings.NewReader(`{"capability_check_off": true}`)), "alice")
				request.Header.Set("Sec-Fetch-Site", "same-origin")
				request.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				routerFor(t, boot, routes.AppContextOptions{}).ServeHTTP(response, request)
				if response.Code != want {
					t.Errorf("DISPATCH_TEST_HOOKS=%q: PUT /api/v1/artifacts/_test/safe-delete answered %d %s, want %d", value, response.Code, response.Body.String(), want)
				}
				if value == "" {
					continue
				}
				if service := documentDeps(boot, "", docs.Deps{}).SafeDeleteHooks; service == nil || service != boot.SafeDeleteHooks || service.CapabilityCheckOn() {
					t.Errorf("DISPATCH_TEST_HOOKS=1: the document service holds switches %p reading the capability check on %t, want the boot's %p, which the API's PUT turned off",
						service, service.CapabilityCheckOn(), boot.SafeDeleteHooks)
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
	"DISPATCH_TEST_EXTRA_LEASE_CALLER": func(t *testing.T) {
		const name = "DISPATCH_TEST_EXTRA_LEASE_CALLER"
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "extra test caller"})
		if boot.ExtraLeaseCaller != "extra test caller" {
			t.Errorf("%s did not reach the lease setup: got %q", name, boot.ExtraLeaseCaller)
		}
		refusedWith(t, map[string]string{name: "extra test caller"}, name+" requires DISPATCH_TEST_HOOKS=1")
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
		refusedWith(t, map[string]string{name: "2s"}, "DISPATCH_TEST_HOOKS=1 required")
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
	"DISPATCH_TEST_MIGRATE_WAIT_ONCE": func(t *testing.T) {
		const name = "DISPATCH_TEST_MIGRATE_WAIT_ONCE"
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
	"DISPATCH_TEST_DB_SAMPLE_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.DBSampleInterval != 0 {
			t.Errorf("DISPATCH_TEST_DB_SAMPLE_INTERVAL unset: DBSampleInterval = %v, want zero", boot.DBSampleInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":              "1",
			"DISPATCH_TEST_DB_SAMPLE_INTERVAL": quick.String(),
		})
		if boot.DBSampleInterval != quick {
			t.Errorf("DISPATCH_TEST_DB_SAMPLE_INTERVAL: DBSampleInterval = %v, want %v", boot.DBSampleInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DB_SAMPLE_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_DB_SAMPLE_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_DB_SAMPLE_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_DB_SIZE_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.DBSizeInterval != 0 {
			t.Errorf("DISPATCH_TEST_DB_SIZE_INTERVAL unset: DBSizeInterval = %v, want zero", boot.DBSizeInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":            "1",
			"DISPATCH_TEST_DB_SIZE_INTERVAL": quick.String(),
		})
		if boot.DBSizeInterval != quick {
			t.Errorf("DISPATCH_TEST_DB_SIZE_INTERVAL: DBSizeInterval = %v, want %v", boot.DBSizeInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DB_SIZE_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_DB_SIZE_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_DB_SIZE_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_DB_SIZE_RETRY": func(t *testing.T) {
		const name = "DISPATCH_TEST_DB_SIZE_RETRY"
		if boot := resolveWith(t, nil); boot.DBSizeRetry != 0 {
			t.Errorf("%s unset: DBSizeRetry = %v, want zero for the production default", name, boot.DBSizeRetry)
		}
		for _, valid := range []time.Duration{time.Second, time.Minute} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: valid.String()})
			if boot.DBSizeRetry != valid {
				t.Errorf("%s=%s: DBSizeRetry = %v", name, valid, boot.DBSizeRetry)
			}
			if boot.DBSizeInterval != 0 {
				t.Errorf("%s changed the ordinary size interval to %s", name, boot.DBSizeInterval)
			}
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "61s"}, "expected at most 1m0s")
		refusedWith(t, map[string]string{name: "1s"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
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
		refusedWith(t, map[string]string{"DISPATCH_TEST_INTAKE_TAKE_DEADLINE": "none"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_INTAKE_TAKE_DEADLINE")
	},
	"DISPATCH_TEST_ROOM_QUERY_DEADLINE": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_TEST_ROOM_QUERY_DEADLINE": "none"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_ROOM_QUERY_DEADLINE")
	},
	"DISPATCH_TEST_STORE_DELIVERY_LIMIT": func(t *testing.T) {
		const name = "DISPATCH_TEST_STORE_DELIVERY_LIMIT"
		for raw, want := range map[string]time.Duration{"": 0, "90s": 90 * time.Second} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: raw})
			if got := documentDeps(boot, "https://dispatch.example", docs.Deps{}).StoreDeliveryLimit; got != want {
				t.Errorf("%s=%q: the document service's StoreDeliveryLimit = %s, want %s", name, raw, got, want)
			}
		}
		for _, invalid := range []string{"0", "-1s", "soon"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "90s"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_ENVOY_CALL_DEADLINE": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_TEST_ENVOY_CALL_DEADLINE": "none"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_ENVOY_CALL_DEADLINE")
	},
	"DISPATCH_TEST_LEASE_INTERVAL": func(t *testing.T) {
		const name = "DISPATCH_TEST_LEASE_INTERVAL"
		if boot := resolveWith(t, nil); boot.LeaseInterval != 0 {
			t.Errorf("%s unset: LeaseInterval = %v, want 0", name, boot.LeaseInterval)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "2s"})
		if boot.LeaseInterval != 2*time.Second {
			t.Errorf("%s: LeaseInterval = %v, want 2s", name, boot.LeaseInterval)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD": func(t *testing.T) {
		const name = "DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD"
		if boot := resolveWith(t, nil); boot.SuggestionOutcomePeriod != 0 {
			t.Errorf("%s unset: SuggestionOutcomePeriod = %v, want 0, the sweep's minute", name, boot.SuggestionOutcomePeriod)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "2s"}); boot.SuggestionOutcomePeriod != 2*time.Second {
			t.Errorf("%s=2s: SuggestionOutcomePeriod = %v, want 2s", name, boot.SuggestionOutcomePeriod)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_OIDC_GIVE_UP": func(t *testing.T) {
		const name = "DISPATCH_TEST_OIDC_GIVE_UP"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.OIDCGiveUp.IsZero() {
			t.Errorf("%s unset: OIDCGiveUp = %q, want the zero value (each read's own bound)", name, boot.OIDCGiveUp)
		}
		signedIn := requestIdentityFor(bootConfig{SignInIssuer: "https://id.example"}, testSigningKey, nil, nil, &oidc.CodeFlow{}, nil)
		cookie, ok := signedIn.(identity.CookieIdentity)
		if !ok || cookie.Membership == nil {
			t.Fatalf("%s unset: the identity of a sign-in issuer is %T, want a CookieIdentity with a membership", name, signedIn)
		}
		if chosen := cookie.Membership.Clock; chosen != nil {
			t.Errorf("%s unset: the membership refresh has the clock %T, want none (its own bound)", name, chosen)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 7, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()})
			if got := boot.OIDCGiveUp; got.String() != want.String() {
				t.Errorf("%s=%q: OIDCGiveUp = %q, want %q", name, want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "10s", "0", "2026-12-07"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected an RFC 3339 moment, or none for no end)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "none"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		t.Run("readers", oidcGiveUpEndsEachIssuerRead)
	},
	"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_BOOT_REPAIR_RETRY": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_TEST_BOOT_REPAIR_RETRY": "100ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD": func(t *testing.T) {
		const name = "DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD"
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_DELIVERY_COMMIT": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_TEST_DELIVERY_COMMIT": "hold"},
			"DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_DELIVERY_COMMIT")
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
	"DISPATCH_TEST_CREDENTIAL_CHECK": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_TEST_CREDENTIAL_CHECK": "15s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_LARGE_TABLE_BYTES": func(t *testing.T) {
		const name = "DISPATCH_TEST_LARGE_TABLE_BYTES"
		if boot := resolveWith(t, nil); boot.LargeTableBytes != 0 {
			t.Errorf("%s unset: LargeTableBytes = %d, want 0 (store.LargeTableBytes)", name, boot.LargeTableBytes)
		}
		for raw, want := range map[string]int64{"1": 1, " 4096 ": 4096} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: raw}); boot.LargeTableBytes != want {
				t.Errorf("%s=%q: LargeTableBytes = %d, want %d", name, raw, boot.LargeTableBytes, want)
			}
		}
		for _, invalid := range []string{"x", "0", "-1", "1.5", "+1"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive integer)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		databaseURL := databaseURLOf(t, storetest.Open(t))
		for raw, want := range map[string]int64{"1": 1, "": store.LargeTableBytes} {
			if got := openedServerStore(t, databaseURL, map[string]string{name: raw}).LargeTableBytes(); got != want {
				t.Errorf("%s=%q: the server's store reads the bound %d, want %d", name, raw, got, want)
			}
		}
	},
	"DISPATCH_TEST_MIGRATIONS": func(t *testing.T) {
		const name = "DISPATCH_TEST_MIGRATIONS"
		migration := writeFile(t, "migrations/29991231000000_reader_case_build.up.sql",
			"-- pgmigrate:non-transactional\ncreate index concurrently if not exists reader_case_build on issues (id);\n")
		dir := filepath.Dir(migration)
		if boot := resolveWith(t, nil); boot.ExtraMigrations != "" {
			t.Errorf("%s unset: ExtraMigrations = %q, want none", name, boot.ExtraMigrations)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: " " + dir + " "}); boot.ExtraMigrations != dir {
			t.Errorf("%s=%q: ExtraMigrations = %q, want %q", name, dir, boot.ExtraMigrations, dir)
		}
		for _, invalid := range []string{filepath.Join(dir, "absent"), migration} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a directory of migrations)", name, invalid))
		}
		refusedWith(t, map[string]string{name: dir}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		databaseURL := databaseURLOf(t, storetest.Open(t))
		for value, want := range map[string]bool{dir: true, "": false} {
			if got := owes(t, openedServerStore(t, databaseURL, map[string]string{name: value}), "public.reader_case_build"); got != want {
				t.Errorf("%s=%q: the server's store owes public.reader_case_build %t, want %t", name, value, got, want)
			}
		}
	},
	"DISPATCH_TEST_INDEX_BUILD_JOB_OFF": func(t *testing.T) {
		const name = "DISPATCH_TEST_INDEX_BUILD_JOB_OFF"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1"}); !boot.IndexBuildJobOff {
			t.Errorf("%s=1: IndexBuildJobOff false", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "true"}); boot.IndexBuildJobOff {
			t.Errorf("%s=true: IndexBuildJobOff true, want only 1 to set it", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.IndexBuildJobOff {
			t.Errorf("%s unset: IndexBuildJobOff true", name)
		}
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_RETIRED_INDEXES": func(t *testing.T) {
		const name = "DISPATCH_TEST_RETIRED_INDEXES"
		if boot := resolveWith(t, nil); boot.RetiredIndexes != nil {
			t.Errorf("%s unset: RetiredIndexes = %q, want none", name, boot.RetiredIndexes)
		}
		want := []string{"public.ib_gone_t.ib_gone_x", "public.graph_tuples.graph_tuples_current_in"}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: " public.ib_gone_t.ib_gone_x , public.graph_tuples.graph_tuples_current_in "}); !slices.Equal(boot.RetiredIndexes, want) {
			t.Errorf("%s: RetiredIndexes = %q, want %q", name, boot.RetiredIndexes, want)
		}
		for _, invalid := range []string{"public.ib_gone_x", "ib_gone_x", "public..ib_gone_x", "public.t.x.y", "public.t.x,,public.t.y"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid}, "(expected schema.table.index)")
		}
		refusedWith(t, map[string]string{name: want[0]}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_INDEX_BUILD_RETRY": func(t *testing.T) {
		requireBoundedTestDuration(t, "DISPATCH_TEST_INDEX_BUILD_RETRY", api.OwedIndexBuildRetry, func(boot bootConfig) time.Duration { return boot.IndexBuildRetry })
	},
	"DISPATCH_TEST_INDEX_BUILD_OVERDUE": func(t *testing.T) {
		requireBoundedTestDuration(t, "DISPATCH_TEST_INDEX_BUILD_OVERDUE", api.IndexBuildOverdueAfter, func(boot bootConfig) time.Duration { return boot.IndexBuildOverdue })
	},
	"DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY": func(t *testing.T) {
		requireBoundedTestDuration(t, "DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY", api.IndexBuildOverdueEvery, func(boot bootConfig) time.Duration { return boot.IndexBuildOverdueEvery })
	},
	"DISPATCH_TEST_SMALL_INDEX_BUILD_BUDGET": func(t *testing.T) {
		const name = "DISPATCH_TEST_SMALL_INDEX_BUILD_BUDGET"
		requireBoundedTestDuration(t, name, store.SmallIndexBuildBudget, func(boot bootConfig) time.Duration { return boot.SmallIndexBuildBudget })
		databaseURL := databaseURLOf(t, storetest.Open(t))
		for raw, want := range map[string]time.Duration{"6s": 6 * time.Second, "": store.SmallIndexBuildBudget} {
			if got := openedServerStore(t, databaseURL, map[string]string{name: raw}).IndexBuildBudget(); got != want {
				t.Errorf("%s=%q: the server's store gives each migration run the budget %v, want %v", name, raw, got, want)
			}
		}
	},
})

func openedServerStore(t *testing.T, databaseURL string, values map[string]string) *store.Store {
	t.Helper()
	env := map[string]string{"DISPATCH_TEST_HOOKS": "1", "DATABASE_URL": databaseURL}
	for name, value := range values {
		env[name] = value
	}
	boot := resolveWith(t, env)
	opened, err := openServerStore(testwait.Context(t), boot, store.NewLeaseCallers(boot.Roles), nil)
	if err != nil {
		t.Fatalf("openServerStore with %v: %v", values, err)
	}
	t.Cleanup(opened.Pool.Close)
	return opened
}

func requireBoundedTestDuration(t *testing.T, name string, most time.Duration, field func(bootConfig) time.Duration) {
	t.Helper()
	if got := field(resolveWith(t, nil)); got != 0 {
		t.Errorf("%s unset: %v, want 0, the deployment's %v", name, got, most)
	}
	for _, want := range []time.Duration{200 * time.Millisecond, most} {
		if got := field(resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()})); got != want {
			t.Errorf("%s=%s: %v, want %v", name, want, got, want)
		}
	}
	for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
			fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
	}
	past := (most + time.Millisecond).String()
	refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: past}, fmt.Sprintf("%s=%q (expected at most %s", name, past, most))
	refusedWith(t, map[string]string{name: "1s"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
}

func owes(t *testing.T, database *store.Store, index string) bool {
	t.Helper()
	owable, err := database.OwableIndexes()
	if err != nil {
		t.Fatalf("the owed set: %v", err)
	}
	return slices.ContainsFunc(owable, func(o store.OwableIndex) bool { return o.Schema+"."+o.Index == index })
}

func oidcGiveUpEndsEachIssuerRead(t *testing.T) {
	pool := signInPool(t, cookieClientID, cookieClientSecret)
	pods := oidctest.New(t)
	pods.PublishKey(t, "pod-key")
	keys, signing := iapKeySet(t)
	assertion := iapAssertion(t, keys, signing, testIAPAudience, "example.com")
	for _, run := range []struct {
		name   string
		giveUp clock.Deadline
		ends   bool
	}{
		{"the test's give-up", clock.DeadlineAt(testwait.GiveUpAt(t)), false},
		{"a moment already past", clock.DeadlineAt(time.Now().Add(-time.Minute), true), true},
	} {
		ctx := testwait.Context(t)
		iap := iapBoot(t, keys, nil)
		iap.OIDCGiveUp = run.giveUp
		_, verified := requestIdentityFor(iap, testSigningKey, nil, nil, nil, nil).(identity.IAPIdentity).Verifier.Verify(ctx, assertion)
		signIn := bootConfig{SignInIssuer: pool.URL(), SignInClientID: cookieClientID, SignInClientSecret: cookieClientSecret, OIDCGiveUp: run.giveUp}
		services := bootConfig{OIDCIssuers: []oidc.NamedIssuer{{Name: "pods", URL: pods.URL()}}, OIDCAudience: "dispatch", OIDCGiveUp: run.giveUp}
		for reader, err := range map[string]error{
			"the sign-in issuer's discovery":          signInFlow(signIn).Discover(ctx),
			"the service-account issuer's discovery":  serviceTokenVerifier(services).Discover(ctx),
			"the Identity-Aware Proxy key-set's read": verified,
		} {
			if ended := err != nil; ended != run.ends {
				t.Errorf("%s under %s: err = %v, want an ended read %t", reader, run.name, err, run.ends)
			}
		}
	}
}
