package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const (
	ccdRoot    = "LEGION-208"
	ccdChild   = "LEGION-209"
	ccdSibling = "LEGION-210"
	ccdClosed  = "LEGION-211"
	ccdOpen    = "LEGION-212"
)

type ccdRig struct {
	pool    *store.Pool
	rt      *fake.Runtime
	sup     *supervisor
	runner  *outbox
	engine  *workflow.Engine
	tokens  map[string]claim.Token
	machine map[string]*supervise.Machine
}

func newCCDRig(t *testing.T) *ccdRig {
	t.Helper()
	ctx := context.Background()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	root, child, closed := ccdRoot, ccdChild, ccdClosed
	issue := func(key, status string, parent *string, at phase.Phase) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: ccdRoot,
			Project: "LEGION", Title: key, Parent: parent, Phase: at, Generation: 1, Status: status, DispatchStatus: status,
			Rank: key[len(key)-1:], LastDispatchSeq: 1}
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, seeded := range []record.Issue{
			issue(ccdRoot, "in_progress", nil, phase.Implementing),
			issue(ccdChild, "in_progress", &root, phase.Implementing),
			issue(ccdSibling, "in_progress", &root, phase.Implementing),
			issue(ccdClosed, record.DoneStatus, &child, phase.Done),
			issue(ccdOpen, "in_progress", &closed, phase.Implementing),
		} {
			if _, err := seedIssueAt(ctx, tx, records, seeded, seeded.Phase); err != nil {
				return err
			}
			parent := ""
			if seeded.Parent != nil {
				parent = *seeded.Parent
			}
			status := seeded.Status
			if seeded.Key == ccdChild {
				status = record.DoneStatus
			}
			if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: seeded.Key, Project: "LEGION", Seq: 1,
				Status: record.Carry(status), Parent: record.Carry(parent), Blockers: record.Carry[[]string](nil)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the tree: %v", err)
	}
	trees := outboxTreeStore(t, pool, ccdRoot)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = trees
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		quietLogger(), workflowtest.Core)
	r := &ccdRig{pool: pool, rt: rt, sup: sup, engine: engine, tokens: map[string]claim.Token{}, machine: map[string]*supervise.Machine{}}
	r.runner = &outbox{dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: trees, tokens: outboxTokens{},
		project: "legion", stateDir: t.TempDir(), notices: &outboxPublisher{}, now: time.Now, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + ccdOpen}, nil
		}}}
	for key, role := range map[string]claim.Role{ccdChild: claim.RoleImplementer, ccdSibling: claim.RoleImplementer,
		ccdClosed: claim.RoleTester, ccdOpen: claim.RoleImplementer} {
		r.tokens[key] = mustClaimToken(t, key, role)
		r.machine[key] = launchedClaimAs(t, sup, ccdRoot, key, role, "ses-"+key, r.tokens[key])
	}
	return r
}

func (r *ccdRig) cancel(t *testing.T) {
	t.Helper()
	applyFact(t, r.pool, "dispatch", "cancelled-close", intake.DispatchIssue{Key: ccdChild, Seq: 2, Type: "issue.closed",
		Status: record.DoneStatus, Title: ccdChild, Parent: ccdRoot, Rank: "9", CancelledCloseSeq: 2, StatusChanged: true}, r.engine)
}

func (r *ccdRig) notice(t *testing.T) {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{
		"id": 700, "issue_key": ccdOpen, "seq": 2, "type": "issue.stopped", "notify": true,
		"created_at": "2026-12-28T12:00:00Z", "actor": map[string]any{"kind": "user", "id": "smoke"},
		"payload": map[string]any{"by": ccdChild, "by_seq": 2, "cause": "cancelled"},
	})
	if err != nil {
		t.Fatal(err)
	}
	fact, _, err := intake.DecodeDispatchEvent("LEGION", ccdOpen, encoded)
	if err != nil {
		t.Fatalf("decode the stop notice of %s: %v", ccdOpen, err)
	}
	applyFact(t, r.pool, "dispatch", "stop-"+ccdOpen, fact, r.engine)
}

func (r *ccdRig) run(t *testing.T) {
	t.Helper()
	keys := []string{ccdChild, ccdSibling, ccdClosed, ccdOpen}
	for _, key := range keys {
		r.runner.drain(context.Background(), key, []record.OutboxKind{record.OutboxKindSupervise})
	}
	rows, err := r.pool.Query(context.Background(), `select issue || ' ' || (payload->>'op') || ' ' || (payload->>'role') || ': ' || last_error
		from outbox where kind = 'supervise' and issue = any($1) order by id`, keys)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("supervise rows left after the outbox ran: %q", left)
	}
}

func (r *ccdRig) cuts(key string) int {
	token, n := r.tokens[key], 0
	for _, call := range r.rt.CallsOf("Stop") {
		if call.Locator.Claim == token {
			n++
		}
	}
	for _, call := range r.rt.CallsOf("Release") {
		if call.Released.Claim == token {
			n++
		}
	}
	return n
}

// TestACancelledChildsCutLeavesAClosedMembersLiveClaimRunning runs the rows a cancelled close and
// the open member's own stop notice queue through the supervisor, in either order: the child's
// claim is cut, the closed member's live tester keeps running, the open member beneath is cut once,
// and the sibling is untouched.
func TestACancelledChildsCutLeavesAClosedMembersLiveClaimRunning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps func(*testing.T, *ccdRig)
	}{
		{name: "the cancellation, then the open member's notice", steps: func(t *testing.T, r *ccdRig) {
			r.cancel(t)
			r.run(t)
			r.notice(t)
			r.run(t)
		}},
		{name: "the cancellation and the notice before the outbox runs", steps: func(t *testing.T, r *ccdRig) {
			r.cancel(t)
			r.notice(t)
			r.run(t)
		}},
		{name: "the open member's notice, then the cancellation", steps: func(t *testing.T, r *ccdRig) {
			r.notice(t)
			r.run(t)
			r.cancel(t)
			r.run(t)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCCDRig(t)
			live := r.machine[ccdClosed].Claim().State
			if !supervise.SaidReady(live) {
				t.Fatalf("premise: the closed member's tester is %s, want it running", live)
			}
			tc.steps(t, r)

			if got := r.cuts(ccdChild); got != 1 {
				t.Errorf("control: the cancelled child's implementer was cut %d times, want once", got)
			}
			if got := r.cuts(ccdClosed); got != 0 || r.machine[ccdClosed].Claim().State != live {
				t.Errorf("the closed %s's live tester was cut %d times and is %s, want it running as %s",
					ccdClosed, got, r.machine[ccdClosed].Claim().State, live)
			}
			if got := r.cuts(ccdOpen); got != 1 {
				t.Errorf("the open %s beneath the closed member was cut %d times, want once", ccdOpen, got)
			}
			if got := r.cuts(ccdSibling); got != 0 {
				t.Errorf("the sibling %s was cut %d times, want none", ccdSibling, got)
			}
			var stopped, receipts int
			if err := r.pool.QueryRow(context.Background(), `select
				(select count(*) from issues where key = any($1) and stopped_by <> ''),
				(select count(*) from issue_stops_seen where issue = any($1))`, []string{ccdChild, ccdClosed}).Scan(&stopped, &receipts); err != nil {
				t.Fatal(err)
			}
			if stopped != 0 || receipts != 0 {
				t.Errorf("the child and the closed member hold %d stop marks and %d stop receipts, want none", stopped, receipts)
			}
		})
	}
}
