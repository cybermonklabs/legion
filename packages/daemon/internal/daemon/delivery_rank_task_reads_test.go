package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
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
	rankWaitBlocker  = "RANKWAIT-3"
	rankWaitReleased = "admission: slot released"
	rankWaitTaken    = "admission: slot taken"
	rankWaitRounds   = 8
	rankWaitMostAsks = 3
)

type rankWaitScenario struct {
	name    string
	link    bool
	noRoute bool
}

var rankWaitScenarios = []rankWaitScenario{
	{name: "child wait on a positional plan"},
	{name: "child wait with no route", noRoute: true},
	{name: "link wait on a positional plan", link: true},
	{name: "link wait with no route", link: true, noRoute: true},
}

func (s rankWaitScenario) waitedOn() string {
	if s.link {
		return rankWaitBlocker
	}
	return rankWaitChild
}

// TestEachPassOutsideTheOwedPassKeepsTheWaitOfAStartedIssue gives a started issue's slot back for what it waits on
// and answers the rank ask of that pass, then applies each pass the daemon applies outside the owed pass, through the
// entry point the daemon calls: the delivery-rank pass, the boot, the controller's wake tick and the listing recovery.
// The issue waits on an open child or on an open blocker, and Dispatch answers its workflow read with a positional plan
// or, as an older Dispatch does, with NO_ROUTE. After each pass the issue must hold no slot. A pass that judges the
// issue waiting only for a slot asks for the rank again, since the answered rank does not cover it, so a rank ask after
// the pass must name the issue among the issues that gave a slot back and not among those that wait only for a slot.
// The recovery that the issue reconcile runs after its own read of the issue is the control: it read Dispatch before
// this change too.
func TestEachPassOutsideTheOwedPassKeepsTheWaitOfAStartedIssue(t *testing.T) {
	t.Parallel()
	for _, s := range rankWaitScenarios {
		for _, pass := range []struct {
			name  string
			apply func(*testing.T, *rankWaitRig)
		}{
			{"delivery rank expired", func(t *testing.T, r *rankWaitRig) {
				r.w.applyRankFact(r.ctx, "delivery-rank-expired:rank-wait:1", intake.RankExpired{At: time.Now()})
			}},
			{"daemon booted", func(t *testing.T, r *rankWaitRig) {
				if err := r.w.applyBoot(r.ctx, intake.DaemonBooted{Boot: 2}); err != nil {
					t.Fatalf("apply the boot: %v", err)
				}
			}},
			{"controller tick", func(t *testing.T, r *rankWaitRig) {
				r.w.applyControllerTick(r.ctx, time.Now())
				// applyControllerTick only logs a failure, so the pass shows its work by the fact it committed.
				var committed int
				if err := r.pool.QueryRow(t.Context(), `select count(*) from processed_events where source = 'controller' and starts_with(event_id, 'controller-tick:')`).Scan(&committed); err != nil {
					t.Fatalf("read the controller tick's processed event: %v", err)
				}
				if committed != 1 {
					t.Fatalf("the controller tick committed %d facts, want 1:\n%s", committed, r.logs.String())
				}
			}},
			{"listing recovery", func(t *testing.T, r *rankWaitRig) {
				r.useConsumers(t)
				if _, _, err := r.w.reconcileListing(r.ctx, nil, nil, false, nil); err != nil {
					t.Fatalf("recover the listing: %v", err)
				}
			}},
			{"control: recovery after the issue reconcile's read", func(t *testing.T, r *rankWaitRig) {
				r.recoverAfterRead(t, []string{rankWaitParent})
			}},
		} {
			t.Run(s.name+"/"+pass.name, func(t *testing.T) {
				t.Parallel()
				r := newRankWaitRig(t, s)
				r.releaseForWait(t)
				pass.apply(t, r)
				r.keepsTheWait(t, "the "+pass.name+" pass")
			})
		}
	}
}

