package main

import (
	"context"
	"maps"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// Control: a start that does not ask for an address begins the job in the first row.
func TestAWorkerStartsTheEventStoresJobOnlyWithAStoreAddress(t *testing.T) {
	t.Parallel()
	stopped, stop := context.WithCancel(t.Context())
	stop()
	for _, tc := range []struct {
		name, url string
		want      []string
	}{
		{"no address", "", nil},
		{"an address", "http://clickhouse.example.test", []string{jobs[jobEventStoreMigrations].name}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := &startupState{
				ctx: stopped, runner: jobRunner{roles: workerRole}, database: &store.Store{},
				boot: bootConfig{ClickHouse: telemetry.Config{URL: tc.url}},
			}
			state.startEventStoreMigrations()
			if !slices.Equal(state.runner.started, tc.want) {
				t.Fatalf("the worker started %q, want %q", state.runner.started, tc.want)
			}
		})
	}
}

func TestAPIOnlyBootWithTheReadLoginAloneServesAndDoesNoSchemaWork(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	clickHouse := releaseNetworkRecorder(t, &calls, false)
	process := startDispatchProcessWith(t, storetest.Open(t).Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_ROLES":                    "api",
		"DISPATCH_CLICKHOUSE_URL":           clickHouse.URL,
		"DISPATCH_CLICKHOUSE_READ_USER":     "dispatch_reader",
		"DISPATCH_CLICKHOUSE_READ_PASSWORD": "<example-read-password>",
	}})
	process.waitHealthy(t)
	process.createProject(t, uniqueProjectKey(t, "READ"), "Event-store reads")
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
	if n := calls.Load(); n != 0 {
		t.Errorf("an API-only process made %d ClickHouse connections from its boot to its exit, want none", n)
	}
}

func TestMigrateAcceptsRoleScopedClickHouseSettingsWithoutCallingTheStore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var calls atomic.Int64
	clickHouse := releaseNetworkRecorder(t, &calls, false)
	for _, row := range []struct {
		name string
		env  map[string]string
	}{
		{"api", map[string]string{"DISPATCH_ROLES": "api", "DISPATCH_CLICKHOUSE_READ_USER": "dispatch_reader", "DISPATCH_CLICKHOUSE_READ_PASSWORD": "<example-read-password>"}},
		{"worker", map[string]string{"DISPATCH_ROLES": "worker", "DISPATCH_CLICKHOUSE_SCHEMA_USER": "legion_schema", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD": "<example-schema-password>"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := migrateEnv(t, database.Pool.Config().ConnString())
			maps.Copy(env, row.env)
			env["DISPATCH_CLICKHOUSE_URL"] = clickHouse.URL
			releaseResult(t, env, 0, "", "migrate")
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("migrate made %d ClickHouse connections, want none", n)
	}
}
