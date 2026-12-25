package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// TestTheDeliveryReconcileReadsTheEventStoreWhereDispatchHasAReadLogin builds the delivery reconcile
// as startDelivery builds it (startupState.newDeliveryReconcile), from boot settings and the app
// context they give. With DISPATCH_CLICKHOUSE_READ_USER beside DISPATCH_CLICKHOUSE_URL it wants the
// reconcile's event store to be the reader the router was handed (api.Deps.Telemetry), so the
// missing-run check reads the store; with the URL and no read user, or with no ClickHouse, it wants
// none, and the check says UNKNOWN. Control: the first row's router holds a reader, so a reconcile
// built without ReadEventStore fails it.
func TestTheDeliveryReconcileReadsTheEventStoreWhereDispatchHasAReadLogin(t *testing.T) {
	database := storetest.Open(t)
	for _, row := range []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"a read login beside the URL", withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_READ_USER": "legion_dispatch"}), true},
		{"the URL and no read login", withClickHouse(nil), false},
		{"no ClickHouse", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot := resolveWith(t, row.env)
			appCtx, err := appContextFor(t, boot, routes.AppContextOptions{Store: database, Lifetime: t.Context()})
			if err != nil {
				t.Fatalf("build the app context: %v", err)
			}
			reader := appCtx.APIDeps().Telemetry
			if row.want != (reader != nil) {
				t.Fatalf("control: the router's reader = %v, want one: %t", reader, row.want)
			}
			state := &startupState{boot: boot, database: database, appCtx: appCtx, met: metrics.New()}
			got := state.newDeliveryReconcile().EventStore()
			switch {
			case row.want && got != delivery.CIRunStore(reader):
				t.Errorf("the delivery reconcile reads the event store through %v, want the router's reader %v", got, reader)
			case !row.want && got != nil:
				t.Errorf("the delivery reconcile reads the event store through %v, want none", got)
			}
		})
	}
}
