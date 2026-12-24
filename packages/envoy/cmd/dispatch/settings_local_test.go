package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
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
	"DISPATCH_TEST_MIGRATE_WAIT_ONCE": func(t *testing.T) {
		const name = "DISPATCH_TEST_MIGRATE_WAIT_ONCE"
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_INTAKE_TAKE_DEADLINE": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_TEST_INTAKE_TAKE_DEADLINE": "none"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_INTAKE_TAKE_DEADLINE")
	},
	"DISPATCH_TEST_ENVOY_CALL_DEADLINE": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_TEST_ENVOY_CALL_DEADLINE": "none"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_ENVOY_CALL_DEADLINE")
	},
	"DISPATCH_TEST_BOOT_REPAIR_RETRY": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_TEST_BOOT_REPAIR_RETRY": "100ms"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_DELIVERY_COMMIT": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_TEST_DELIVERY_COMMIT": "hold"},
			"DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_DELIVERY_COMMIT")
	},
	"DISPATCH_TEST_CREDENTIAL_CHECK": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_TEST_CREDENTIAL_CHECK": "15s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
})