// TestAListingPassReadsTheWorkflowOfAnIssueOnlyItsListingShows lists an issue in todo with the legion label that
// neither the records nor the mirror hold, as a repository recovery's staged listing can show one that the mirror
// publishes only in the recovery's transaction. The listing pass must read that issue's workflow with the others,
// before it judges the line, so it owes no read of it. The control is the read of the records and the mirror alone,
// which must read other issues but not that one: only the listing shows it.
func TestAListingPassReadsTheWorkflowOfAnIssueOnlyItsListingShows(t *testing.T) {
	t.Parallel()
	const listedOnly = rankWaitProject + "-9"
	r := newRankWaitRig(t, rankWaitScenarios[0])
	var mu sync.Mutex
	var read []string
	r.a.UseTaskAdmission(func(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		mu.Lock()
		read = append(read, key)
		mu.Unlock()
		return r.workflowSnapshot(ctx, key)
	}, r.oweRead)
	takeRead := func() []string {
		mu.Lock()
		defer mu.Unlock()
		keys := read
		read = nil
		return keys
	}
	if _, err := r.w.readOwedTaskAdmission(r.ctx); err != nil {
		t.Fatalf("read Dispatch's workflow answers for the records and the mirror: %v", err)
	}
	if keys := takeRead(); len(keys) == 0 || slices.Contains(keys, listedOnly) {
		t.Fatalf("the read of the records and the mirror alone read the workflows of %v; want some, and not %s, which only the listing shows", keys, listedOnly)
	}
	r.useConsumers(t)
	listing := []dispatch.IssueSummary{{Key: listedOnly, Title: listedOnly, Status: "todo", HandedOver: true, LastSeq: 1}}
	if _, _, err := r.w.reconcileListing(r.ctx, listing, nil, false, nil); err != nil {
		t.Fatalf("reconcile the listing of %s: %v", listedOnly, err)
	}
	if keys := takeRead(); !slices.Contains(keys, listedOnly) {
		t.Fatalf("the listing pass read the workflows of %v, not of %s, which its listing shows:\n%s", keys, listedOnly, r.logs.String())
	}
	if owed := r.takeOwed(); slices.Contains(owed, listedOnly) {
		t.Fatalf("the listing pass owes a read of %s (owed %v) after it read the listing's issues", listedOnly, owed)
	}
}

