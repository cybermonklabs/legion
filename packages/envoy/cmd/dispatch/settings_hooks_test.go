//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEST_STORE_DELIVERY_LIMIT": func(t *testing.T) {
		const name = "DISPATCH_TEST_STORE_DELIVERY_LIMIT"
		for raw, want := range map[string]time.Duration{"": 0, "90s": 90 * time.Second} {
			boot := resolveWith(t, map[string]string{name: raw})
			if got := documentDeps(boot, "https://dispatch.example", docs.Deps{}).StoreDeliveryLimit; got != want {
				t.Errorf("%s=%q: the document service's StoreDeliveryLimit = %s, want %s", name, raw, got, want)
			}
		}
		for _, invalid := range []string{"0", "-1s", "soon"} {
			refusedWith(t, map[string]string{name: invalid}, fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
	},
	"DISPATCH_TEST_HOOKS": func(t *testing.T) {
		t.Parallel()
		unset := resolveWith(t, map[string]string{})
		for _, value := range []string{"1", "0"} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": value}); !reflect.DeepEqual(boot, unset) {
				t.Errorf("DISPATCH_TEST_HOOKS=%q: the boot configuration is %+v, want the one it has unset, %+v", value, boot, unset)
			}
		}
		t.Run("router", func(t *testing.T) {
			for _, overrides := range []map[string]string{{}, {"DISPATCH_TEST_HOOKS": "1"}, {"DISPATCH_TEST_HOOKS": "0"}} {
				router := routerFor(t, resolveWith(t, overrides), routes.AppContextOptions{})
				for _, hook := range []string{"/api/v1/live/_test/disconnect", "/api/v1/live/_test/rotate"} {
					request := signedIn(t, httptest.NewRequest(http.MethodPost, hook, nil), "alice")
					request.Header.Set("Sec-Fetch-Site", "same-origin")
					response := httptest.NewRecorder()
					router.ServeHTTP(response, request)
					if response.Code != http.StatusOK {
						t.Errorf("%v: POST %s answered %d %s, want %d", overrides, hook, response.Code, response.Body.String(), http.StatusOK)
					}
				}
			}
		})
		t.Run("safe delete switches", func(t *testing.T) {
			for _, overrides := range []map[string]string{{}, {"DISPATCH_TEST_HOOKS": "1"}, {"DISPATCH_TEST_HOOKS": "0"}} {
				boot := resolveWith(t, overrides)
				if boot.SafeDeleteHooks == nil {
					t.Fatalf("%v: the boot holds no switches of the safe delete, want dispatchd-test's", overrides)
				}
				request := signedIn(t, httptest.NewRequest(http.MethodPut, "/api/v1/artifacts/_test/safe-delete",
					strings.NewReader(`{"capability_check_off": true}`)), "alice")
				request.Header.Set("Sec-Fetch-Site", "same-origin")
				request.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				routerFor(t, boot, routes.AppContextOptions{}).ServeHTTP(response, request)
				if response.Code != http.StatusNoContent {
					t.Errorf("%v: PUT /api/v1/artifacts/_test/safe-delete answered %d %s, want %d", overrides, response.Code, response.Body.String(), http.StatusNoContent)
				}
				if service := documentDeps(boot, "", docs.Deps{}).SafeDeleteHooks; service == nil || service != boot.SafeDeleteHooks {
					t.Errorf("%v: the document service holds switches %p, want the boot's %p", overrides, service, boot.SafeDeleteHooks)
				} else if service.CapabilityCheckOn() {
					t.Errorf("%v: the document service reads the capability check on, want it off as the API's PUT set it", overrides)
				}
			}
		})
	},
	"DISPATCH_TEST_TABLE_COPY_INTERVAL": func(t *testing.T) {
		const name = "DISPATCH_TEST_TABLE_COPY_INTERVAL"
		production := graphstore.StoreCopyWaits{First: 30 * time.Second, Busy: 2 * time.Second, Failed: time.Minute, Difference: time.Hour, Older: 5 * time.Second}
		if waits := graphCopyWaitsOf(resolveWith(t, map[string]string{})); waits != production {
			t.Errorf("%s unset: the copy into the graph waits %+v, want %+v", name, waits, production)
		}
		const short = 100 * time.Millisecond
		if waits := graphCopyWaitsOf(resolveWith(t, map[string]string{name: "100ms"})); waits != (graphstore.StoreCopyWaits{First: short, Busy: short, Failed: short, Difference: short, Older: short}) {
			t.Errorf("%s=100ms: the copy into the graph waits %+v, want 100ms each time", name, waits)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
	},
	"DISPATCH_TEST_VERSION_PASS_INTERVAL": func(t *testing.T) {
		const name = "DISPATCH_TEST_VERSION_PASS_INTERVAL"
		production := versionPassWaits{first: 30 * time.Second, busy: 2 * time.Second, idle: 30 * time.Second}
		if waits := versionPassWaitsOf(resolveWith(t, map[string]string{})); waits != production {
			t.Errorf("%s unset: the version pass waits %+v, want %+v", name, waits, production)
		}
		short := versionPassWaits{first: 100 * time.Millisecond, busy: 100 * time.Millisecond, idle: 100 * time.Millisecond}
		if waits := versionPassWaitsOf(resolveWith(t, map[string]string{name: "100ms"})); waits != short {
			t.Errorf("%s=100ms: the version pass waits %+v, want %+v", name, waits, short)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
	},
	"DISPATCH_TEST_CREDENTIAL_CHECK": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CredentialCheck != 0 {
			t.Errorf("DISPATCH_TEST_CREDENTIAL_CHECK unset: CredentialCheck = %v, want 0 (the server's own one second)", boot.CredentialCheck)
		}
		const longCheck = 15 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_CREDENTIAL_CHECK": longCheck.String(),
		})
		if boot.CredentialCheck != longCheck {
			t.Errorf("DISPATCH_TEST_CREDENTIAL_CHECK: CredentialCheck = %v, want %v", boot.CredentialCheck, longCheck)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.CredentialCheck != longCheck {
			t.Errorf("DISPATCH_TEST_CREDENTIAL_CHECK: the router is handed CredentialCheck = %v, want %v", options.CredentialCheck, longCheck)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_CREDENTIAL_CHECK": invalid},
				fmt.Sprintf("DISPATCH_TEST_CREDENTIAL_CHECK=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_CI_RECONCILE_AT_START": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CIReconcileAtStart {
			t.Error("DISPATCH_TEST_CI_RECONCILE_AT_START unset: CIReconcileAtStart true")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_CI_RECONCILE_AT_START": "1"}); !boot.CIReconcileAtStart {
			t.Error("DISPATCH_TEST_CI_RECONCILE_AT_START=1: CIReconcileAtStart false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_CI_RECONCILE_AT_START": "true"}); boot.CIReconcileAtStart {
			t.Error("DISPATCH_TEST_CI_RECONCILE_AT_START=true: CIReconcileAtStart true, want only 1 to set it")
		}
	},
	"DISPATCH_TEST_CI_RECONCILE_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CIReconcileInterval != 0 {
			t.Errorf("DISPATCH_TEST_CI_RECONCILE_INTERVAL unset: CIReconcileInterval = %v, want 0 (cireconcile.Interval's five minutes)", boot.CIReconcileInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_CI_RECONCILE_INTERVAL": quick.String(),
		})
		if boot.CIReconcileInterval != quick {
			t.Errorf("DISPATCH_TEST_CI_RECONCILE_INTERVAL: CIReconcileInterval = %v, want %v", boot.CIReconcileInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_CI_RECONCILE_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_CI_RECONCILE_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_CI_OVERDUE_AFTER": func(t *testing.T) {
		const name = "DISPATCH_TEST_CI_OVERDUE_AFTER"
		if boot := resolveWith(t, nil); boot.CIOverdueAfter != 0 {
			t.Errorf("%s unset: CIOverdueAfter = %v, want 0 (production's waits)", name, boot.CIOverdueAfter)
		}
		if boot := resolveWith(t, map[string]string{name: "2s"}); boot.CIOverdueAfter != 2*time.Second {
			t.Errorf("%s=2s: CIOverdueAfter = %v, want 2s", name, boot.CIOverdueAfter)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
	},
	"DISPATCH_TEST_CI_REPAIR_PASS_LIMIT": func(t *testing.T) {
		const name = "DISPATCH_TEST_CI_REPAIR_PASS_LIMIT"
		if boot := resolveWith(t, nil); boot.CIRepairPassLimit != 0 {
			t.Errorf("%s unset: CIRepairPassLimit = %v, want 0 (a pass ends with its interval)", name, boot.CIRepairPassLimit)
		}
		if boot := resolveWith(t, map[string]string{name: "1m"}); boot.CIRepairPassLimit != time.Minute {
			t.Errorf("%s=1m: CIRepairPassLimit = %v, want 1m", name, boot.CIRepairPassLimit)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
	},
	"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); !boot.CIReconcilePassDeadline.IsZero() {
			t.Errorf("DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE unset: CIReconcilePassDeadline = %q, want the zero value (the pass bound at its interval)", boot.CIReconcilePassDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 7, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": want.String()})
			if got := boot.CIReconcilePassDeadline; got.String() != want.String() {
				t.Errorf("DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE=%q: CIReconcilePassDeadline = %q, want %q", want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "90s", "0", "2026-12-07"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": invalid},
				fmt.Sprintf("DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE=%q (expected an RFC 3339 moment, or none for no end)", invalid))
		}
	},
	"DISPATCH_TEST_DB_SAMPLE_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.DBSampleInterval != 0 {
			t.Errorf("DISPATCH_TEST_DB_SAMPLE_INTERVAL unset: DBSampleInterval = %v, want zero", boot.DBSampleInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_DB_SAMPLE_INTERVAL": quick.String(),
		})
		if boot.DBSampleInterval != quick {
			t.Errorf("DISPATCH_TEST_DB_SAMPLE_INTERVAL: DBSampleInterval = %v, want %v", boot.DBSampleInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_DB_SAMPLE_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_DB_SAMPLE_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_DB_SIZE_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.DBSizeInterval != 0 {
			t.Errorf("DISPATCH_TEST_DB_SIZE_INTERVAL unset: DBSizeInterval = %v, want zero", boot.DBSizeInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_DB_SIZE_INTERVAL": quick.String(),
		})
		if boot.DBSizeInterval != quick {
			t.Errorf("DISPATCH_TEST_DB_SIZE_INTERVAL: DBSizeInterval = %v, want %v", boot.DBSizeInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_DB_SIZE_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_DB_SIZE_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_DB_SIZE_RETRY": func(t *testing.T) {
		const name = "DISPATCH_TEST_DB_SIZE_RETRY"
		if boot := resolveWith(t, nil); boot.DBSizeRetry != 0 {
			t.Errorf("%s unset: DBSizeRetry = %v, want zero for the production default", name, boot.DBSizeRetry)
		}
		for _, valid := range []time.Duration{time.Second, time.Minute} {
			boot := resolveWith(t, map[string]string{name: valid.String()})
			if boot.DBSizeRetry != valid {
				t.Errorf("%s=%s: DBSizeRetry = %v", name, valid, boot.DBSizeRetry)
			}
			if boot.DBSizeInterval != 0 {
				t.Errorf("%s changed the ordinary size interval to %s", name, boot.DBSizeInterval)
			}
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "61s"}, "expected at most 1m0s")
	},
	"DISPATCH_TEST_INTAKE_TAKE_DEADLINE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); !boot.IntakeTakeDeadline.IsZero() {
			t.Errorf("DISPATCH_TEST_INTAKE_TAKE_DEADLINE unset: IntakeTakeDeadline = %q, want the zero value (each try at production's bounds)", boot.IntakeTakeDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 17, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_INTAKE_TAKE_DEADLINE": want.String()})
			if got := boot.IntakeTakeDeadline; got.String() != want.String() {
				t.Errorf("DISPATCH_TEST_INTAKE_TAKE_DEADLINE=%q: IntakeTakeDeadline = %q, want %q", want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "5s", "0", "2026-12-17"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_INTAKE_TAKE_DEADLINE": invalid},
				fmt.Sprintf("DISPATCH_TEST_INTAKE_TAKE_DEADLINE=%q (expected an RFC 3339 moment, or none for no end)", invalid))
		}
	},
	"DISPATCH_TEST_ROOM_QUERY_DEADLINE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); !boot.RoomQueryDeadline.IsZero() {
			t.Errorf("DISPATCH_TEST_ROOM_QUERY_DEADLINE unset: RoomQueryDeadline = %q, want the zero value (the room queries' 500 ms budget)", boot.RoomQueryDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 21, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_ROOM_QUERY_DEADLINE": want.String()})
			if got := boot.RoomQueryDeadline; got.String() != want.String() {
				t.Errorf("DISPATCH_TEST_ROOM_QUERY_DEADLINE=%q: RoomQueryDeadline = %q, want %q", want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "500ms", "0", "2026-12-21"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_ROOM_QUERY_DEADLINE": invalid},
				fmt.Sprintf("DISPATCH_TEST_ROOM_QUERY_DEADLINE=%q (expected an RFC 3339 moment, or none for no end)", invalid))
		}
	},
	"DISPATCH_TEST_ROOM_REREAD": func(t *testing.T) {
		const name = "DISPATCH_TEST_ROOM_REREAD"
		for raw, want := range map[string]bool{"": false, "on": false, "off": true} {
			boot := resolveWith(t, map[string]string{name: raw})
			if got := documentDeps(boot, "https://dispatch.example", docs.Deps{}).RoomFaults.RereadOff; got != want {
				t.Errorf("%s=%q: the document service's RoomFaults.RereadOff = %t, want %t", name, raw, got, want)
			}
		}
		for _, invalid := range []string{"1", "false", "Off"} {
			refusedWith(t, map[string]string{name: invalid}, fmt.Sprintf("%s=%q (expected on or off)", name, invalid))
		}
	},
	"DISPATCH_TEST_ROOM_OUTAGE_RENEWAL": func(t *testing.T) {
		const name = "DISPATCH_TEST_ROOM_OUTAGE_RENEWAL"
		for raw, want := range map[string]bool{"": false, "on": false, "off": true} {
			boot := resolveWith(t, map[string]string{name: raw})
			if got := documentDeps(boot, "https://dispatch.example", docs.Deps{}).RoomFaults.OutageRenewalOff; got != want {
				t.Errorf("%s=%q: the document service's RoomFaults.OutageRenewalOff = %t, want %t", name, raw, got, want)
			}
		}
		for _, invalid := range []string{"1", "false", "Off"} {
			refusedWith(t, map[string]string{name: invalid}, fmt.Sprintf("%s=%q (expected on or off)", name, invalid))
		}
	},
	"DISPATCH_TEST_ROOM_OUTAGE_RENEWAL_PERIOD": func(t *testing.T) {
		const name = "DISPATCH_TEST_ROOM_OUTAGE_RENEWAL_PERIOD"
		for raw, want := range map[string]time.Duration{"": 0, "1s": time.Second} {
			if got := resolveWith(t, map[string]string{name: raw}).RoomOutageRenewalPeriod; got != want {
				t.Errorf("%s=%q: RoomOutageRenewalPeriod = %s, want %s", name, raw, got, want)
			}
		}
		for _, invalid := range []string{"0", "-1s", "soon"} {
			refusedWith(t, map[string]string{name: invalid}, fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
	},
	"DISPATCH_TEST_ROOM_DROP_LEGACY": func(t *testing.T) {
		const name = "DISPATCH_TEST_ROOM_DROP_LEGACY"
		for raw, want := range map[string][]string{"": nil, " dispatch_doc_awareness ": {"dispatch_doc_awareness"}} {
			boot := resolveWith(t, map[string]string{name: raw})
			if got := documentDeps(boot, "https://dispatch.example", docs.Deps{}).RoomFaults.DropLegacy; !slices.Equal(got, want) {
				t.Errorf("%s=%q: the document service's RoomFaults.DropLegacy = %q, want %q", name, raw, got, want)
			}
		}
		for _, invalid := range []string{
			"dispatch_events", "dispatch_doc_awareness,",
			"dispatch_doc_head", "dispatch_doc_changed", "dispatch_doc_removed",
			"dispatch_doc_query", "dispatch_doc_answer", "dispatch_issue_open_changed",
		} {
			refusedWith(t, map[string]string{name: invalid}, fmt.Sprintf("%s=%q", name, invalid))
		}
	},
	"DISPATCH_TEST_ENVOY_CALL_DEADLINE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); !boot.EnvoyCallDeadline.IsZero() {
			t.Errorf("DISPATCH_TEST_ENVOY_CALL_DEADLINE unset: EnvoyCallDeadline = %q, want the zero value (each call's window)", boot.EnvoyCallDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 19, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_ENVOY_CALL_DEADLINE": want.String()})
			if got := boot.EnvoyCallDeadline; got.String() != want.String() {
				t.Errorf("DISPATCH_TEST_ENVOY_CALL_DEADLINE=%q: EnvoyCallDeadline = %q, want %q", want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "5s", "0", "2026-12-19"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_ENVOY_CALL_DEADLINE": invalid},
				fmt.Sprintf("DISPATCH_TEST_ENVOY_CALL_DEADLINE=%q (expected an RFC 3339 moment, or none for no end)", invalid))
		}

		var reads atomic.Int32
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reads.Add(1)
			_, _ = w.Write([]byte("[]"))
		}))
		defer listener.Close()
		agents := func(overrides map[string]string) *httptest.ResponseRecorder {
			t.Helper()
			overrides["ENVOY_URL"] = listener.URL
			response := httptest.NewRecorder()
			routerFor(t, resolveWith(t, overrides), routes.AppContextOptions{Store: storetest.Open(t)}).
				ServeHTTP(response, signedIn(t, httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil), "alice"))
			return response
		}
		var logged logtest.Buffer
		logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
		past := clock.DeadlineAt(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC), true)
		if response := agents(map[string]string{"DISPATCH_TEST_ENVOY_CALL_DEADLINE": past.String()}); response.Code != http.StatusServiceUnavailable || reads.Load() != 0 {
			t.Errorf("DISPATCH_TEST_ENVOY_CALL_DEADLINE=%q: GET /api/v1/agents answered %d %s after %d listener reads, want 503 and no read",
				past, response.Code, response.Body.String(), reads.Load())
		}
		if line, want := logged.Lines("dispatch: the Envoy listener did not answer"), fmt.Sprintf("call_window=%q", "the end "+past.String()); !strings.Contains(line, want) {
			t.Errorf("DISPATCH_TEST_ENVOY_CALL_DEADLINE=%q: the refusal's log line is %q, want it to hold %s", past, line, want)
		}
		if response := agents(map[string]string{}); response.Code != http.StatusOK || reads.Load() != 1 {
			t.Errorf("unset: GET /api/v1/agents answered %d %s after %d listener reads, want 200 after one", response.Code, response.Body.String(), reads.Load())
		}
	},
	"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.ParentPullRequestReadEvery != 0 {
			t.Errorf("DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY unset: ParentPullRequestReadEvery = %v, want 0 (delivery.ParentPullRequestReadEvery's hour)", boot.ParentPullRequestReadEvery)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": quick.String(),
		})
		if boot.ParentPullRequestReadEvery != quick {
			t.Errorf("DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY: ParentPullRequestReadEvery = %v, want %v", boot.ParentPullRequestReadEvery, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": invalid},
				fmt.Sprintf("DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_BOOT_REPAIR_RETRY": func(t *testing.T) {
		const name = "DISPATCH_TEST_BOOT_REPAIR_RETRY"
		if boot := resolveWith(t, nil); boot.BootRepairRetry != 0 {
			t.Errorf("%s unset: BootRepairRetry = %v, want 0", name, boot.BootRepairRetry)
		}
		boot := resolveWith(t, map[string]string{name: "100ms"})
		if boot.BootRepairRetry != 100*time.Millisecond {
			t.Errorf("%s: BootRepairRetry = %v, want 100ms", name, boot.BootRepairRetry)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
	},
	"DISPATCH_TEST_APPLICATION_NAME": func(t *testing.T) {
		const name = "DISPATCH_TEST_APPLICATION_NAME"
		base := storetest.Open(t)
		dsn := base.Pool.Config().ConnString()
		before, err := store.PoolConfig(dsn)
		if err != nil {
			t.Fatal("parse the supplied connection configuration")
		}
		boot, err := resolveBootConfig(bootEnvironment(map[string]string{"DATABASE_URL": dsn}))
		if err != nil {
			t.Fatal("resolve the application-name test configuration")
		}
		database, err := openServerStore(t.Context(), boot, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		params, identity := database.Pool.Config().ConnConfig.RuntimeParams, database.Pool.Identity()
		database.Pool.Close()
		for param, value := range before.ConnConfig.RuntimeParams {
			if param == "application_name" {
				value = store.SessionName(value, identity)
			}
			if params[param] != value {
				t.Errorf("an omitted test identity changed the expanded startup parameter %s", param)
			}
		}
		for _, row := range []struct {
			env  map[string]string
			want string
		}{
			{map[string]string{"DATABASE_URL": dsn, name: "child-name"}, "child-name"},
			{map[string]string{"DATABASE_URL": dsn, name: ""}, ""},
		} {
			boot, err := resolveBootConfig(bootEnvironment(row.env))
			if err != nil {
				t.Fatal("resolve the application-name test configuration")
			}
			database, err := openServerStore(t.Context(), boot, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			var application string
			err = database.Pool.QueryRow(t.Context(), `select current_setting('application_name')`).Scan(&application)
			want := store.SessionName(row.want, database.Pool.Identity())
			database.Pool.Close()
			if err != nil {
				t.Fatal("read the server root backend identity")
			}
			if application != want {
				t.Fatalf("server root backend = %q; want %q", application, want)
			}
		}
		for _, dsn := range []string{"host=127.0.0.1 port=1 pool_max_conns=4", "postgres://127.0.0.1:1/none?%20Application_Name=not-an-alias"} {
			application := "child-name"
			database, err := openServerStore(t.Context(), bootConfig{DatabaseURL: dsn, Roles: dispatchroles.All, bootTestSettings: bootTestSettings{ApplicationName: &application}}, nil, nil)
			if err == nil {
				database.Pool.Close()
				t.Fatal("an identity override bypassed the DSN guard")
			}
			if !strings.Contains(err.Error(), store.DSNSetting) {
				t.Fatalf("DSN guard did not name its setting: %v", err)
			}
		}
	},
	"DISPATCH_TEST_EXTRA_LEASE_CALLER": func(t *testing.T) {
		const name = "DISPATCH_TEST_EXTRA_LEASE_CALLER"
		boot := resolveWith(t, map[string]string{name: "extra test caller"})
		if boot.ExtraLeaseCaller != "extra test caller" {
			t.Errorf("%s did not reach the lease setup: got %q", name, boot.ExtraLeaseCaller)
		}
	},
	"DISPATCH_TEST_LEASE_INTERVAL": func(t *testing.T) {
		const name = "DISPATCH_TEST_LEASE_INTERVAL"
		if boot := resolveWith(t, nil); boot.LeaseInterval != 0 {
			t.Errorf("%s unset: LeaseInterval = %v, want 0", name, boot.LeaseInterval)
		}
		boot := resolveWith(t, map[string]string{name: "2s"})
		if boot.LeaseInterval != 2*time.Second {
			t.Errorf("%s: LeaseInterval = %v, want 2s", name, boot.LeaseInterval)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
	},
	"DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD": func(t *testing.T) {
		const name = "DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD"
		if boot := resolveWith(t, nil); boot.SuggestionOutcomePeriod != 0 {
			t.Errorf("%s unset: SuggestionOutcomePeriod = %v, want 0, the sweep's minute", name, boot.SuggestionOutcomePeriod)
		}
		if boot := resolveWith(t, map[string]string{name: "2s"}); boot.SuggestionOutcomePeriod != 2*time.Second {
			t.Errorf("%s=2s: SuggestionOutcomePeriod = %v, want 2s", name, boot.SuggestionOutcomePeriod)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
	},
	"DISPATCH_TEST_OIDC_GIVE_UP": func(t *testing.T) {
		const name = "DISPATCH_TEST_OIDC_GIVE_UP"
		if boot := resolveWith(t, nil); !boot.OIDCGiveUp.IsZero() {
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
			boot := resolveWith(t, map[string]string{name: want.String()})
			if got := boot.OIDCGiveUp; got.String() != want.String() {
				t.Errorf("%s=%q: OIDCGiveUp = %q, want %q", name, want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "10s", "0", "2026-12-07"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected an RFC 3339 moment, or none for no end)", name, invalid))
		}
		t.Run("readers", oidcGiveUpEndsEachIssuerRead)
	},
	"DISPATCH_TEST_BROKER_TOKEN_GIVE_UP": func(t *testing.T) {
		const name = "DISPATCH_TEST_BROKER_TOKEN_GIVE_UP"
		if boot := resolveWith(t, nil); !boot.BrokerTokenGiveUp.IsZero() {
			t.Errorf("%s unset: BrokerTokenGiveUp = %q, want the zero value (each wait's own bound)", name, boot.BrokerTokenGiveUp)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 27, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{name: want.String()})
			if got := boot.BrokerTokenGiveUp; got.String() != want.String() {
				t.Errorf("%s=%q: BrokerTokenGiveUp = %q, want %q", name, want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "2s", "2026-12-27"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected an RFC 3339 moment, or none for no end)", name, invalid))
		}
		t.Run("readers", brokerTokenGiveUpEndsEachWait)
	},
	"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD": func(t *testing.T) {
		const name = "DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD"
		if boot := resolveWith(t, map[string]string{}); boot.SettlementResumePeriod != 0 {
			t.Errorf("unset %s = %s, want 0 to keep the production cadence", name, boot.SettlementResumePeriod)
		}
		if boot := resolveWith(t, map[string]string{name: "5s"}); boot.SettlementResumePeriod != 5*time.Second {
			t.Errorf("%s: period = %s, want 5s", name, boot.SettlementResumePeriod)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{name: invalid}, fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
	},
	"DISPATCH_TEST_STREAM_KEEP_PERIOD": func(t *testing.T) {
		const name = "DISPATCH_TEST_STREAM_KEEP_PERIOD"
		if boot := resolveWith(t, map[string]string{}); boot.StreamKeepPeriod != 0 {
			t.Errorf("%s unset: StreamKeepPeriod = %s, want 0 to keep the production period", name, boot.StreamKeepPeriod)
		}
		if boot := resolveWith(t, map[string]string{name: "2s"}); boot.StreamKeepPeriod != 2*time.Second {
			t.Errorf("%s=2s: StreamKeepPeriod = %s, want 2s", name, boot.StreamKeepPeriod)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{name: invalid}, fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
	},
	"DISPATCH_TEST_BLOCK_INDEX_WAKE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.BlockIndexTestWake {
			t.Error("the block-index wake is enabled without a test setting")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_BLOCK_INDEX_WAKE": "1"}); !boot.BlockIndexTestWake {
			t.Error("the test setting did not enable the block-index wake")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_BLOCK_INDEX_WAKE": "true"}); boot.BlockIndexTestWake {
			t.Error("DISPATCH_TEST_BLOCK_INDEX_WAKE=true: the block-index wake is enabled, want only 1 to enable it")
		}
	},
	migrateTestRetryBudgetSetting: func(t *testing.T) {
		refusedWith(t, map[string]string{migrateTestRetryBudgetSetting: "0s"}, "expected a positive Go duration")
		if boot := resolveWith(t, map[string]string{}); boot.MigrateTestRetryBudget != 0 {
			t.Errorf("default migration retry budget = %s; want the zero value that keeps production's", boot.MigrateTestRetryBudget)
		}
		if boot := resolveWith(t, map[string]string{migrateTestRetryBudgetSetting: "6s"}); boot.MigrateTestRetryBudget != 6*time.Second {
			t.Errorf("migration retry budget = %s; want 6s", boot.MigrateTestRetryBudget)
		}
	},
	"DISPATCH_TEST_MIGRATE_WAIT_ONCE": func(t *testing.T) {
		const name = "DISPATCH_TEST_MIGRATE_WAIT_ONCE"
		if boot := resolveWith(t, map[string]string{}); boot.MigrateWaitOnce {
			t.Errorf("%s unset: MigrateWaitOnce true", name)
		}
		if boot := resolveWith(t, map[string]string{name: "1"}); !boot.MigrateWaitOnce {
			t.Errorf("%s=1: MigrateWaitOnce false", name)
		}
		if boot := resolveWith(t, map[string]string{name: "true"}); boot.MigrateWaitOnce {
			t.Errorf("%s=true: MigrateWaitOnce true, want only 1 to set it", name)
		}
	},
	"DISPATCH_TEST_DELIVERY_SHORT_HOLDS": func(t *testing.T) {
		const name = "DISPATCH_TEST_DELIVERY_SHORT_HOLDS"
		if boot := resolveWith(t, map[string]string{}); boot.DeliveryShortHolds {
			t.Errorf("%s unset: DeliveryShortHolds true", name)
		}
		if boot := resolveWith(t, map[string]string{name: "1"}); !boot.DeliveryShortHolds {
			t.Errorf("%s=1: DeliveryShortHolds false", name)
		}
		if boot := resolveWith(t, map[string]string{name: "true"}); boot.DeliveryShortHolds {
			t.Errorf("%s=true: DeliveryShortHolds true, want only 1 to set it", name)
		}
	},
	"DISPATCH_TEST_DELIVERY_STANDBY_REPORTS": func(t *testing.T) {
		const name = "DISPATCH_TEST_DELIVERY_STANDBY_REPORTS"
		if boot := resolveWith(t, map[string]string{name: "1"}); !boot.DeliveryStandbyReports {
			t.Errorf("%s=1 did not select reports of every standby decision", name)
		}
		if boot := resolveWith(t, map[string]string{}); boot.DeliveryStandbyReports {
			t.Errorf("%s unset did not keep the normal reporting interval", name)
		}
	},
	"DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD": func(t *testing.T) {
		const name = "DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD"
		if boot := resolveWith(t, map[string]string{}); boot.SearchFillShortHold {
			t.Errorf("%s unset: SearchFillShortHold true", name)
		}
		if boot := resolveWith(t, map[string]string{name: "1"}); !boot.SearchFillShortHold {
			t.Errorf("%s=1: SearchFillShortHold false", name)
		}
		if boot := resolveWith(t, map[string]string{name: "true"}); boot.SearchFillShortHold {
			t.Errorf("%s=true: SearchFillShortHold true, want only 1 to set it", name)
		}
	},
	"DISPATCH_TEST_DELIVERY_COMMIT": func(t *testing.T) {
		const name = "DISPATCH_TEST_DELIVERY_COMMIT"
		if boot := resolveWith(t, map[string]string{}); boot.DeliveryCommit != "" {
			t.Errorf("%s unset: DeliveryCommit = %q, want every delivery write to commit", name, boot.DeliveryCommit)
		}
		for _, mode := range []string{"hold", "rollback"} {
			if boot := resolveWith(t, map[string]string{name: mode}); boot.DeliveryCommit != mode {
				t.Errorf("%s=%s: DeliveryCommit = %q, want %q", name, mode, boot.DeliveryCommit, mode)
			}
		}
		refusedWith(t, map[string]string{name: "commit"}, name+`="commit" (expected hold, rollback or unset)`)
	},
	clockOffsetSetting: func(t *testing.T) {
		unset := resolveWith(t, nil)
		var plain routes.AppContextOptions
		appTestHooks(unset, &plain)
		if unset.ClockOffset != 0 || plain.Clock != nil || testHookAgentClock(envGetter(nil)) != nil {
			t.Errorf("%s unset: ClockOffset = %s, server clock %v, agent's clock %v; want the real time for both", clockOffsetSetting,
				unset.ClockOffset, plain.Clock, testHookAgentClock(envGetter(nil)))
		}
		const offset = -1000 * time.Hour
		server := map[string]string{clockOffsetSetting: offset.String()}
		boot := resolveWith(t, server)
		if boot.ClockOffset != offset {
			t.Fatalf("%s=%s: ClockOffset = %s", clockOffsetSetting, offset, boot.ClockOffset)
		}
		var built routes.AppContextOptions
		appTestHooks(boot, &built)
		passed := map[string]string{}
		for _, setting := range agentModelSettings(envGetter(server)) {
			name, value, _ := strings.Cut(setting, "=")
			passed[name] = value
		}
		agentClock := testHookAgentClock(envGetter(passed))
		if built.Clock == nil || agentClock == nil {
			t.Fatalf("%s=%s: server clock %v, agent's clock %v (its server passed it %v); want both moved", clockOffsetSetting, offset,
				built.Clock, agentClock, slices.Sorted(maps.Keys(passed)))
		}
		for who, now := range map[string]func() time.Time{"the server's clock": built.Clock.Now, "the agent's clock": agentClock.Now} {
			if moved := time.Until(now()); moved > offset || moved < offset-time.Minute {
				t.Errorf("%s=%s: %s reads %s from the real time, want %s", clockOffsetSetting, offset, who, moved, offset)
			}
		}
		for _, invalid := range []string{"soon", "2026-11-18T12:00:00Z"} {
			refusedWith(t, map[string]string{clockOffsetSetting: invalid},
				fmt.Sprintf("%s=%q (expected a Go duration, such as -1000h or 90m)", clockOffsetSetting, invalid))
		}
	},
	"DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD": func(t *testing.T) {
		const name = "DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD"
		if boot := resolveWith(t, nil); boot.GitHubRatePublishPeriod != 0 {
			t.Fatalf("without %s: period = %s, want the production default", name, boot.GitHubRatePublishPeriod)
		}
		if boot := resolveWith(t, map[string]string{name: "1s"}); boot.GitHubRatePublishPeriod != time.Second {
			t.Errorf("%s=1s: period = %s, want 1s", name, boot.GitHubRatePublishPeriod)
		}
		refusedWith(t, map[string]string{name: "0s"}, "expected a positive Go duration")
		refusedWith(t, map[string]string{name: "61s"}, "expected at most 1m0s")
	},
	"DISPATCH_TEST_LARGE_TABLE_BYTES": func(t *testing.T) {
		const name = "DISPATCH_TEST_LARGE_TABLE_BYTES"
		if boot := resolveWith(t, nil); boot.LargeTableBytes != 0 {
			t.Errorf("%s unset: LargeTableBytes = %d, want 0 (store.LargeTableBytes)", name, boot.LargeTableBytes)
		}
		for raw, want := range map[string]int64{"1": 1, " 4096 ": 4096} {
			if boot := resolveWith(t, map[string]string{name: raw}); boot.LargeTableBytes != want {
				t.Errorf("%s=%q: LargeTableBytes = %d, want %d", name, raw, boot.LargeTableBytes, want)
			}
		}
		for _, invalid := range []string{"x", "0", "-1", "1.5", "+1"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected a positive integer)", name, invalid))
		}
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
		if boot := resolveWith(t, map[string]string{name: " " + dir + " "}); boot.ExtraMigrations != dir {
			t.Errorf("%s=%q: ExtraMigrations = %q, want %q", name, dir, boot.ExtraMigrations, dir)
		}
		for _, invalid := range []string{filepath.Join(dir, "absent"), migration} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected a directory of migrations)", name, invalid))
		}
		databaseURL := databaseURLOf(t, storetest.Open(t))
		for value, want := range map[string]bool{dir: true, "": false} {
			if got := owes(t, openedServerStore(t, databaseURL, map[string]string{name: value}), "public.reader_case_build"); got != want {
				t.Errorf("%s=%q: the server's store owes public.reader_case_build %t, want %t", name, value, got, want)
			}
		}
	},
	"DISPATCH_TEST_INDEX_BUILD_JOB_OFF": func(t *testing.T) {
		const name = "DISPATCH_TEST_INDEX_BUILD_JOB_OFF"
		if boot := resolveWith(t, map[string]string{name: "1"}); !boot.IndexBuildJobOff {
			t.Errorf("%s=1: IndexBuildJobOff false", name)
		}
		if boot := resolveWith(t, map[string]string{name: "true"}); boot.IndexBuildJobOff {
			t.Errorf("%s=true: IndexBuildJobOff true, want only 1 to set it", name)
		}
		if boot := resolveWith(t, nil); boot.IndexBuildJobOff {
			t.Errorf("%s unset: IndexBuildJobOff true", name)
		}
	},
	"DISPATCH_TEST_RETIRED_INDEXES": func(t *testing.T) {
		const name = "DISPATCH_TEST_RETIRED_INDEXES"
		if boot := resolveWith(t, nil); boot.RetiredIndexes != nil {
			t.Errorf("%s unset: RetiredIndexes = %q, want none", name, boot.RetiredIndexes)
		}
		want := []string{"public.ib_gone_t.ib_gone_x", "public.graph_tuples.graph_tuples_current_in"}
		if boot := resolveWith(t, map[string]string{name: " public.ib_gone_t.ib_gone_x , public.graph_tuples.graph_tuples_current_in "}); !slices.Equal(boot.RetiredIndexes, want) {
			t.Errorf("%s: RetiredIndexes = %q, want %q", name, boot.RetiredIndexes, want)
		}
		for _, invalid := range []string{"public.ib_gone_x", "ib_gone_x", "public..ib_gone_x", "public.t.x.y", "public.t.x,,public.t.y"} {
			refusedWith(t, map[string]string{name: invalid}, "(expected schema.table.index)")
		}
	},
	"DISPATCH_TEST_INDEX_BUILD_RETRY": func(t *testing.T) {
		requireBoundedTestDuration(t, "DISPATCH_TEST_INDEX_BUILD_RETRY", platform.OwedIndexBuildRetry, func(boot bootConfig) time.Duration { return boot.IndexBuildRetry })
	},
	"DISPATCH_TEST_INDEX_BUILD_OVERDUE": func(t *testing.T) {
		requireBoundedTestDuration(t, "DISPATCH_TEST_INDEX_BUILD_OVERDUE", platform.IndexBuildOverdueAfter, func(boot bootConfig) time.Duration { return boot.IndexBuildOverdue })
	},
	"DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY": func(t *testing.T) {
		requireBoundedTestDuration(t, "DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY", platform.IndexBuildOverdueEvery, func(boot bootConfig) time.Duration { return boot.IndexBuildOverdueEvery })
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
	"DISPATCH_TEST_RUM_INTAKE_ORIGIN": rumTestOriginReachesOnlyTheForward,
})

func openedServerStore(t *testing.T, databaseURL string, values map[string]string) *store.Store {
	t.Helper()
	env := map[string]string{"DATABASE_URL": databaseURL}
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
		if got := field(resolveWith(t, map[string]string{name: want.String()})); got != want {
			t.Errorf("%s=%s: %v, want %v", name, want, got, want)
		}
	}
	for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
		refusedWith(t, map[string]string{name: invalid},
			fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
	}
	past := (most + time.Millisecond).String()
	refusedWith(t, map[string]string{name: past}, fmt.Sprintf("%s=%q (expected at most %s", name, past, most))
}

func owes(t *testing.T, database *store.Store, index string) bool {
	t.Helper()
	owable, err := database.OwableIndexes()
	if err != nil {
		t.Fatalf("the owed set: %v", err)
	}
	return slices.ContainsFunc(owable, func(o store.OwableIndex) bool { return o.Schema+"."+o.Index == index })
}

func rumTestOriginReachesOnlyTheForward(t *testing.T) {
	const origin = "http://127.0.0.1:7777"
	const setting = "DISPATCH_TEST_RUM_INTAKE_ORIGIN"
	values := rumFixtureSettings()
	values[setting] = origin + "/"
	values["DISPATCH_LISTEN_HOST"] = "127.0.0.1"
	for _, fixture := range []struct {
		name string
		env  settingValues
	}{
		{"trusted_header", envGetter(headerIdentityEnvironment(values))},
		{"dev_sign_in", devSignInEnvironment(values)},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			boot, err := resolveBootConfig(fixture.env)
			if err != nil || boot.RUM == nil || boot.RUM.IntakeOrigin.String() != origin {
				t.Fatal("the loopback test origin did not replace the intake origin")
			}
			got := rumShellConfig(t, boot)
			if len(got) != 5 || got["proxy"] != "/api/v2/rum/forward" {
				t.Fatal("the dashboard must still use the same-origin forward with a local intake")
			}
			for _, value := range got {
				if strings.Contains(value, origin) {
					t.Fatal("the loopback origin reached the browser configuration")
				}
			}
		})
	}
	assertRUMRefusal(t, bootEnvironment(values), values, setting)
	cookieWithoutOIDC := withOverrides(values, map[string]string{"DISPATCH_IDENTITY": "cookie"})
	assertRUMRefusal(t, envGetter(headerIdentityEnvironment(cookieWithoutOIDC)), cookieWithoutOIDC, setting)
	partial := withOverrides(values, map[string]string{
		"DISPATCH_RUM_APPLICATION_ID": "",
		"DISPATCH_RUM_CLIENT_TOKEN":   "",
		"DISPATCH_RUM_SITE":           "datadog.example",
	})
	assertRUMRefusal(t, bootEnvironment(partial), partial, setting)
	assertRUMDisabled(t, envGetter(headerIdentityEnvironment(partial)), partial,
		[]string{"DISPATCH_RUM_APPLICATION_ID", "DISPATCH_RUM_CLIENT_TOKEN"}, "DISPATCH_RUM_SITE")
	public := withOverrides(values, map[string]string{"DISPATCH_LISTEN_HOST": "0.0.0.0"})
	assertRUMRefusal(t, envGetter(headerIdentityEnvironment(public)), public, setting)
	if _, err := resolveBootConfig(devSignInEnvironment(public)); err == nil || !strings.Contains(err.Error(), "DISPATCH_LISTEN_HOST") {
		t.Fatal("dev sign-in with a RUM capture did not refuse a non-loopback listener")
	}
	configuredKey := withOverrides(values, map[string]string{"DISPATCH_SIGNING_KEY": "production-cookie-key"})
	assertRUMRefusal(t, devSignInEnvironment(configuredKey), values, "DISPATCH_SIGNING_KEY")
	wrongPartial := withOverrides(partial, map[string]string{setting: origin + "/capture"})
	assertRUMRefusal(t, envGetter(headerIdentityEnvironment(wrongPartial)), wrongPartial, setting)
	for _, invalid := range []string{
		"http://example.net:7777",
		"https://127.0.0.1:7777",
		"http://user:password@127.0.0.1:7777",
		"http://127.0.0.1:7777/capture",
		"http://127.0.0.1:7777/%2F",
		"http://127.0.0.1:7777?",
		"http://127.0.0.1:7777?query",
		"http://127.0.0.1:7777#",
		"http://127.0.0.1:7777#fragment",
		"\t",
	} {
		wrong := withOverrides(values, map[string]string{setting: invalid})
		assertRUMRefusal(t, envGetter(headerIdentityEnvironment(wrong)), wrong, setting)
		assertRUMRefusal(t, devSignInEnvironment(wrong), wrong, setting)
	}
}

// dispatchd-test's own rows of the settings table (testSettingRows, the group it declares last) and
// the names the production build refuses (testSettingNames) are one list, in one order: the
// production build refuses exactly what dispatchd-test takes. A name that one list lacks fails naming
// it, and a list in another order fails too. The table ends with those rows, so `dispatchd-test
// settings` prints them after the rows every build reads, and no other row of it is a DISPATCH_TEST_
// setting: one added to another group would be taken by the production build too, and refused by
// nothing.
func TestTheTestSettingRowsAreTheRefusedNames(t *testing.T) {
	t.Parallel()
	var rows []string
	for _, row := range testSettingRows {
		rows = append(rows, row.Name)
	}
	for _, mismatch := range nameMismatches("the testhooks rows", rows, "testSettingNames", testSettingNames) {
		t.Error(mismatch)
	}
	if !slices.Equal(rows, testSettingNames) {
		t.Errorf("the testhooks rows are %q, want them in testSettingNames' order, %q", rows, testSettingNames)
	}
	table := settings()
	if len(table) < len(rows) {
		t.Fatalf("the settings table holds %d rows, fewer than dispatchd-test's own %d", len(table), len(rows))
	}
	var tail []string
	for _, row := range table[len(table)-len(rows):] {
		tail = append(tail, row.Name)
	}
	if !slices.Equal(tail, testSettingNames) {
		t.Errorf("the settings table ends with %q, want dispatchd-test's rows in testSettingNames' order, %q", tail, testSettingNames)
	}
	for _, row := range table[:len(table)-len(rows)] {
		if strings.HasPrefix(row.Name, "DISPATCH_TEST_") {
			t.Errorf("the settings table holds %s outside dispatchd-test's rows (testSettingRows), so the production build takes it", row.Name)
		}
	}
}

func nameMismatches(aName string, a []string, bName string, b []string) []string {
	var mismatches []string
	for _, name := range missing(a, b) {
		mismatches = append(mismatches, fmt.Sprintf("%s hold %s, which %s do not", aName, name, bName))
	}
	for _, name := range missing(b, a) {
		mismatches = append(mismatches, fmt.Sprintf("%s hold %s, which %s do not", bName, name, aName))
	}
	return mismatches
}

// dispatchd-test serves its hooks with no setting to turn them on: started with no
// DISPATCH_TEST_HOOKS at all, it answers the live rotate hook, and its boot log says the agent
// conversation relay and the queue of targeted messages are the test hooks' (testHookAgentStream,
// testHookAgentPublisher).
func TestDispatchdTestServesItsHooksWithoutTheSetting(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Without: []string{"DISPATCH_TEST_HOOKS"}})
	for _, variable := range process.Cmd.Env {
		if strings.HasPrefix(variable, "DISPATCH_TEST_HOOKS=") {
			t.Fatalf("dispatchd-test was started with %s, want no such setting", variable)
		}
	}
	process.waitHealthy(t)
	if answer := process.send(t, http.MethodPost, "/api/v1/live/_test/rotate", "", asUser(dispatchTestLogin)); answer.status != http.StatusOK {
		t.Errorf("POST /api/v1/live/_test/rotate answered %s, want the base's 200", answer)
	}
	for _, line := range []string{
		"dispatch: agent conversation relay served from the test hook",
		"dispatch: targeted messages for a session no store holds go to the test hook's recorder",
	} {
		if !strings.Contains(process.Output.String(), line) {
			t.Errorf("dispatchd-test's boot log holds no %q:\n%s", line, process.Output.String())
		}
	}
}

