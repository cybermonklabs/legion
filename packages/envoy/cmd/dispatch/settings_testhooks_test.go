//go:build testhooks

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestEverySettingReachesItsReader gets a case for each of dispatchd-test's own settings
// (testSettingRows) here, each handing its setting to its reader through the settings read alone.
// Each case sets its setting by itself, with no other setting beside it: dispatchd-test takes each
// of them with no switch to turn it on. The production build declares none, since that build's
// table lists none (TestTheProductionBuildRefusesEachTestSetting holds its refusal of each).
var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEST_HOOKS": func(t *testing.T) {
		// Taken and ignored: with it, with 0 and without it, dispatchd-test boots to one
		// configuration.
		unset := resolveWith(t, map[string]string{})
		for _, value := range []string{"1", "0"} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": value}); !reflect.DeepEqual(boot, unset) {
				t.Errorf("DISPATCH_TEST_HOOKS=%q: the boot configuration is %+v, want the one it has unset, %+v", value, boot, unset)
			}
		}
		// The routes a build from before the testhooks tag mounted only with it: the e2e harness's
		// hooks that close every open live socket, as a restart (1012) or the socket's age (4001)
		// does. dispatchd-test serves them however it is set.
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
	},
	"DISPATCH_TEST_SETTLE_DELAY": func(t *testing.T) {
		const longDelay = 30 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_SETTLE_DELAY": longDelay.String(),
		})
		if boot.SettleDelay != longDelay {
			t.Errorf("DISPATCH_TEST_SETTLE_DELAY: SettleDelay = %v, want %v", boot.SettleDelay, longDelay)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_SETTLE_DELAY": invalid},
				fmt.Sprintf("DISPATCH_TEST_SETTLE_DELAY=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_MARK_WAIT": func(t *testing.T) {
		const shortWait = 250 * time.Millisecond
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_MARK_WAIT": shortWait.String(),
		})
		if boot.MarkWait != shortWait {
			t.Errorf("DISPATCH_TEST_MARK_WAIT: MarkWait = %v, want %v", boot.MarkWait, shortWait)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_MARK_WAIT": invalid},
				fmt.Sprintf("DISPATCH_TEST_MARK_WAIT=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_UNRECORDED_MARK_TTL": func(t *testing.T) {
		const shortTTL = 4 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_UNRECORDED_MARK_TTL": shortTTL.String(),
		})
		if boot.UnrecordedMarkTTL != shortTTL {
			t.Errorf("DISPATCH_TEST_UNRECORDED_MARK_TTL: UnrecordedMarkTTL = %v, want %v", boot.UnrecordedMarkTTL, shortTTL)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_UNRECORDED_MARK_TTL": invalid},
				fmt.Sprintf("DISPATCH_TEST_UNRECORDED_MARK_TTL=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_ROUTE_ROSTER_TTL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.RouteRosterTTL != 0 {
			t.Errorf("DISPATCH_TEST_ROUTE_ROSTER_TTL unset: RouteRosterTTL = %v, want 0 (the server's own five seconds)", boot.RouteRosterTTL)
		}
		const longTTL = time.Minute
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_ROUTE_ROSTER_TTL": longTTL.String(),
		})
		if boot.RouteRosterTTL != longTTL {
			t.Errorf("DISPATCH_TEST_ROUTE_ROSTER_TTL: RouteRosterTTL = %v, want %v", boot.RouteRosterTTL, longTTL)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.RouteRosterTTL != longTTL {
			t.Errorf("DISPATCH_TEST_ROUTE_ROSTER_TTL: the router is handed RouteRosterTTL = %v, want %v", options.RouteRosterTTL, longTTL)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_ROUTE_ROSTER_TTL": invalid},
				fmt.Sprintf("DISPATCH_TEST_ROUTE_ROSTER_TTL=%q (expected a positive Go duration)", invalid))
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
	"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.ListenerTakeoverWindow != 0 {
			t.Errorf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW unset: ListenerTakeoverWindow = %v, want 0 (the server's own twelve seconds)", boot.ListenerTakeoverWindow)
		}
		const shortWindow = time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": shortWindow.String(),
		})
		if boot.ListenerTakeoverWindow != shortWindow {
			t.Errorf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW: ListenerTakeoverWindow = %v, want %v", boot.ListenerTakeoverWindow, shortWindow)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.ListenerTakeoverWindow != shortWindow {
			t.Errorf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW: the router is handed ListenerTakeoverWindow = %v, want %v", options.ListenerTakeoverWindow, shortWindow)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": invalid},
				fmt.Sprintf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_DEFINE_BOUND": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.DefineBound != 0 {
			t.Errorf("DISPATCH_TEST_DEFINE_BOUND unset: DefineBound = %v, want 0 (the server's own 150 seconds)", boot.DefineBound)
		}
		const shortBound = 10 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_DEFINE_BOUND": shortBound.String(),
		})
		if boot.DefineBound != shortBound {
			t.Errorf("DISPATCH_TEST_DEFINE_BOUND: DefineBound = %v, want %v", boot.DefineBound, shortBound)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.DefineBound != shortBound {
			t.Errorf("DISPATCH_TEST_DEFINE_BOUND: the router is handed DefineBound = %v, want %v", options.DefineBound, shortBound)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_DEFINE_BOUND": "150s"}); boot.DefineBound != 150*time.Second {
			t.Errorf("DISPATCH_TEST_DEFINE_BOUND=150s: DefineBound = %v, want 2m30s", boot.DefineBound)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_DEFINE_BOUND": "150.001s"},
			`DISPATCH_TEST_DEFINE_BOUND="150.001s" (expected at most 2m30s`)
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_DEFINE_BOUND": invalid},
				fmt.Sprintf("DISPATCH_TEST_DEFINE_BOUND=%q (expected a positive Go duration)", invalid))
		}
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
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_GOING_FROZEN_SEARCH": held})
		if boot.GoingFrozenSearch == nil {
			t.Fatal("DISPATCH_TEST_GOING_FROZEN_SEARCH set: GoingFrozenSearch is nil")
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.GoingFrozenSearch != boot.GoingFrozenSearch {
			t.Error("DISPATCH_TEST_GOING_FROZEN_SEARCH: the router is not handed the frozen search")
		}
		refusedWith(t, map[string]string{
			"DISPATCH_TEST_GOING_FROZEN_SEARCH": frozenFile(`{"results":[],"took_ms":900,"degraded":"meaning_timeout"}`)},
			"read 1 is degraded (meaning_timeout)")
		refusedWith(t, map[string]string{
			"DISPATCH_TEST_GOING_FROZEN_SEARCH": filepath.Join(t.TempDir(), "absent.jsonl")}, "no such file")
	},
	"DISPATCH_TEST_HORIZON_STALL_AFTER": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.HorizonStallAfter != 0 {
			t.Errorf("DISPATCH_TEST_HORIZON_STALL_AFTER unset: HorizonStallAfter = %v, want 0 (the horizon's own horizonStallAfter, five seconds)", boot.HorizonStallAfter)
		}
		const quick = 250 * time.Millisecond
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HORIZON_STALL_AFTER": quick.String(),
		})
		if boot.HorizonStallAfter != quick {
			t.Errorf("DISPATCH_TEST_HORIZON_STALL_AFTER: HorizonStallAfter = %v, want %v", boot.HorizonStallAfter, quick)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.HorizonStallAfter != quick {
			t.Errorf("DISPATCH_TEST_HORIZON_STALL_AFTER: the router is handed HorizonStallAfter = %v, want %v", options.HorizonStallAfter, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HORIZON_STALL_AFTER": invalid},
				fmt.Sprintf("DISPATCH_TEST_HORIZON_STALL_AFTER=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_HORIZON_WARN_EVERY": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.HorizonWarnEvery != 0 {
			t.Errorf("DISPATCH_TEST_HORIZON_WARN_EVERY unset: HorizonWarnEvery = %v, want 0 (the horizon's own horizonWarnEvery, thirty seconds)", boot.HorizonWarnEvery)
		}
		const quick = 250 * time.Millisecond
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HORIZON_WARN_EVERY": quick.String(),
		})
		if boot.HorizonWarnEvery != quick {
			t.Errorf("DISPATCH_TEST_HORIZON_WARN_EVERY: HorizonWarnEvery = %v, want %v", boot.HorizonWarnEvery, quick)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.HorizonWarnEvery != quick {
			t.Errorf("DISPATCH_TEST_HORIZON_WARN_EVERY: the router is handed HorizonWarnEvery = %v, want %v", options.HorizonWarnEvery, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HORIZON_WARN_EVERY": invalid},
				fmt.Sprintf("DISPATCH_TEST_HORIZON_WARN_EVERY=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_EDIT_NOTICE_QUIET": func(t *testing.T) {
		const shortQuiet = 3 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_EDIT_NOTICE_QUIET": shortQuiet.String(),
		})
		if boot.EditNoticeQuiet != shortQuiet {
			t.Errorf("DISPATCH_TEST_EDIT_NOTICE_QUIET: EditNoticeQuiet = %v, want %v", boot.EditNoticeQuiet, shortQuiet)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_EDIT_NOTICE_QUIET": invalid},
				fmt.Sprintf("DISPATCH_TEST_EDIT_NOTICE_QUIET=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_RECONCILE_AT_START": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_RECONCILE_AT_START": "1"}); !boot.ReconcileAtStart {
			t.Error("DISPATCH_TEST_RECONCILE_AT_START=1: ReconcileAtStart false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_RECONCILE_AT_START": "true"}); boot.ReconcileAtStart {
			t.Error("DISPATCH_TEST_RECONCILE_AT_START=true: ReconcileAtStart true, want only 1 to set it")
		}
	},
	"DISPATCH_TEST_HOLD_DECISIONS_STEP": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOLD_DECISIONS_STEP": "1"}); !boot.HoldDecisionsStep {
			t.Error("DISPATCH_TEST_HOLD_DECISIONS_STEP=1: HoldDecisionsStep false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOLD_DECISIONS_STEP": "true"}); boot.HoldDecisionsStep {
			t.Error("DISPATCH_TEST_HOLD_DECISIONS_STEP=true: HoldDecisionsStep true, want only 1 to set it")
		}
	},
	"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.ArchitectureImportAtStart {
			t.Error("DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START unset: ArchitectureImportAtStart true")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "1"}); !boot.ArchitectureImportAtStart {
			t.Error("DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START=1: ArchitectureImportAtStart false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "true"}); boot.ArchitectureImportAtStart {
			t.Error("DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START=true: ArchitectureImportAtStart true, want only 1 to set it")
		}
	},
	"DISPATCH_TEST_MERGE_BOT_FAST": func(t *testing.T) {
		const name = "DISPATCH_TEST_MERGE_BOT_FAST"
		if boot := resolveWith(t, map[string]string{}); boot.MergeBotFast {
			t.Errorf("%s unset: MergeBotFast true", name)
		}
		if boot := resolveWith(t, map[string]string{name: "1"}); !boot.MergeBotFast {
			t.Errorf("%s=1: MergeBotFast false", name)
		}
		if boot := resolveWith(t, map[string]string{name: "true"}); boot.MergeBotFast {
			t.Errorf("%s=true: MergeBotFast true, want only 1 to set it", name)
		}
		// Its reader, the bot's pauses under the setting, is every whole-process merge bot proof
		// (startMergeBotRuntime).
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

		// The router's listener client ends GET /api/v1/agents's read of the listener at the
		// setting's moment: a moment already past ends the call before it goes out, where the
		// call's window lets the same read reach the listener.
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
			"DISPATCH_TEST_REDELIVERY_INTERVAL": quick.String(),
		})
		if boot.RedeliveryInterval != quick {
			t.Errorf("DISPATCH_TEST_REDELIVERY_INTERVAL: RedeliveryInterval = %v, want %v", boot.RedeliveryInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_REDELIVERY_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_REDELIVERY_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.DeliveryReconcileInterval != 0 {
			t.Errorf("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL unset: DeliveryReconcileInterval = %v, want 0 (delivery.ReconcileInterval's five minutes)", boot.DeliveryReconcileInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": quick.String(),
		})
		if boot.DeliveryReconcileInterval != quick {
			t.Errorf("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL: DeliveryReconcileInterval = %v, want %v", boot.DeliveryReconcileInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=%q (expected a positive Go duration)", invalid))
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
	"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.MaintenanceSweepInterval != 0 {
			t.Errorf("DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL unset: MaintenanceSweepInterval = %v, want 0 (api.MaintenanceSweepInterval's minute)", boot.MaintenanceSweepInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": quick.String(),
		})
		if boot.MaintenanceSweepInterval != quick {
			t.Errorf("DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL: MaintenanceSweepInterval = %v, want %v", boot.MaintenanceSweepInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_PROCESS_HEARTBEAT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.ProcessHeartbeat != 0 {
			t.Errorf("DISPATCH_TEST_PROCESS_HEARTBEAT unset: ProcessHeartbeat = %v, want 0 (processes.HeartbeatInterval's five seconds)", boot.ProcessHeartbeat)
		}
		const quick = 500 * time.Millisecond
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_PROCESS_HEARTBEAT": quick.String(),
		})
		if boot.ProcessHeartbeat != quick {
			t.Errorf("DISPATCH_TEST_PROCESS_HEARTBEAT: ProcessHeartbeat = %v, want %v", boot.ProcessHeartbeat, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_PROCESS_HEARTBEAT": invalid},
				fmt.Sprintf("DISPATCH_TEST_PROCESS_HEARTBEAT=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.SearchFillReadTimeout != 0 {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT unset: SearchFillReadTimeout = %v, want 0 (searchFillBounds' client deadline, four seconds past the statement timeout)", boot.SearchFillReadTimeout)
		}
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": stagedPastTheRun.String(),
		})
		if boot.SearchFillReadTimeout != stagedPastTheRun {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT: SearchFillReadTimeout = %v, want %v", boot.SearchFillReadTimeout, stagedPastTheRun)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		// The floor: a deadline that is not past the statement timeout the lock timeout gives
		// (searchFillBounds) would end a read before Postgres's own timeouts could.
		refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "6s"},
			`DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT="6s" (expected longer than 6s`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "1.5s"},
			`DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT="1.5s" (expected longer than 1.5s`)
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "2s"}); boot.SearchFillReadTimeout != 2*time.Second {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=2s past a 1.5s statement timeout: SearchFillReadTimeout = %v, want 2s", boot.SearchFillReadTimeout)
		}
	},
	"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CoverageFillTimeout != 0 {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT unset: CoverageFillTimeout = %v, want 0 (embedqueue's own)", boot.CoverageFillTimeout)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": "1s"})
		if boot.CoverageFillTimeout != time.Second {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT: CoverageFillTimeout = %v, want 1s", boot.CoverageFillTimeout)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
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
				boot := resolveWith(t, map[string]string{name: want.String()})
				if boot.CoverageFillBackoff != want {
					t.Errorf("%s: CoverageFillBackoff = %v, want %v", name, boot.CoverageFillBackoff, want)
				}
			})
		}
		t.Run("above_maximum", func(t *testing.T) {
			refusedWith(t, map[string]string{name: "11s"},
				name+`="11s" (expected at most 10s`)
		})
		t.Run("nonpositive", func(t *testing.T) {
			for _, invalid := range []string{"0s", "-1s"} {
				refusedWith(t, map[string]string{name: invalid},
					fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
			}
		})
	},
	"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CoverageStatementTimeout != 0 {
			t.Errorf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT unset: CoverageStatementTimeout = %v, want 0 (embedqueue's 10 s)", boot.CoverageStatementTimeout)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": "200ms"})
		if boot.CoverageStatementTimeout != 200*time.Millisecond {
			t.Errorf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT: CoverageStatementTimeout = %v, want 200ms", boot.CoverageStatementTimeout)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
	},
	"DISPATCH_TEST_COVERAGE_FILL_FAILURES": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CoverageFillFailures != 0 {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_FAILURES unset: CoverageFillFailures = %d, want 0", boot.CoverageFillFailures)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_FILL_FAILURES": "2"})
		if boot.CoverageFillFailures != 2 {
			t.Errorf("DISPATCH_TEST_COVERAGE_FILL_FAILURES: CoverageFillFailures = %d, want 2", boot.CoverageFillFailures)
		}
		for _, invalid := range []string{"two", "-1", "0", "1.5"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_FILL_FAILURES": invalid},
				fmt.Sprintf("DISPATCH_TEST_COVERAGE_FILL_FAILURES=%q (expected a positive integer)", invalid))
		}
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
			"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": quick.String(),
		})
		if got, want := searchFillBounds(boot.SearchFillLockTimeout), (searchFillReadBounds{lock: quick, statement: quick + time.Second, client: quick + 5*time.Second}); got != want {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=%s: the reads' bounds are %+v, want %+v", quick, got, want)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		// The floor: a millisecond is taken, and anything shorter would reach Postgres as 0ms,
		// no lock timeout at all.
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "1ms"}); boot.SearchFillLockTimeout != time.Millisecond {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=1ms: SearchFillLockTimeout = %v, want 1ms", boot.SearchFillLockTimeout)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "999us"},
			`DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT="999us" (expected at least 1ms`)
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
	"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY": func(t *testing.T) {
		const name = "DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY"
		if boot := resolveWith(t, nil); boot.SearchFillStandbyRetry != 0 {
			t.Errorf("%s unset: SearchFillStandbyRetry = %v, want 0 (the default interval)", name, boot.SearchFillStandbyRetry)
		}
		for _, want := range []time.Duration{500 * time.Millisecond, 10 * time.Second} {
			if boot := resolveWith(t, map[string]string{name: want.String()}); boot.SearchFillStandbyRetry != want {
				t.Errorf("%s=%s: SearchFillStandbyRetry = %v, want %v", name, want, boot.SearchFillStandbyRetry, want)
			}
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "11s"},
			name+`="11s" (expected at most 10s`)
	},
	"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND": func(t *testing.T) {
		const name = "DISPATCH_TEST_SEARCH_INDEX_BACKGROUND"
		if boot := resolveWith(t, map[string]string{name: "1"}); !boot.SearchIndexBackground {
			t.Errorf("%s=1: SearchIndexBackground false", name)
		}
		if boot := resolveWith(t, map[string]string{name: "true"}); boot.SearchIndexBackground {
			t.Errorf("%s=true: SearchIndexBackground true, want only 1 to set it", name)
		}
		if boot := resolveWith(t, nil); boot.SearchIndexBackground {
			t.Errorf("%s unset: SearchIndexBackground true", name)
		}
		// Its reader, a boot that leaves the search indexes to the background task, is
		// TestABootOnALargeSearchTableBuildsTheSearchIndexesWhileItServes.
	},
	"DISPATCH_TEST_SEARCH_INDEX_RETRY": func(t *testing.T) {
		const name = "DISPATCH_TEST_SEARCH_INDEX_RETRY"
		if boot := resolveWith(t, nil); boot.SearchIndexRetry != 0 {
			t.Errorf("%s unset: SearchIndexRetry = %v, want 0 (api.SearchIndexBuildRetry)", name, boot.SearchIndexRetry)
		}
		for _, want := range []time.Duration{200 * time.Millisecond, time.Minute} {
			if boot := resolveWith(t, map[string]string{name: want.String()}); boot.SearchIndexRetry != want {
				t.Errorf("%s=%s: SearchIndexRetry = %v, want %v", name, want, boot.SearchIndexRetry, want)
			}
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "61s"},
			name+`="61s" (expected at most 1m0s`)
	},
	"DISPATCH_TEST_HTTP_DRAIN": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.HTTPDrain != 0 {
			t.Errorf("DISPATCH_TEST_HTTP_DRAIN unset: HTTPDrain = %v, want 0 (httpDrainBeforeDocuments' eleven seconds)", boot.HTTPDrain)
		}
		const quick = 2 * time.Second
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HTTP_DRAIN": quick.String()}); boot.HTTPDrain != quick {
			t.Errorf("DISPATCH_TEST_HTTP_DRAIN: HTTPDrain = %v, want %v", boot.HTTPDrain, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HTTP_DRAIN": invalid},
				fmt.Sprintf("DISPATCH_TEST_HTTP_DRAIN=%q (expected a positive Go duration)", invalid))
		}
		// The ceiling: a deployment's drain is allowed, but a longer drain would let the
		// document service's budget run past the serving exit deadline.
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HTTP_DRAIN": "11s"}); boot.HTTPDrain != 11*time.Second {
			t.Errorf("DISPATCH_TEST_HTTP_DRAIN=11s: HTTPDrain = %v, want 11s", boot.HTTPDrain)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HTTP_DRAIN": "11.001s"},
			`DISPATCH_TEST_HTTP_DRAIN="11.001s" (expected at most 11s`)
	},
	"DISPATCH_TEST_POOL_BUDGET": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.PoolBudget != 0 {
			t.Errorf("DISPATCH_TEST_POOL_BUDGET unset: PoolBudget = %d, want 0 (production's pool sizes)", boot.PoolBudget)
		}
		least := store.MinBudget()
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_POOL_BUDGET": " " + strconv.Itoa(least) + " "}); boot.PoolBudget != least {
			t.Errorf("DISPATCH_TEST_POOL_BUDGET=%d: PoolBudget = %d", least, boot.PoolBudget)
		}
		for _, invalid := range []string{"x", "-19", "19.5", "+19", strconv.Itoa(least - 1)} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_POOL_BUDGET": invalid},
				fmt.Sprintf("DISPATCH_TEST_POOL_BUDGET=%q (expected a whole number of connections, at least store.MinBudget's %d)", invalid, least))
		}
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
				"DISPATCH_TEST_POOL_BUDGET": value, "DATABASE_URL": databaseURL,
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
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_POOL_IDLE": " 15s "}); boot.PoolIdle != idle15s {
			t.Errorf("DISPATCH_TEST_POOL_IDLE=15s: PoolIdle = %v, want %v", boot.PoolIdle, idle15s)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_POOL_IDLE": invalid},
				fmt.Sprintf("DISPATCH_TEST_POOL_IDLE=%q (expected a positive Go duration)", invalid))
		}

		// Its reader: omitted preserves the URL's nondefault idle settings; set alone keeps
		// production's pool sizes and sets MaxConnIdleTime and HealthCheckPeriod=max(idle/5,1s)
		// on the shared pool and copied separate pools; set alongside DISPATCH_TEST_POOL_BUDGET
		// applies both independently.
		database := storetest.Open(t)
		databaseURL := databaseURLOf(t, database) + "&pool_max_conn_idle_time=7m&pool_health_check_period=13s"
		ctx := testwait.Context(t)

		omitted, err := openServerStore(ctx, resolveWith(t, map[string]string{
			"DATABASE_URL": databaseURL,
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
			"DISPATCH_TEST_POOL_IDLE": "15s", "DATABASE_URL": databaseURL,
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
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": quick.String()}); boot.ShutdownProbe != quick ||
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
			refusedWith(t, map[string]string{"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		// The ceiling: the store's own bound is taken, and anything longer would name a probe
		// the store cuts to its two seconds (store.HealthProbeTimeout).
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": "2s"}); boot.ShutdownProbe != 2*time.Second {
			t.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=2s: ShutdownProbe = %v, want 2s", boot.ShutdownProbe)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": "2.001s"},
			`DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT="2.001s" (expected at most 2s`)
	},
	"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.SearchFillReleaseTimeout != 0 {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT unset: SearchFillReleaseTimeout = %v, want 0 (the fill's hold renewal interval, five seconds)", boot.SearchFillReleaseTimeout)
		}
		const quick = 90 * time.Millisecond
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": quick.String()}); boot.SearchFillReleaseTimeout != quick {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT: SearchFillReleaseTimeout = %v, want %v", boot.SearchFillReleaseTimeout, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": invalid},
				fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=%q (expected a positive Go duration)", invalid))
		}
		// The ceiling: the hold's renewal interval is taken, and anything longer would name a
		// release the fill cuts to that interval (textversions.MaxReleaseTimeout).
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": "5s"}); boot.SearchFillReleaseTimeout != 5*time.Second {
			t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=5s: SearchFillReleaseTimeout = %v, want 5s", boot.SearchFillReleaseTimeout)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": "5.001s"},
			`DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT="5.001s" (expected at most 5s`)
	},
	"DISPATCH_TEST_RATE_READING_BEFORE_RESET": func(t *testing.T) {
		const name = "DISPATCH_TEST_RATE_READING_BEFORE_RESET"
		if boot := resolveWith(t, nil); boot.RateReadingBeforeReset != 0 {
			t.Errorf("%s unset: RateReadingBeforeReset = %v, want 0 (the default lead)", name, boot.RateReadingBeforeReset)
		}
		if boot := resolveWith(t, map[string]string{name: "60s"}); boot.RateReadingBeforeReset != time.Minute {
			t.Errorf("%s=60s: RateReadingBeforeReset = %v, want 60s", name, boot.RateReadingBeforeReset)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "61s"},
			name+`="61s" (expected at most 1m0s`)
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
				if boot := resolveWith(t, map[string]string{name: want.String()}); boot.OIDCDiscoveryRetry != want {
					t.Errorf("%s=%s: OIDCDiscoveryRetry = %v, want %v", name, want, boot.OIDCDiscoveryRetry, want)
				}
			}
		})
		t.Run("rejects above bound", func(t *testing.T) {
			refusedWith(t, map[string]string{name: "2s"},
				name+`="2s" (expected at most 1s,`)
		})
		t.Run("rejects invalid", func(t *testing.T) {
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{name: invalid},
					fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
			}
		})
	},
	"DISPATCH_TEST_ROSTER_UNCACHED": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_ROSTER_UNCACHED": "1"}); !boot.ListenerRosterUncached {
			t.Error("DISPATCH_TEST_ROSTER_UNCACHED=1: ListenerRosterUncached false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_ROSTER_UNCACHED": "true"}); boot.ListenerRosterUncached {
			t.Error("DISPATCH_TEST_ROSTER_UNCACHED=true: ListenerRosterUncached true, want only 1 to set it")
		}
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
			"DISPATCH_TEST_EMBEDDER_OFF": "1",
		})); !boot.EmbedderOff {
			t.Error("DISPATCH_TEST_EMBEDDER_OFF=1: EmbedderOff false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_EMBEDDER_OFF": "true"}); boot.EmbedderOff {
			t.Error("DISPATCH_TEST_EMBEDDER_OFF=true: EmbedderOff true, want only 1 to set it")
		}
		if boot := resolveWith(t, map[string]string{}); boot.EmbedderOff {
			t.Error("unset: EmbedderOff true")
		}
	},
	"DISPATCH_TEST_CREATE_STAGED": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_CREATE_STAGED": "1"}); !boot.CreateStaged {
			t.Error("DISPATCH_TEST_CREATE_STAGED=1: CreateStaged false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_CREATE_STAGED": "true"}); boot.CreateStaged {
			t.Error("DISPATCH_TEST_CREATE_STAGED=true: CreateStaged true, want only 1 to set it")
		}
		if boot := resolveWith(t, map[string]string{}); boot.CreateStaged {
			t.Error("unset: CreateStaged true")
		}
		// Its reader, a process that takes the documents putting the elements its manifest stages
		// into a document that holds none, is TestAProcessCreatesAStagedElementOnlyWhenTold,
		// whose two process boots run beside the package's other tests.
	},
	"DISPATCH_TEST_RUM_INTAKE_ORIGIN": rumTestOriginReachesOnlyTheForward,
})

