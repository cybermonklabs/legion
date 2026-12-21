package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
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
})
