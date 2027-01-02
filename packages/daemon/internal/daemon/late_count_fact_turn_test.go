package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestABootCountsStoredLateFinals(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	agent := r.token(issue, claim.RolePlanner)
	boundary := time.Now().UTC()
	count := record.LateCount{
		Project: r.cfg.Project,
		Issue:   issue,
		Record: record.StepRecord{ID: "0ff864dd-db8d-5414-a33b-b9edaf2d05bd", Task: "default", Step: 1,
			Kind: "step", Role: "planner", Agent: string(agent), Generation: 1},
		Spans:       []record.CountSpan{{Start: &shimwire.Totals{}}},
		Awaits:      []record.AwaitedEnd{{Span: 0, Generation: 1}},
		EndBoundary: boundary,
	}
	key := record.LaunchKey{Claim: agent, Generation: 1}
	final := record.LaunchRead{At: time.Now().UTC(), StableSince: boundary,
		Totals: shimwire.Totals{SetModel: "model", Counts: []shimwire.ModelCount{{Model: "model", Calls: 2}}}}
	if err := store.Transact(r.ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.KeepLateCount(ctx, tx, count); err != nil {
			return err
		}
		return records.KeepFinal(ctx, tx, key, final, "")
	}); err != nil {
		t.Fatalf("keep the interrupted count and final: %v", err)
	}
	r.boot()
	var pending int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from step_late_counts where id = $1`, count.Record.ID).Scan(&pending); err != nil {
		t.Fatalf("read the pending count after boot: %v", err)
	}
	if pending != 0 || !strings.Contains(r.logs.String(), workflow.LateCountLine) {
		t.Fatalf("after boot %d counts remain; want none and a counted-final log; log: %s", pending, r.logs.String())
	}
}