// rumTestOriginReachesOnlyTheForward is DISPATCH_TEST_RUM_INTAKE_ORIGIN's case: dispatchd-test
// sends a local fixture's RUM batches to a loopback capture, behind the same fences as before, and
// the browser never sees that origin. The production build refuses the setting by name
// (TestTheProductionBuildRefusesEachTestSetting).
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

// dispatchd-test's own rows of the settings table (testSettingRows, the group it declares last), the
// names the production build refuses (testSettingNames) and the settings written out for the tests
// (dispatchdTestSettingNames) are one list, in one order: the production build refuses exactly what
// dispatchd-test takes. A name that one list lacks fails naming it, and a list in another order
// fails too. The table ends with those rows, so `dispatchd-test settings` prints them after the
// rows every build reads, and no other row of it is a DISPATCH_TEST_ setting: one added to another
// group would be taken by the production build too, and refused by nothing.
func TestTheTestSettingRowsAreTheRefusedNames(t *testing.T) {
	t.Parallel()
	var rows []string
	for _, row := range testSettingRows {
		rows = append(rows, row.Name)
	}
	want := dispatchdTestSettingNames
	for _, mismatch := range nameMismatches("the testhooks rows", rows, "testSettingNames", testSettingNames) {
		t.Error(mismatch)
	}
	for _, mismatch := range nameMismatches("testSettingNames", testSettingNames, "dispatchdTestSettingNames", want) {
		t.Error(mismatch)
	}
	if !slices.Equal(rows, want) {
		t.Errorf("the testhooks rows are %q, want them in dispatchdTestSettingNames' order, %q", rows, want)
	}
	if !slices.Equal(testSettingNames, want) {
		t.Errorf("testSettingNames is %q, want it in dispatchdTestSettingNames' order, %q", testSettingNames, want)
	}
	table := settings()
	if len(table) < len(rows) {
		t.Fatalf("the settings table holds %d rows, fewer than dispatchd-test's own %d", len(table), len(rows))
	}
	var tail []string
	for _, row := range table[len(table)-len(rows):] {
		tail = append(tail, row.Name)
	}
	if !slices.Equal(tail, want) {
		t.Errorf("the settings table ends with %q, want dispatchd-test's rows in dispatchdTestSettingNames' order, %q", tail, want)
	}
	for _, row := range table[:len(table)-len(rows)] {
		if strings.HasPrefix(row.Name, "DISPATCH_TEST_") {
			t.Errorf("the settings table holds %s outside dispatchd-test's rows (testSettingRows), so the production build takes it", row.Name)
		}
	}
}