// TestAPassWithNoReadCostsABoundedNumberOfRankAsks applies, after a started issue gave its slot back for what it waits
// on, one event-driven pass that reads no Dispatch answer: a project resume, as pause.go applies it. That pass drops a
// link wait and asks for the rank with the issue waiting only for a slot, which the test requires first. It keeps a
// child wait, which admission judges by its last read of the issue, and the test requires that first. Then it runs
// what the daemon runs next until nothing is left: it answers each rank ask through the delivery-rank entry point and
// runs the issue reconcile's read and recovery for each issue the passes owe a read. The wait must hold through all of
// it, with at most three answered rank asks. The control closes what the issue waits on first, so the issue must take
// the free slot by the end: it shows the rounds can give a slot in this rig.
func TestAPassWithNoReadCostsABoundedNumberOfRankAsks(t *testing.T) {
	t.Parallel()
	for _, s := range rankWaitScenarios {
		for _, row := range []struct {
			name   string
			closed bool
		}{
			{name: "the wait stands"},
			{name: "control: what it waits on closed", closed: true},
		} {
			t.Run(s.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				r := newRankWaitRig(t, s)
				r.releaseForWait(t)
				if row.closed {
					r.closeWaitedOn(t)
				}
				if _, err := intake.ApplyFact(r.ctx, r.pool, "pause", "project-resumed:rank-wait:1", intake.ProjectResumed{}, r.w.handlers...); err != nil {
					t.Fatalf("apply the resume: %v", err)
				}
				ask, asked := r.a.TakeRankAsk()
				if !asked && (s.link || row.closed) {
					t.Fatalf("the resume asked for no rank, so this test cannot count what it costs:\n%s", r.logs.String())
				}
				if !row.closed && !s.link && slices.Contains(ask.Waiting, rankWaitParent) {
					t.Fatalf("the resume judged %s waiting only for a slot while its child %s is open: rank ask %+v:\n%s",
						rankWaitParent, rankWaitChild, ask, r.logs.String())
				}
				if !row.closed && s.link && !slices.Contains(ask.Waiting, rankWaitParent) {
					t.Fatalf("premise: the resume reads no Dispatch answer, so it must judge %s waiting only for a slot; its rank ask %+v does not, so this test shows no bound",
						rankWaitParent, ask)
				}
				answered, settled := 0, false
				for round := 1; round <= rankWaitRounds; round++ {
					owed := r.takeOwed()
					if !asked && len(owed) == 0 {
						settled = true
						break
					}
					if asked {
						answered++
						decision, err := testrank.Read(r.ctx, r.pool, ask)
						if err != nil {
							t.Fatalf("round %d: answer the rank ask %+v: %v", round, ask, err)
						}
						r.w.applyRankFact(r.ctx, fmt.Sprintf("delivery-rank:rank-wait:%d:%d", round, ask.ID), intake.RankDecisionRead{Ask: ask, Answer: decision})
					}
					if len(owed) > 0 {
						r.recoverAfterRead(t, owed)
					}
					holders := slotHolders(t, r.pool)
					t.Logf("round %d: answered rank ask %v %+v, recovered after reading %v; slots are held by %v", round, asked, ask, owed, holders)
					if !row.closed && len(holders) != 0 {
						t.Fatalf("round %d: slots are held by %v while %s waits on %s:\n%s", round, holders, rankWaitParent, s.waitedOn(), r.logs.String())
					}
					ask, asked = r.a.TakeRankAsk()
				}
				if !settled {
					t.Fatalf("after %d rounds and %d answered rank asks the passes still ask for the rank or owe a read:\n%s", rankWaitRounds, answered, r.logs.String())
				}
				if !row.closed && answered > rankWaitMostAsks {
					t.Fatalf("the pass with no read cost %d answered rank asks, want at most %d", answered, rankWaitMostAsks)
				}
				holders := slotHolders(t, r.pool)
				if holds := slices.Equal(holders, []string{rankWaitParent}); holds != row.closed {
					t.Fatalf("after %d answered rank asks %s holds a slot = %v (holders %v), want %v:\n%s",
						answered, rankWaitParent, holds, holders, row.closed, r.logs.String())
				}
				t.Logf("settled after %d answered rank asks; slots are held by %v", answered, holders)
			})
		}
	}
}

type rankWaitRig struct {
	ctx      context.Context
	logs     *syncBuffer
	pool     *store.Pool
	a        *admit.Admission
	w        *workflowRuntime
	dispatch *tickDispatch
	s        rankWaitScenario
	reads    atomic.Int64
	cleared  atomic.Bool
	mu       sync.Mutex
	owed     []string
}

func newRankWaitRig(t *testing.T, s rankWaitScenario) *rankWaitRig {
	t.Helper()
	r := &rankWaitRig{ctx: pg.Worker(t.Context(), pg.ClassSupervise), logs: &syncBuffer{}, pool: isolatedOutboxPool(t), s: s,
		dispatch: &tickDispatch{t: t}}
	log := slog.New(slog.NewJSONHandler(r.logs, nil))
	records := record.NewStore()
	seedRankWait(t, r.pool, records, s)
	r.serveWaitedOn("in_progress", 1)

	engine := workflow.New(records, workflow.Config{Project: rankWaitProject, Repositories: testRepositories}, log, workflowtest.Core)
	r.a = admit.New(records, engine, 1, rankWaitProject, log)
	r.a.UseTaskAdmission(r.workflowSnapshot, r.oweRead)
	r.w = &workflowRuntime{pool: r.pool, records: records, admission: r.a, handlers: []intake.Handler{engine, r.a}, dispatch: r.dispatch,
		dispatchProject: rankWaitProject, bootID: "test", log: log, taskIssues: &taskIssueQueue{}}
	return r
}

