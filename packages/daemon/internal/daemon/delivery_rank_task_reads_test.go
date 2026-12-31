package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	rankWaitProject  = "RANKWAIT"
	rankWaitParent   = "RANKWAIT-1"
	rankWaitChild    = "RANKWAIT-2"
	rankWaitChildren = "admission: an issue waits for the Dispatch children under it"
	rankWaitReleased = "admission: slot released"
	rankWaitTaken    = "admission: slot taken"
)

func TestARankPassKeepsTheChildWaitOfAParentOnAPositionalPlan(t *testing.T) {
	t.Parallel()
	r := newRankWaitRig(t)
	r.releaseForChild(t, "tick:1")

	r.w.applyRankFact(r.ctx, "delivery-rank-expired:rank-wait:1", intake.RankExpired{At: time.Now()})

	r.keepsTheWait(t, "the rank pass")
}

// TestEachPassKeepsTheChildWaitOfAParentOnAPositionalPlan applies, after the parent gave its slot back for its open
// child, each pass the daemon applies outside the owed pass. Each applies here as the daemon applies it: the boot and
// the tick through applyAdmissionFact with no Dispatch read, as applyBoot and applyControllerTick apply them; the
// recovery as reconcileListingWithOptions applies it for the retry after the boot and the repository recovery, with no
// Dispatch read; and the recovery of a task listing after reconcileTaskAdmission's read of the parent.
func TestEachPassKeepsTheChildWaitOfAParentOnAPositionalPlan(t *testing.T) {
	t.Parallel()
	recoverWith := func(ctx context.Context, r *rankWaitRig) error {
		return store.TransactScoped(ctx, r.pool, "reconcile admission", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			if err := store.LockAdmission(ctx, tx); err != nil {
				return err
			}
			_, err := r.a.Recover(ctx, tx, nil, intake.NoBarrier(), intake.DispatchConsumerPosition{})
			return err
		})
	}
	for _, pass := range []struct {
		name  string
		apply func(*testing.T, *rankWaitRig)
	}{
		{"delivery rank expired", func(t *testing.T, r *rankWaitRig) {
			r.w.applyRankFact(r.ctx, "delivery-rank-expired:rank-wait:1", intake.RankExpired{At: time.Now()})
		}},
		{"daemon booted", func(t *testing.T, r *rankWaitRig) {
			if _, err := r.w.applyAdmissionFact(r.ctx, "daemon", "boot:"+rankWaitProject+":2", intake.DaemonBooted{Boot: 2}); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}
		}},
		{"controller tick", func(t *testing.T, r *rankWaitRig) {
			if _, err := r.w.applyAdmissionFact(r.ctx, "controller", "controller-tick:"+rankWaitProject+":2", intake.ControllerTick{}); err != nil {
				t.Fatalf("apply the tick: %v", err)
			}
		}},
		{"recovery with no read", func(t *testing.T, r *rankWaitRig) {
			if err := recoverWith(r.ctx, r); err != nil {
				t.Fatalf("recover: %v", err)
			}
		}},
		{"recovery after the task listing's read", func(t *testing.T, r *rankWaitRig) {
			if err := recoverWith(r.a.ReadTaskAdmission(r.ctx, []string{rankWaitParent}), r); err != nil {
				t.Fatalf("recover: %v", err)
			}
		}},
	} {
		t.Run(pass.name, func(t *testing.T) {
			t.Parallel()
			r := newRankWaitRig(t)
			r.releaseForChild(t, "tick:1")
			pass.apply(t, r)
			r.keepsTheWait(t, "the "+pass.name+" pass")
		})
	}
}

