package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestAPersonsBacklogMoveOfAChildDeliveredAgainHoldsItOnce delivers a person's backlog move of a child whose
// implementer is in a turn, then delivers the same move again, under its own event id and under another: the first
// delivery holds the child and queues the end of its sessions, its claim release, its suspension and the architect's
// notice, and the repeats queue none of them again and leave the stop as the first move recorded it.
func TestAPersonsBacklogMoveOfAChildDeliveredAgainHoldsItOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Parent: &parent, Title: "Child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, root)
	putOutboxIssue(t, pool, records, child)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", child.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Tree, Issue: child.Key, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-impl"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start the implementer's turn: %v", err)
	}
	moved := intake.DispatchIssue{Key: child.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "backlog", Title: child.Title, Parent: parent, Rank: "U",
		PersonActor: "smoke", StatusChanged: true}
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	deliver := func(id string) {
		t.Helper()
		if _, err := intake.ApplyFact(ctx, pool, "dispatch", id, moved, engine); err != nil {
			t.Fatalf("deliver %s: %v", id, err)
		}
	}

	deliver("ev-backlog")
	stop := issueStopOf(t, pool, child.Key)
	rows := holdRowsOf(t, pool)
	if ends := superviseRowsNamed(t, pool, child.Key, "end_session", claim.RoleImplementer); stop.by != child.Key || len(ends) != 1 {
		t.Fatalf("the backlog move recorded the stop %+v and the implementer's end rows %+v, want %s stopped by its own move and one end row", stop, ends, child.Key)
	}

	deliver("ev-backlog")
	deliver("ev-backlog-replayed")

	if got := holdRowsOf(t, pool); !slices.Equal(got, rows) {
		t.Errorf("the backlog move delivered again queued outbox rows past the first move's:\n%s\nwant only the first move's:\n%s", strings.Join(got, "\n"), strings.Join(rows, "\n"))
	}
	if got := issueStopOf(t, pool, child.Key); got != stop {
		t.Errorf("the stop after the repeats is %+v, want the first move's %+v", got, stop)
	}
}

func holdRowsOf(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, issue, kind, payload::text, next_at from outbox order by id`)
	if err != nil {
		t.Fatalf("read the outbox rows: %v", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var id int64
		var issue, kind, payload string
		var next time.Time
		err := row.Scan(&id, &issue, &kind, &payload, &next)
		return fmt.Sprintf("%d %s %s %s at %s", id, issue, kind, payload, next.UTC().Format(time.RFC3339Nano)), err
	})
	if err != nil {
		t.Fatalf("read the outbox rows: %v", err)
	}
	return found
}
