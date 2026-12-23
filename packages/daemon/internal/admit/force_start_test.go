package admit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const forceTarget, forceOther, forceHolder, forceRoot = "LEGION-950", "LEGION-949", "LEGION-948", "LEGION-940"

type forceDispatch struct {
	dispatch.Client
	request dispatch.ForceStartRequest
	events  []json.RawMessage
	err     error
	reads   int
}

func (d *forceDispatch) ForceStartRequest(context.Context, string, string) (dispatch.ForceStartRequestState, error) {
	d.reads++
	return dispatch.ForceStartRequestState{Request: d.request}, d.err
}
func (*forceDispatch) PutForceStartState(context.Context, dispatch.ForceStartResult) error {
	panic("unexpected dispatch.Client.PutForceStartState in forceDispatch; admission only queues publication")
}
func (d *forceDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return d.events, d.err
}

func forceQueued(t *testing.T, pool *pgxpool.Pool, key, tree, rank string) {
	t.Helper()
	var parent *string
	if key != tree {
		parent = &tree
	}
	putIssue(t, pool, record.Issue{Key: key, Project: testProject, Tree: tree, Parent: parent,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: key,
		Generation: 1, Phase: phase.Admitted, Status: "todo", DispatchStatus: "todo", LastDispatchSeq: 2,
		Rank: rank, Priority: record.P2, HandedOver: key == tree})
	seedMirror(t, pool, key, "todo")
}

func forceRig(t *testing.T, child bool) (*pgxpool.Pool, *Admission, *forceDispatch) {
	t.Helper()
	pool := migratedPool(t)
	a := quiet(t, 1)
	a.UseForceStart(true)
	a.UseSignals(func(context.Context, pgx.Tx, time.Time) (signals.Snapshot, bool, error) {
		return killsSnapshot(2, 2), true, nil
	})
	seedSlottedInPhase(t, pool, testProject, forceHolder, "A", phase.Implementing, nil)
	forceQueued(t, pool, forceOther, forceOther, "B")
	a.HoldForCatchUp(forceOther)
	tree := forceTarget
	if child {
		tree = forceRoot
		putIssue(t, pool, record.Issue{Key: tree, Project: testProject, Tree: tree, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
			Generation: 1, Phase: phase.Accepting, Status: "needs_review", DispatchStatus: "needs_review", HandedOver: true, Rank: "C", Priority: record.P2})
		seedLifecycle(t, pool, tree)
		seedGate(t, pool, record.DesignGate{Issue: tree, ArtifactID: "gate-force", LatestVersion: 1, ApprovedVersion: new(1)})
	}
	forceQueued(t, pool, forceTarget, tree, "Z")
	labels := []string{"legion"}
	if child {
		labels = nil
	}
	d := &forceDispatch{request: dispatch.ForceStartRequest{RequestID: uuid.NewString(), Project: testProject, Issue: forceTarget, LastSeq: 3,
		Labels: labels, Actor: dispatch.ForceStartActor{Kind: "user", ID: "owner@example.test", Proven: true}, CredentialKind: "cookie", Scopes: []string{"force-start"},
		CreatedAt: fixedNow.Add(-time.Second), Deadline: fixedNow.Add(time.Minute)}}
	return pool, a, d
}