// TestARankPassBetweenOwedPassesGivesNoSlotBack runs rank passes, each followed by a pass with Dispatch's answers as
// the owed pass reads them, and logs what each pass moved: slots, rank asks and outbox rows.
func TestARankPassBetweenOwedPassesGivesNoSlotBack(t *testing.T) {
	t.Parallel()
	r := newRankWaitRig(t)
	r.releaseForChild(t, "tick:1")
	since := r.outboxMark(t)
	var taken, asks int
	for round := 1; round <= 3; round++ {
		r.w.applyRankFact(r.ctx, fmt.Sprintf("delivery-rank-expired:rank-wait:%d", round), intake.RankExpired{At: time.Now()})
		afterRank := slotHolders(t, r.pool)
		ask, asked := r.a.TakeRankAsk()
		if asked {
			asks++
		}
		read, err := r.w.readOwedTaskAdmission(r.ctx)
		if err != nil {
			t.Fatalf("round %d: read Dispatch's workflow answers: %v", round, err)
		}
		if _, err := r.w.applyAdmissionFact(read, "test-rank-wait", fmt.Sprintf("tick:%d", round+1), intake.ControllerTick{}); err != nil {
			t.Fatalf("round %d: apply the tick with Dispatch's answers: %v", round, err)
		}
		t.Logf("round %d: after the rank pass slots are held by %v; rank ask %v %+v; after the read pass slots are held by %v",
			round, afterRank, asked, ask, slotHolders(t, r.pool))
		if len(afterRank) != 0 {
			taken++
		}
	}
	rows := r.outboxSince(t, since)
	t.Logf("outbox rows the rounds wrote: %v; slot-taken lines for %s: %d; rank asks: %d", rows, rankWaitParent, r.parentLines(t, rankWaitTaken), asks)
	if taken != 0 || r.parentLines(t, rankWaitTaken) != 0 {
		t.Fatalf("%s took a slot back in %d of 3 rank passes while %s is open; outbox rows %v:\n%s",
			rankWaitParent, taken, rankWaitChild, rows, r.logs.String())
	}
}

// TestARankAnswerToAPassWithNoReadGivesTheWaitingParentNoSlot answers the rank ask of a pass that holds no Dispatch
// read of the parent, as Dispatch answers it, and applies the answer as the daemon's delivery-rank reader does. The
// parent must take no slot while its child is open. The control closes the child first and reads Dispatch's answers,
// so the parent must take the free slot: it shows the answer can give a slot in this rig.
func TestARankAnswerToAPassWithNoReadGivesTheWaitingParentNoSlot(t *testing.T) {
	t.Parallel()
	for _, pass := range []struct {
		name  string
		apply func(*testing.T, *rankWaitRig)
		taken bool
	}{
		{name: "delivery rank expired", apply: func(t *testing.T, r *rankWaitRig) {
			r.w.applyRankFact(r.ctx, "delivery-rank-expired:rank-wait:1", intake.RankExpired{At: time.Now()})
		}},
		{name: "controller tick", apply: func(t *testing.T, r *rankWaitRig) {
			if _, err := r.w.applyAdmissionFact(r.ctx, "controller", "controller-tick:"+rankWaitProject+":2", intake.ControllerTick{}); err != nil {
				t.Fatalf("apply the tick: %v", err)
			}
		}},
		{name: "control: the child closed and the pass read Dispatch", taken: true, apply: func(t *testing.T, r *rankWaitRig) {
			if err := store.Transact(pg.InClass(r.ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutDispatchIssue(ctx, tx, record.DispatchReading{Key: rankWaitChild, Project: rankWaitProject, Seq: 2,
					Status: record.Carry("done"), Parent: record.Carry(rankWaitParent), Blockers: record.Carry[[]string](nil)})
			}); err != nil {
				t.Fatalf("close %s: %v", rankWaitChild, err)
			}
			read, err := r.w.readOwedTaskAdmission(r.ctx)
			if err != nil {
				t.Fatalf("read Dispatch's workflow answers: %v", err)
			}
			if _, err := r.w.applyAdmissionFact(read, "test-rank-wait", "tick:2", intake.ControllerTick{}); err != nil {
				t.Fatalf("apply the tick with Dispatch's answers: %v", err)
			}
		}},
	} {
		t.Run(pass.name, func(t *testing.T) {
			t.Parallel()
			r := newRankWaitRig(t)
			r.releaseForChild(t, "tick:1")
			pass.apply(t, r)
			ask, asked := r.a.TakeRankAsk()
			if !asked {
				t.Fatalf("the %s pass asked for no rank, so no answer can run:\n%s", pass.name, r.logs.String())
			}
			decision, err := testrank.Read(r.ctx, r.pool, ask)
			if err != nil {
				t.Fatalf("answer the rank ask %+v: %v", ask, err)
			}
			r.w.applyRankFact(r.ctx, fmt.Sprintf("delivery-rank:rank-wait:%d", ask.ID), intake.RankDecisionRead{Ask: ask, Answer: decision})
			holders, taken := slotHolders(t, r.pool), r.parentLines(t, rankWaitTaken)
			t.Logf("the %s pass asked %+v; Dispatch's answer has first %v; after the answer slots are held by %v and the log names %s taking a slot %d times",
				pass.name, ask, decision.First, holders, rankWaitParent, taken)
			if got := slices.Equal(holders, []string{rankWaitParent}); got != pass.taken {
				t.Fatalf("after the answer to the %s pass %s holds a slot = %v (holders %v), want %v:\n%s",
					pass.name, rankWaitParent, got, holders, pass.taken, r.logs.String())
			}
		})
	}
}