func (r *rankWaitRig) workflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	r.reads.Add(1)
	if r.s.noRoute {
		return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE", Message: "no route for GET /api/v2/issues/" + key + "/workflow"}
	}
	status, open := "in_progress", true
	if key == r.s.waitedOn() && r.cleared.Load() {
		status, open = "done", false
	}
	admission := dispatch.WorkflowAdmission{Eligible: true}
	if r.s.link && key == rankWaitParent && !r.cleared.Load() {
		admission = dispatch.WorkflowAdmission{BlockedBy: []string{rankWaitBlocker}}
	}
	return dispatch.WorkflowSnapshot{Issue: key, Project: rankWaitProject, Revision: 1, Status: status, Open: open, Labeled: true, Admission: admission,
		Plan: &dispatch.WorkflowPlan{ID: "default-" + key, Source: "default", Tasks: []dispatch.WorkflowTask{{ID: "default"}}},
	}, nil
}

func (r *rankWaitRig) oweRead(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.owed = append(r.owed, key)
}

func (r *rankWaitRig) takeOwed() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	owed := slices.Compact(slices.Sorted(slices.Values(r.owed)))
	r.owed = nil
	return owed
}

func (r *rankWaitRig) serveWaitedOn(status string, seq int64) {
	issue := dispatch.Issue{Key: r.s.waitedOn(), Project: rankWaitProject, Status: status, LastSeq: seq}
	if !r.s.link {
		parent := rankWaitParent
		issue.Parent = &parent
		r.dispatch.mu.Lock()
		r.dispatch.summaries = []dispatch.IssueSummary{{Key: rankWaitChild, Title: rankWaitChild, Status: status, Parent: &parent, LastSeq: seq}}
		r.dispatch.mu.Unlock()
	}
	r.dispatch.serve(issue)
}

