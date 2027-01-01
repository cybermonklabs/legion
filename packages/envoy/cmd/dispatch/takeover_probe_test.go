//go:build testhooks

package main

import (
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTakeoverProbe kills the process with the publisher hold while an order of the project INFRA waits,
// three times, on the database that ORDER_DB names.
func TestTakeoverProbe(t *testing.T) {
	name := os.Getenv("ORDER_DB")
	if name == "" {
		t.Skip("ORDER_DB is unset")
	}
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) { config.ConnConfig.Database = name })
	began := time.Now()
	pair := newPairOn(t, database)
	pair.start(t, nil)
	holder := func(since time.Time) *dispatchProcess {
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			for _, one := range []*dispatchProcess{pair.a, pair.b} {
				for _, line := range one.outboxLines(t) {
					if line.message == tookHold && line.at.After(since) {
						return one
					}
				}
			}
		}
		t.Fatal("no process took the publisher hold")
		return nil
	}
	first := holder(began)
	for round := range 3 {
		second := pair.other(first)
		key, _ := second.createIssueIn(t, "INFRA", fmt.Sprintf("Takeover probe %d", round), "A spec")
		second.call(t, http.MethodPatch, "/api/v1/issues/"+key, `{"status":"in_progress"}`, http.StatusOK)
		time.Sleep(5 * time.Second)
		started := time.Now()
		second.call(t, http.MethodPatch, "/api/v1/issues/"+key, `{"status":"done"}`, http.StatusOK)
		closed := time.Since(started)
		killed := time.Now()
		first.kill(t)
		var waits int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from delivery_rank_order_wakes where project_key = 'INFRA'`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		late := -1.0
		for deadline := time.Now().Add(time.Minute); late < 0 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if err := database.Pool.QueryRow(t.Context(), `
				select coalesce((select extract(epoch from min(e.created_at) - i.closed_at)::float8 from events e
					where e.project_key = 'INFRA' and e.type = 'project.updated' and jsonb_typeof(e.payload->'rank_order') = 'object'
					  and e.created_at > i.closed_at and not (e.payload #> '{rank_order,keys}') ? i.key), -1)
				from issues i where i.key = $1`, key).Scan(&late); err != nil {
				t.Fatal(err)
			}
		}
		took := second.waitForOutboxLine(t, tookHold, killed)
		fmt.Printf("TAKEOVER %s round=%d close=%d ms rows waiting after the kill=%d hold after %.1f s event after %.1f s\n",
			name, round, closed.Milliseconds(), waits, took.at.Sub(killed).Seconds(), late)
		if first == pair.a {
			pair.a = pair.startProcess(t, nil)
			pair.a.waitHealthy(t)
		} else {
			pair.b = pair.startProcess(t, nil)
			pair.b.waitHealthy(t)
		}
		first = second
	}
}