type rankWaitRig struct {
	ctx   context.Context
	logs  *syncBuffer
	pool  *store.Pool
	a     *admit.Admission
	w     *workflowRuntime
	reads atomic.Int64
}

func newRankWaitRig(t *testing.T) *rankWaitRig {
	t.Helper()
	r := &rankWaitRig{ctx: pg.Worker(t.Context(), pg.ClassSupervise), logs: &syncBuffer{}, pool: isolatedOutboxPool(t)}
	log := slog.New(slog.NewJSONHandler(r.logs, nil))
	records := record.NewStore()
	seedRankWaitParent(t, r.pool, records)

	engine := workflow.New(records, workflow.Config{Project: rankWaitProject, Repositories: testRepositories}, log, workflowtest.Core)
	r.a = admit.New(records, engine, 1, rankWaitProject, log)
	r.a.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		r.reads.Add(1)
		return dispatch.WorkflowSnapshot{Issue: key, Project: rankWaitProject, Revision: 1, Status: "in_progress", Open: true,
			Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true},
			Plan: &dispatch.WorkflowPlan{ID: "default-" + key, Source: "default", Tasks: []dispatch.WorkflowTask{{ID: "default"}}},
		}, nil
	}, func(string) {})
	r.w = &workflowRuntime{pool: r.pool, records: records, admission: r.a, handlers: []intake.Handler{engine, r.a},
		dispatchProject: rankWaitProject, bootID: "test", log: log, taskIssues: &taskIssueQueue{}}
	return r
}

// releaseForChild applies a tick with Dispatch's answers, as the owed pass reads them, so the parent gives its slot
// back for its open child.
func (r *rankWaitRig) releaseForChild(t *testing.T, eventID string) {
	t.Helper()
	read, err := r.w.readOwedTaskAdmission(r.ctx)
	if err != nil {
		t.Fatalf("read Dispatch's workflow answers: %v", err)
	}
	if r.reads.Load() == 0 {
		t.Fatal("the read asked Dispatch for no workflow answer")
	}
	if _, err := r.w.applyAdmissionFact(read, "test-rank-wait", eventID, intake.ControllerTick{}); err != nil {
		t.Fatalf("apply the tick with Dispatch's answers: %v", err)
	}
	if waits, released := r.parentLines(t, rankWaitChildren), r.parentLines(t, rankWaitReleased); waits != 1 || released != 1 {
		t.Fatalf("after the tick the log names %s waiting on its children %d times and releasing its slot %d times, want once each:\n%s",
			rankWaitParent, waits, released, r.logs.String())
	}
	if holders := slotHolders(t, r.pool); len(holders) != 0 {
		t.Fatalf("after the tick slots are held by %v, want none: %s gave its slot back for its child", holders, rankWaitParent)
	}
}