func init() {
	taggedIntegerSettingCases["DISPATCH_TEST_LARGE_TABLE_BYTES"] = integerSettingCase{digits: "4096"}
}

// The document service main builds carries its test hooks switched on in dispatchd-test, whatever
// the settings say (documentDeps, documentTestHooks): set or not, the old switch changes nothing.
func TestDocumentDepsTurnTheDocumentTestHooksOn(t *testing.T) {
	t.Parallel()
	for _, overrides := range []map[string]string{{}, {"DISPATCH_TEST_HOOKS": "1"}, {"DISPATCH_TEST_HOOKS": "0"}} {
		if got := documentDeps(resolveWith(t, overrides), "", docs.Deps{}).TestHooks; !got {
			t.Errorf("%v: docs.Deps.TestHooks = %+v, want the document test hooks on in dispatchd-test", overrides, got)
		}
	}
}

func requireDocumentCap(t *testing.T, documents *docs.Service, name, value string, want int) {
	t.Helper()
	if got := documents.ConnectionCapForTest(); got != want {
		t.Errorf("%s=%q: the document service's cap is %d, want %d", name, value, got, want)
	}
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
		signIn := bootConfig{SignInIssuer: pool.URL(), SignInClientID: cookieClientID, SignInClientSecret: cookieClientSecret, bootTestSettings: bootTestSettings{OIDCGiveUp: run.giveUp}}
		services := bootConfig{OIDCIssuers: []oidc.NamedIssuer{{Name: "pods", URL: pods.URL()}}, OIDCAudience: "dispatch", bootTestSettings: bootTestSettings{OIDCGiveUp: run.giveUp}}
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

func giveUpOIDCAt(boot *bootConfig, at clock.Deadline) { boot.OIDCGiveUp = at }

func giveUpBrokerTokenAt(boot *bootConfig, at clock.Deadline) { boot.BrokerTokenGiveUp = at }

func brokerTokenGiveUpEndsEachWait(t *testing.T) {
	const (
		origin = "https://dispatch.example"
		token  = "a-token-whose-proof-the-store-records"
	)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: "ses_broker_token_give_up", Person: "alice", ProjectScope: cipheroauth.ProjectScopeNamed,
		Projects: []string{"INFRA"}, Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(),
		ValidFor: new(int64(8)), ClientID: cipheroauth.ExchangeClientID, Thumbprint: caller.JKT(),
	})
	database := storetest.Open(t)
	accountToken := writeFile(t, "account-token", "dispatchs-own-account-token")
	verifierFor := func(t *testing.T, giveUp clock.Deadline) *ciphertoken.Verifier {
		t.Helper()
		boot := bootConfig{AgentSecretsURL: broker.Server.URL, AgentSecretsTokenFile: accountToken, bootTestSettings: bootTestSettings{BrokerTokenGiveUp: giveUp}}
		verifier, err := brokerTokenVerifier(boot, database, origin)
		if err != nil {
			t.Fatalf("build the broker token verifier: %v", err)
		}
		return verifier
	}

	t.Run("the introspection", func(t *testing.T) {
		asked := broker.Count()
		_, err := verifierFor(t, clock.DeadlineAt(time.Now().Add(-time.Minute), true)).
			Verify(testwait.Context(t), caller.Signed(t, http.MethodGet, origin+"/api/v1/whoami", token))
		if !errors.Is(err, ciphertoken.ErrBrokerUnreachable) || !errors.Is(err, context.DeadlineExceeded) || broker.Count() != asked {
			t.Errorf("a check under a give-up already past: err = %v, %d introspections; want the introspection ended at its give-up before it asked", err, broker.Count()-asked)
		}
	})
	t.Run("the proof's spend", func(t *testing.T) {
		const hold = 2500 * time.Millisecond
		verifier := verifierFor(t, clock.DeadlineAt(testwait.GiveUpAt(t)))
		signed := caller.Signed(t, http.MethodGet, origin+"/api/v1/whoami", token)
		ctx := testwait.Context(t)
		holder, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the transaction that holds the proof table: %v", err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(t.Context(), `lock table dpop_proofs in exclusive mode`); err != nil {
			t.Fatalf("hold the proof table: %v", err)
		}
		verified := make(chan error, 1)
		go func() {
			_, err := verifier.Verify(ctx, signed)
			verified <- err
		}()
		storetest.WaitForStatementBehindBeforeAnswer(t, database, holder, dpopreplay.SpendStatement, "the check", verified)
		testwait.Quiet(t, "the check whose proof's spend waits for the held table", verified, hold,
			"the spend's own 2 s bound runs on the real clock from the moment the spend queues, so only time passing past it shows that the give-up replaced it")
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatalf("release the proof table after %v: %v", hold, err)
		}
		if err := testwait.Receive(t, "the check whose proof's spend waited for the held table", verified); err != nil {
			t.Errorf("a check under the test's give-up whose spend waited %v behind the held table, past the spend's own 2 s bound: %v, want the spend to wait for the table", hold, err)
		}
	})
}
