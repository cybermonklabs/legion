package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestARequestReadsTheCIReconcileHistoryFromTablesClosedToIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	live := seedServerProcess(t, database, 0)
	ended := endedCIPass(t, database, live, 6*time.Hour, "complete")
	abandoned := openCIPass(t, database, seedServerProcess(t, database, 2*time.Hour), 3*time.Minute)
	running := openCIPass(t, database, live, time.Minute)
	holdCIReconcileLease(t, database)
	seedExec(t, database, "let row security withhold the processes from requests", `alter table server_processes enable row level security`)
	requests, err := store.OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	if _, err := requests.Exec(ctx, `select from ci_reconcile_passes`); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("a request's own read of the passes: %v, want SQLSTATE %s", err, pgerrcode.InsufficientPrivilege)
	}
	var visible int
	if err := requests.QueryRow(ctx, `select count(*) from server_processes`).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("a request reads %d processes itself: %v, want none", visible, err)
	}
	want := []passRecord{{ID: running, State: ciPassRunning}, {ID: abandoned, State: ciPassAbandoned}, {ID: ended, State: "complete"}}
	for name, read := range map[string]func(context.Context) ([]passRecord, error){
		"the last day": func(ctx context.Context) ([]passRecord, error) { return recentCIPasses(ctx, requests, time.Hour) },
		"a given window": func(ctx context.Context) ([]passRecord, error) {
			return ciPassesWithin(ctx, requests, time.Hour, nil, nil)
		},
	} {
		passes, err := read(ctx)
		if err != nil || len(passes) != len(want) {
			t.Errorf("%s holds %d passes: %v, want %d", name, len(passes), err, len(want))
			continue
		}
		for i, pass := range passes {
			if pass.ID != want[i].ID || pass.State != want[i].State || (pass.Counts != nil) != (pass.ID == ended) {
				t.Errorf("%s holds pass %+v at place %d, want %d in state %s", name, pass, i, want[i].ID, want[i].State)
			}
		}
	}
}
