package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

type phaseRowsRecords struct {
	record.Store
	rows []record.PhaseRow
}

func (r phaseRowsRecords) Phases(context.Context, pgx.Tx, string) ([]record.PhaseRow, error) {
	return r.rows, nil
}

func TestAMissingPullRequestOfTheDefaultTaskIgnoresOtherImplementerRows(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "row-now-head")
	collector := &factCollector{}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{collector}, dispatchProject: "CAPTURE", log: quietLogger(),
		records: phaseRowsRecords{Store: record.NewStore(), rows: []record.PhaseRow{
			{Issue: "CAPTURE-1", Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, HandoffCommit: "step-1-head"},
			{Issue: "CAPTURE-1", Role: claim.RoleImplementer, StepTask: "default", StepPlace: 2, HandoffCommit: "row-now-head"},
			{Issue: "CAPTURE-1", Role: claim.RoleImplementer, HandoffCommit: "no-step-head"},
		}}}
	recorded, err := issueRecord(context.Background(), pool, record.NewStore(), "CAPTURE-1", "default")
	if err != nil {
		t.Fatal(err)
	}
	w.tellMissing(context.Background(), recorded, nil)
	if len(collector.facts) != 1 {
		t.Fatalf("the read applied %d facts, want one: %+v", len(collector.facts), collector.facts)
	}
	if missing, ok := collector.facts[0].(intake.PullRequestMissing); !ok || missing.HandoffCommit != "row-now-head" {
		t.Fatalf("the read applied %+v, want the default task's missing pull request told at its own step's commit", collector.facts[0])
	}
}

func TestAMissingPullRequestIsToldAtItsOwnTasksImplementerWhileAnotherTasksRowIsNewer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		read   func(w *workflowRuntime) error
		listed []string
	}{
		{"the read after b's completion", func(w *workflowRuntime) error {
			_, err := w.readIssuePullRequest(context.Background(), "CAPTURE-1", "b")
			return err
		}, []string{"acme:legion/CAPTURE-1.b"}},
		{"the start read", func(w *workflowRuntime) error {
			w.readIssuesAtStart(context.Background())
			return nil
		}, []string{"acme:legion/CAPTURE-1", "acme:legion/CAPTURE-1.b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			seedTasks(t, pool, []string{"a", "b"}, "")
			if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleImplementer, Claim: "implement-claim-a",
					StepTask: "a", StepPlace: 1})
			}); err != nil {
				t.Fatalf("seed the row of a's implementer's step above b's: %v", err)
			}
			if run := seedEntryRun(t, pool, "CAPTURE-1", claim.RoleImplementer, record.RunEntry{Entry: 1}, time.Time{}); run.Ref.Task().String() != "a" {
				t.Fatalf("the implementer's entry 1 was raised on %+v, want the run of a's step: the case's own premise", run.Ref)
			}
			server, listed := listingStandIn(t)
			w := readRuntime(pool, server.URL, quietLogger())

			err := tc.read(w)
			if got := listed(); err != nil || strings.Join(got, " ") != strings.Join(tc.listed, " ") {
				t.Fatalf("the read listed the open pull requests on %v, %v; want %v, no error", got, err, tc.listed)
			}
			reasons := noticeReasons(t, pool, "pull-request-missing")
			if len(reasons) != 1 || !strings.Contains(reasons[0], "legion/CAPTURE-1.b") || !strings.Contains(reasons[0], "handoff-b") {
				t.Fatalf("the read told pull-request-missing %q, want one naming b's branch legion/CAPTURE-1.b and b's handoff commit handoff-b", reasons)
			}
		})
	}
}
