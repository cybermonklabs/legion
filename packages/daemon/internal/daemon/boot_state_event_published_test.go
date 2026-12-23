package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/logtest"
)

//nolint:paralleltest // it waits a fixed 30 s of real time for the boot event's outbox row to go (the deadline below), a span the load of tests running beside it could use up.
func TestABootOverALiveTreePublishesItsBootEventWithNoErrorLine(t *testing.T) {
	var logged logtest.Buffer
	_, d, _ := bootOverALiveTree(t, "acme/widgets", &workflowTokenRecorder{}, repositoriesGitHub(t), slog.New(slog.NewJSONHandler(&logged, nil)))
	pool, err := pgxpool.New(context.Background(), d.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(pool.Close)
	var (
		rows     int
		attempts int
		lastErr  string
	)
	deadline := time.Now().Add(30 * time.Second)
	for {
		err := pool.QueryRow(context.Background(), `select count(*), coalesce(max(attempts), 0), coalesce(max(last_error), '')
			from outbox where kind = 'state_boot' and issue = $1`, d.cfg.Project).Scan(&rows, &attempts, &lastErr)
		if err != nil {
			t.Fatalf("read the boot event's outbox row: %v", err)
		}
		if rows == 0 || attempts > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if rows != 0 {
		t.Fatalf("the boot event of %s was not published: its outbox row is still there after %d attempts, last error %q", d.cfg.Project, attempts, lastErr)
	}
	if failed := errorLines(logged.String()); len(failed) != 0 {
		t.Fatalf("ERROR lines = %q, want none once the boot event is published", failed)
	}
}