func (r *rankWaitRig) useConsumers(t *testing.T) {
	t.Helper()
	js, err := jetstream.New(testnats.Connect(t, workflowNATS(t)))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	r.w.consumers, err = intake.OpenConsumers(t.Context(), js, r.pool, intake.ConsumerSpec{
		Project: rankWaitProject, AckWait: time.Second, NakDelay: time.Millisecond, Logger: quietLogger(),
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "rankWaitRig"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "rankWaitRig"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
}

func (r *rankWaitRig) releaseForWait(t *testing.T) {
	t.Helper()
	read, err := r.w.readOwedTaskAdmission(r.ctx)
	if err != nil {
		t.Fatalf("read Dispatch's workflow answers: %v", err)
	}
	if r.reads.Load() == 0 {
		t.Fatal("the read asked Dispatch for no workflow answer")
	}
	if _, err := r.w.applyAdmissionFact(read, "test-rank-wait", "tick:1", intake.ControllerTick{}); err != nil {
		t.Fatalf("apply the tick with Dispatch's answers: %v", err)
	}
	if released := r.parentLines(t, rankWaitReleased); released != 1 {
		t.Fatalf("after the tick the log names %s releasing its slot %d times, want once:\n%s", rankWaitParent, released, r.logs.String())
	}
	if holders := slotHolders(t, r.pool); len(holders) != 0 {
		t.Fatalf("after the tick slots are held by %v, want none: %s gave its slot back for %s", holders, rankWaitParent, r.s.waitedOn())
	}
	ask, asked := r.keepsTheWait(t, "the tick with Dispatch's answers")
	if !asked {
		t.Fatalf("the tick with Dispatch's answers asked for no rank, so no pass of this test can show a rank ask:\n%s", r.logs.String())
	}
	decision, err := testrank.Read(r.ctx, r.pool, ask)
	if err != nil {
		t.Fatalf("answer the rank ask %+v: %v", ask, err)
	}
	if read, err = r.w.readOwedTaskAdmission(r.ctx); err != nil {
		t.Fatalf("read Dispatch's workflow answers: %v", err)
	}
	if _, err := r.w.applyAdmissionFact(read, "test-rank-wait", fmt.Sprintf("rank:%d", ask.ID), intake.RankDecisionRead{Ask: ask, Answer: decision}); err != nil {
		t.Fatalf("apply the answer to the rank ask %+v: %v", ask, err)
	}
	if accepted, _ := r.a.RankDecision(); accepted != ask.ID {
		t.Fatalf("the answer to the rank ask %+v was discarded: the accepted ask is %d", ask, accepted)
	}
	if again, asked := r.a.TakeRankAsk(); asked {
		t.Fatalf("the answered pass asked for the rank again: %+v:\n%s", again, r.logs.String())
	}
	r.takeOwed()
}

func (r *rankWaitRig) keepsTheWait(t *testing.T, pass string) (intake.RankAsk, bool) {
	t.Helper()
	if holders := slotHolders(t, r.pool); len(holders) != 0 || r.parentLines(t, rankWaitTaken) != 0 {
		t.Fatalf("after %s slots are held by %v, want none while %s waits on %s:\n%s", pass, holders, rankWaitParent, r.s.waitedOn(), r.logs.String())
	}
	ask, asked := r.a.TakeRankAsk()
	if !asked {
		t.Logf("%s asked for no rank: the answered rank covers the line it judged", pass)
		return ask, false
	}
	if !slices.Contains(ask.Returned, rankWaitParent) {
		t.Fatalf("%s left %s out of the line it asks Dispatch to rank (ask %+v), so its Waiting list cannot show the wait:\n%s",
			pass, rankWaitParent, ask, r.logs.String())
	}
	if slices.Contains(ask.Waiting, rankWaitParent) {
		t.Fatalf("%s judged %s waiting only for a slot while it waits on %s: rank ask %+v:\n%s", pass, rankWaitParent, r.s.waitedOn(), ask, r.logs.String())
	}
	t.Logf("%s: rank ask %+v", pass, ask)
	return ask, true
}

func (r *rankWaitRig) recoverAfterRead(t *testing.T, keys []string) {
	t.Helper()
	ctx := r.a.ReadTaskAdmission(r.ctx, keys)
	if err := store.TransactScoped(ctx, r.pool, "reconcile admission", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := store.LockAdmission(ctx, tx); err != nil {
			return err
		}
		_, err := r.a.Recover(ctx, tx, nil, intake.NoBarrier(), intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatalf("recover after reading %v: %v", keys, err)
	}
}

func (r *rankWaitRig) closeWaitedOn(t *testing.T) {
	t.Helper()
	r.cleared.Store(true)
	parent := ""
	if !r.s.link {
		parent = rankWaitParent
	}
	if err := store.Transact(pg.InClass(r.ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(ctx, tx, record.DispatchReading{Key: r.s.waitedOn(), Project: rankWaitProject, Seq: 2,
			Status: record.Carry("done"), Parent: record.Carry(parent), Blockers: record.Carry[[]string](nil)})
	}); err != nil {
		t.Fatalf("close %s: %v", r.s.waitedOn(), err)
	}
	r.serveWaitedOn("done", 2)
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

func seedRankWait(t *testing.T, pool *store.Pool, records record.Store, s rankWaitScenario) {
	t.Helper()
	ctx := t.Context()
	approved := 1
	blockers := record.Carry[[]string](nil)
	waited := record.DispatchReading{Key: rankWaitChild, Project: rankWaitProject, Seq: 1,
		Status: record.Carry("in_progress"), Parent: record.Carry(rankWaitParent), Blockers: record.Carry[[]string](nil)}
	if s.link {
		blockers = record.Carry([]string{rankWaitBlocker})
		waited = record.DispatchReading{Key: rankWaitBlocker, Project: rankWaitProject, Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)}
	}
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
			{Key: rankWaitParent, Project: rankWaitProject, Seq: 1, Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: blockers},
			waited,
		} {
			if err := records.PutDispatchIssue(ctx, tx, reading); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed %s and %s, which it waits on: %v", rankWaitParent, s.waitedOn(), err)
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