// keepsTheWait fails when the pass took a slot or judged the parent waiting only for a slot. The pass's rank ask names
// in Waiting the issues of the line that no wait blocks, so the parent belongs there only when the pass dropped its
// child wait. Returned names every issue of the line that gave its slot back, blocked or not, so it says nothing here.
func (r *rankWaitRig) keepsTheWait(t *testing.T, pass string) {
	t.Helper()
	if holders := slotHolders(t, r.pool); len(holders) != 0 || r.parentLines(t, rankWaitTaken) != 0 {
		t.Fatalf("after %s slots are held by %v, want none while %s waits on %s:\n%s", pass, holders, rankWaitParent, rankWaitChild, r.logs.String())
	}
	ask, asked := r.a.TakeRankAsk()
	if !asked {
		t.Fatalf("%s asked for no rank, so this test cannot read whether it judged %s waiting only for a slot:\n%s", pass, rankWaitParent, r.logs.String())
	}
	if !slices.Contains(ask.Returned, rankWaitParent) {
		t.Fatalf("%s left %s out of the line it asks Dispatch to rank (ask %+v), so its Waiting list cannot show the wait", pass, rankWaitParent, ask)
	}
	if slices.Contains(ask.Waiting, rankWaitParent) {
		t.Fatalf("%s judged %s waiting only for a slot while it waits on %s: rank ask %+v:\n%s", pass, rankWaitParent, rankWaitChild, ask, r.logs.String())
	}
	t.Logf("%s: rank ask %+v", pass, ask)
}

func (r *rankWaitRig) parentLines(t *testing.T, message string) int {
	t.Helper()
	var count int
	for _, line := range loggedLines(t, r.logs.String(), message) {
		if line["msg"] == message && line["issue"] == rankWaitParent {
			count++
		}
	}
	return count
}

func (r *rankWaitRig) outboxMark(t *testing.T) int64 {
	t.Helper()
	var mark int64
	if err := r.pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from outbox`).Scan(&mark); err != nil {
		t.Fatalf("read the last outbox row: %v", err)
	}
	return mark
}

func (r *rankWaitRig) outboxSince(t *testing.T, mark int64) []string {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select id, issue, kind, coalesce(payload->>'op', ''), coalesce(payload->>'role', '') from outbox where id > $1 order by id`, mark)
	if err != nil {
		t.Fatalf("list the outbox rows: %v", err)
	}
	defer rows.Close()
	var written []string
	for rows.Next() {
		var id int64
		var issue, kind, op, role string
		if err := rows.Scan(&id, &issue, &kind, &op, &role); err != nil {
			t.Fatalf("scan an outbox row: %v", err)
		}
		written = append(written, strings.TrimRight(fmt.Sprintf("%d %s %s %s %s", id, issue, kind, op, role), " "))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the outbox rows: %v", err)
	}
	return written
}

func seedRankWaitParent(t *testing.T, pool *store.Pool, records record.Store) {
	t.Helper()
	ctx := t.Context()
	approved := 1
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: rankWaitParent, Tree: rankWaitParent, Project: rankWaitProject,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: rankWaitParent, Status: "in_progress",
			DispatchStatus: "in_progress", Phase: phase.Admitted, Generation: 1, HandedOver: true, Rank: "a"}, phase.Admitted); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: rankWaitParent, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: rankWaitParent, ArtifactID: "spec-" + rankWaitParent,
			LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		for _, reading := range []record.DispatchReading{
			{Key: rankWaitParent, Project: rankWaitProject, Seq: 1,
				Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)},
			{Key: rankWaitChild, Project: rankWaitProject, Seq: 1,
				Status: record.Carry("in_progress"), Parent: record.Carry(rankWaitParent), Blockers: record.Carry[[]string](nil)},
		} {
			if err := records.PutDispatchIssue(ctx, tx, reading); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed %s and its open child: %v", rankWaitParent, err)
	}
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	project, err := claim.ProjectToken(rankWaitProject)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, project, rankWaitParent, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", rankWaitParent, err)
	}
}