func prepareForce(t *testing.T, pool *pgxpool.Pool, a *Admission, d *forceDispatch) intake.ForceStart {
	t.Helper()
	fact, err := intake.PrepareForceStart(t.Context(), pool, a.store, d, testProject, intake.ForceStart{Issue: forceTarget, RequestID: d.request.RequestID, RequestSeq: 3})
	if err != nil {
		t.Fatalf("prepare Force start: %v", err)
	}
	return fact
}
func applyForce(t *testing.T, pool *pgxpool.Pool, a *Admission, id string, fact intake.ForceStart) intake.Result {
	t.Helper()
	result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "force-test", id, fact, Handlers(a.store, testProject, a.engine, a)...)
	if err != nil {
		t.Fatalf("apply Force start: %v", err)
	}
	return result
}
func forceDecision(t *testing.T, pool *pgxpool.Pool, id string) *record.ForceStartDecision {
	t.Helper()
	var decision *record.ForceStartDecision
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		decision, err = record.NewStore().ForceStartDecision(t.Context(), tx, id)
		if err != nil {
			t.Fatal(err)
		}
	})
	return decision
}
func forceStartCount(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and nullif(payload->>'task', '') is not null`, key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func assertForceUntouched(t *testing.T, pool *pgxpool.Pool, before record.Issue) {
	t.Helper()
	got := issue(t, pool, before.Key)
	if got.Phase != before.Phase || got.Status != before.Status || got.RunPermit != nil || holdsSlot(t, pool, before.Key) || forceStartCount(t, pool, before.Key) != 0 {
		t.Fatalf("refusal left start/permit/slot effects: before=%+v after=%+v", before, got)
	}
}

func TestForceStartStartsAnEligibleRunOutsideCapacity(t *testing.T) {
	t.Parallel()
	for _, child := range []bool{false, true} {
		for _, act := range []struct {
			name, kind, session string
			act                 *dispatch.ForceStartAct
		}{
			{name: "cookie", kind: "cookie"},
			{name: "personal token", kind: "personal_token", act: &dispatch.ForceStartAct{TokenID: "personal-id", TokenName: "explicit"}},
			{name: "proven broker", kind: "broker_token", session: "proven-session", act: &dispatch.ForceStartAct{Session: "proven-session", SessionProven: true}},
			{name: "unproven named session", kind: "personal_token", act: &dispatch.ForceStartAct{Session: "asserted-session", TokenID: "personal-id", TokenName: "explicit"}},
		} {
			t.Run(fmt.Sprintf("child=%t/%s", child, act.name), func(t *testing.T) {
				pool, a, d := forceRig(t, child)
				d.request.CredentialKind, d.request.Actor.Act = act.kind, act.act
				before, other := issue(t, pool, forceTarget), issue(t, pool, forceOther)
				fact := prepareForce(t, pool, a, d)
				if got := applyForce(t, pool, a, "start", fact); got.Refusal != nil {
					t.Fatalf("eligible Force start refused: %+v", got.Refusal)
				}
				got := issue(t, pool, forceTarget)
				if got.RunPermit == nil || got.RunPermit.Source != record.RunPermitForce || got.RunPermit.Owner != d.request.Actor.ID || got.RunPermit.Session != act.session || got.RunPermit.Generation != got.Generation {
					t.Fatalf("force attribution = %+v; want canonical owner and proven session %q", got.RunPermit, act.session)
				}
				inTx(t, pool, func(tx pgx.Tx) {
					started, err := record.NewStore().InitialStartQueued(t.Context(), tx, forceTarget, got.Generation)
					if err != nil || !started {
						t.Fatalf("real initial task and durable entry = %t, %v; want both", started, err)
					}
				})
				if forceStartCount(t, pool, forceTarget) != 1 {
					t.Fatal("Force start did not queue exactly one first task")
				}
				if child && got.Phase != phase.Planning {
					t.Fatalf("child first phase = %s, want planning", got.Phase)
				}
				if len(slots(t, pool)) != 2 {
					t.Fatalf("started run counts %d slots, want full ceiling's one plus exactly one force run", len(slots(t, pool)))
				}
				if got.Rank != before.Rank || got.Priority != before.Priority || !reflect.DeepEqual(got.Resolved, before.Resolved) || !reflect.DeepEqual(issue(t, pool, forceOther), other) || forceStartCount(t, pool, forceOther) != 0 {
					t.Fatal("Force start changed rank/classification/preference or started another issue")
				}
				saved := forceDecision(t, pool, fact.RequestID)
				if saved == nil || saved.Result.State != "started" || saved.Action != "force-start" || !reflect.DeepEqual(saved.Request.Actor, d.request.Actor) {
					t.Fatalf("durable action/act = %+v", saved)
				}
			})
		}
	}
}

func TestForceStartRefusesAndNamesAPrerequisite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code string
		child      bool
		change     func(*testing.T, *pgxpool.Pool, *Admission)
	}{
		{name: "paused project", code: "PROJECT_PAUSED", change: func(t *testing.T, p *pgxpool.Pool, _ *Admission) { pauseTestProject(t, p, fixedNow) }},
		{name: "outside workflow", code: "OUTSIDE_WORKFLOW", change: func(t *testing.T, p *pgxpool.Pool, _ *Admission) {
			i := issue(t, p, forceTarget)
			i.Status = "backlog"
			putIssue(t, p, i)
		}},
		{name: "label off root", code: "LABEL_OFF", change: func(t *testing.T, p *pgxpool.Pool, _ *Admission) {
			i := issue(t, p, forceTarget)
			i.HandedOver = false
			putIssue(t, p, i)
		}},
		{name: "ancestor hold", code: "ANCESTRY", change: func(t *testing.T, p *pgxpool.Pool, _ *Admission) {
			i := issue(t, p, forceTarget)
			i.Ancestry = []string{forceHolder}
			putIssue(t, p, i)
		}},
		{name: "lingering tree", child: true, code: "TREE_CLOSED", change: func(t *testing.T, p *pgxpool.Pool, _ *Admission) {
			i := issue(t, p, forceRoot)
			i.Phase, i.Status, i.LingerUntil = phase.Done, "done", new(fixedNow.Add(time.Hour))
			putIssue(t, p, i)
		}},
		{name: "stopped task", code: "TASK_STOPPED", change: func(t *testing.T, p *pgxpool.Pool, _ *Admission) {
			i := issue(t, p, forceTarget)
			i.Phase, i.Hold = phase.Held, &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped}
			putIssue(t, p, i)
		}},
		{name: "target intake", code: "INTAKE_HELD", change: func(_ *testing.T, _ *pgxpool.Pool, a *Admission) {
			if a.pending == nil {
				a.pending = map[string]heldSummary{}
			}
			a.pending[forceTarget] = heldSummary{}
		}},
		{name: "root intake", child: true, code: "INTAKE_HELD", change: func(_ *testing.T, _ *pgxpool.Pool, a *Admission) {
			if a.pending == nil {
				a.pending = map[string]heldSummary{}
			}
			a.pending[forceRoot] = heldSummary{}
		}},
		{name: "unfinished dependency", code: "DISPATCH_BLOCKER", change: func(t *testing.T, p *pgxpool.Pool, _ *Admission) {
			inTx(t, p, func(tx pgx.Tx) {
				if err := record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: forceTarget, Project: testProject, Seq: 4, Status: record.Carry("todo"), Blockers: record.Carry([]string{"LEGION-999"})}); err != nil {
					t.Fatal(err)
				}
			})
			seedMirror(t, p, "LEGION-999", "in_progress")
		}},
		{name: "closed design gate", child: true, code: "DESIGN_GATE", change: func(t *testing.T, p *pgxpool.Pool, _ *Admission) {
			seedGate(t, p, record.DesignGate{Issue: forceRoot, ArtifactID: "gate-force", LatestVersion: 2})
		}},
		{name: "target catchup", code: "INTAKE_HELD", change: func(_ *testing.T, _ *pgxpool.Pool, a *Admission) { a.HoldForCatchUp(forceTarget) }},
		{name: "root catchup", child: true, code: "INTAKE_HELD", change: func(_ *testing.T, _ *pgxpool.Pool, a *Admission) { a.HoldForCatchUp(forceRoot) }},
		{name: "children first", child: true, code: "CHILDREN_FIRST", change: func(t *testing.T, p *pgxpool.Pool, _ *Admission) {
			seedMirrorChild(t, p, "LEGION-999", "todo", forceTarget)
		}},
		{name: "cleanup reservation", code: "TREE_CLEANUP", change: func(t *testing.T, p *pgxpool.Pool, _ *Admission) {
			seedLifecycle(t, p, forceTarget)
			if err := store.TransactScoped(t.Context(), countedFixturePool(p), "reserve tree cleanup", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				_, err := treelifecycle.ReserveCleanup(ctx, tx, "legion", forceTarget, treelifecycle.AuthorityWorkflow)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, a, d := forceRig(t, tc.child)
			tc.change(t, pool, a)
			before := issue(t, pool, forceTarget)
			got := applyForce(t, pool, a, "refuse", prepareForce(t, pool, a, d))
			if got.Refusal == nil || !strings.Contains(got.Refusal.Code, tc.code) || got.Refusal.Message == "" {
				t.Fatalf("prerequisite refusal = %+v; want %s", got.Refusal, tc.code)
			}
			assertForceUntouched(t, pool, before)
			saved := forceDecision(t, pool, d.request.RequestID)
			if saved == nil || saved.Result.State != "refused" || saved.Result.Code != got.Refusal.Code {
				t.Fatalf("stored refusal = %+v", saved)
			}
			if forceStartCount(t, pool, forceOther) != 0 {
				t.Fatal("refusal promoted an unrelated candidate")
			}
		})
	}
	t.Run("already started", func(t *testing.T) {
		pool, a, d := forceRig(t, false)
		inTx(t, pool, func(tx pgx.Tx) {
			_, err := a.store.GrantRunPermit(t.Context(), tx, forceTarget, record.RunPermit{Generation: 1, GrantedAt: fixedNow, Source: record.RunPermitAdmission})
			if err != nil {
				t.Fatal(err)
			}
		})
		got := applyForce(t, pool, a, "already", prepareForce(t, pool, a, d))
		if got.Refusal == nil || got.Refusal.Code != "FORCE_START_ALREADY_STARTED" {
			t.Fatalf("already-started refusal = %+v", got.Refusal)
		}
		if p := issue(t, pool, forceTarget).RunPermit; p == nil || p.Source != record.RunPermitAdmission {
			t.Fatal("Force start replaced the original grant")
		}
		if holdsSlot(t, pool, forceTarget) || forceStartCount(t, pool, forceTarget) != 0 {
			t.Fatal("already-started refusal created start effects")
		}
	})
}

func TestForceStartReplaySurvivesDeliveriesRestartExpiryAndLaterGeneration(t *testing.T) {
	t.Parallel()
	pool, a, d := forceRig(t, false)
	fact := prepareForce(t, pool, a, d)
	applyForce(t, pool, a, "delivery-one", fact)
	saved := forceDecision(t, pool, fact.RequestID)
	changed := issue(t, pool, forceTarget)
	changed.Generation++
	changed.Status = "todo"
	putIssue(t, pool, changed)
	restarted := quiet(t, 1)
	restarted.now = func() time.Time { return fixedNow.Add(time.Hour) }
	restarted.UseForceStart(false)
	d.err = errors.New("Dispatch is unreachable")
	reads := d.reads
	replay := prepareForce(t, pool, restarted, d)
	for _, id := range []string{"delivery-two", "route-replay", "route-replay"} {
		if got := applyForce(t, pool, restarted, id, replay); got.Refusal != nil {
			t.Fatalf("replay refused: %+v", got.Refusal)
		}
	}
	if d.reads != reads || forceStartCount(t, pool, forceTarget) != 1 || !reflect.DeepEqual(forceDecision(t, pool, fact.RequestID), saved) {
		t.Fatal("immutable replay read Dispatch, changed the decision or started twice")
	}
}

func TestForceStartExpiresOnlyAnUndecidedRequest(t *testing.T) {
	t.Parallel()
	pool, a, d := forceRig(t, false)
	d.request.Deadline = fixedNow
	before := issue(t, pool, forceTarget)
	got := applyForce(t, pool, a, "expired", prepareForce(t, pool, a, d))
	if got.Refusal == nil || got.Refusal.Code != "FORCE_START_EXPIRED" {
		t.Fatalf("expired refusal = %+v", got.Refusal)
	}
	assertForceUntouched(t, pool, before)
}

// A daemon that boots with an eligible Force start request already in the stream defers the
// issue in Reconcile at that request's own sequence. Ordered stream delivery of that request
// starts the run and clears the self-hold on commit, while a hold naming a later sequence or
// an out-of-band call still refuses FORCE_START_INTAKE_HELD.
func TestForceStartClearsOnlyItsOwnReconcileSelfHold(t *testing.T) {
	t.Parallel()
	t.Run("later sequence still held", func(t *testing.T) {
		pool, a, d := forceRig(t, false)
		a.holdDeferred(map[string]intake.DispatchIssue{forceTarget: {Key: forceTarget, Seq: d.request.LastSeq + 1, Status: "todo", HandedOver: true}}, 10)
		before := issue(t, pool, forceTarget)
		got := applyForce(t, pool, a, "later-seq", prepareForce(t, pool, a, d))
		if got.Refusal == nil || got.Refusal.Code != "FORCE_START_INTAKE_HELD" {
			t.Fatalf("later-sequence hold refusal = %+v, want FORCE_START_INTAKE_HELD", got.Refusal)
		}
		assertForceUntouched(t, pool, before)
		if !a.held(forceTarget) {
			t.Fatal("refused Force start cleared a later-sequence hold")
		}
	})
	t.Run("out-of-band request still held", func(t *testing.T) {
		pool, a, d := forceRig(t, false)
		a.holdDeferred(map[string]intake.DispatchIssue{forceTarget: {Key: forceTarget, Seq: d.request.LastSeq, Status: "todo", HandedOver: true}}, 10)
		fact, err := intake.PrepareForceStart(t.Context(), pool, a.store, d, testProject, intake.ForceStart{Issue: forceTarget, RequestID: d.request.RequestID})
		if err != nil {
			t.Fatal(err)
		}
		got := applyForce(t, pool, a, "oob", fact)
		if got.Refusal == nil || got.Refusal.Code != "FORCE_START_INTAKE_HELD" {
			t.Fatalf("out-of-band hold refusal = %+v, want FORCE_START_INTAKE_HELD", got.Refusal)
		}
	})
	t.Run("ordered stream delivery clears its own self-hold", func(t *testing.T) {
		pool, a, d := forceRig(t, false)
		a.holdDeferred(map[string]intake.DispatchIssue{forceTarget: {Key: forceTarget, Seq: d.request.LastSeq, Status: "todo", HandedOver: true}}, 10)
		got := applyForce(t, pool, a, "self-hold", prepareForce(t, pool, a, d))
		if got.Refusal != nil {
			t.Fatalf("self-hold refused eligible stream Force start: %+v", got.Refusal)
		}
		if a.held(forceTarget) {
			t.Fatal("committed Force start left its own stale Reconcile hold behind")
		}
		if forceStartCount(t, pool, forceTarget) != 1 {
			t.Fatal("self-hold start did not queue the initial task")
		}
	})
}