// nameMismatches names each name of a that b does not hold, and each name of b that a does not
// hold, under the lists' own names, so two lists that lose one name and gain another fail naming
// both.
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

// The document service main builds carries its test hooks switched on in dispatchd-test, whatever
// the settings say (documentDeps, documentTestHooks): set or not, the old switch changes nothing.
func TestDocumentDepsTurnTheDocumentTestHooksOn(t *testing.T) {
	t.Parallel()
	for _, overrides := range []map[string]string{{}, {"DISPATCH_TEST_HOOKS": "1"}, {"DISPATCH_TEST_HOOKS": "0"}} {
		if got := documentDeps(resolveWith(t, overrides), "", docs.Deps{}).TestHooks; !got.Enabled {
			t.Errorf("%v: docs.Deps.TestHooks = %+v, want the document test hooks on in dispatchd-test", overrides, got)
		}
	}
}

// requireDocumentCap fails unless the cap capOf reads off documents (docs.Service.RoomCapsForTest)
// is want, where name is set to value (documentCapReachesTheService). The production build's twin
// reads nothing.
func requireDocumentCap(t *testing.T, documents *docs.Service, capOf func(rooms, connections int) int, name, value string, want int) {
	t.Helper()
	if got := capOf(documents.RoomCapsForTest()); got != want {
		t.Errorf("%s=%q: the document service's cap is %d, want %d", name, value, got, want)
	}
}
