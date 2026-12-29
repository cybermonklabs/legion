package daemon

import (
	"context"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestABootOverALiveTreePublishesItsBootEventWithNoErrorLine(t *testing.T) {
	t.Parallel()
	var logged syncBuffer
	_, d, _ := bootOverALiveTree(t, "acme/widgets", &workflowTokenRecorder{}, repositoriesGitHub(t), slog.New(slog.NewJSONHandler(&logged, nil)))
	pool, err := pgxpool.New(context.Background(), d.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(pool.Close)
	type bootRow struct {
		Rows, Attempts int
		LastError      string
	}
	row := testwait.Until(t, "the state lane to handle the boot event's outbox row", func() (bootRow, bool) {
		var read bootRow
		if err := pool.QueryRow(context.Background(), `select count(*), coalesce(max(attempts), 0), coalesce(max(last_error), '')
			from outbox where kind = 'state_boot' and issue = $1`, d.cfg.Project).Scan(&read.Rows, &read.Attempts, &read.LastError); err != nil {
			t.Fatalf("read the boot event's outbox row: %v", err)
		}
		return read, read.Rows == 0 || read.Attempts > 0
	})
	if row.Rows != 0 {
		t.Fatalf("the boot event of %s was not published: its outbox row is still there after %d attempts, last error %q", d.cfg.Project, row.Attempts, row.LastError)
	}
	if failed := errorLines(logged.String()); len(failed) != 0 {
		t.Fatalf("ERROR lines = %q, want none once the boot event is published", failed)
	}
}
