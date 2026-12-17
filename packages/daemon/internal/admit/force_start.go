package admit

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// UseForceStart enables new decisions only when the daemon can publish them with
// its own broker credential. Replay of an existing decision remains available.
func (a *Admission) UseForceStart(enabled bool) { a.forceStart = enabled }

type forceNoStart struct{ refusal *intake.Refusal }

func (e *forceNoStart) Error() string { return e.refusal.Message }

func (a *operation) applyForceStart(ctx context.Context, tx pgx.Tx, fact intake.ForceStart) (*intake.Refusal, error) {
	saved, err := a.store.ForceStartDecision(ctx, tx, fact.RequestID)
	if err != nil {
		return nil, err
	}
	if saved != nil {
		if saved.Request.Project != a.project || saved.Result.Issue != fact.Issue {
			return intake.ForceStartRefusal("FORCE_START_REQUEST_FOREIGN", "the stored decision belongs to another issue or project"), nil
		}
		if saved.Result.State == "refused" {
			return intake.ForceStartRefusal(saved.Result.Code, saved.Result.Message), nil
		}
		return nil, nil
	}
	if !a.forceStart {
		return nil, errors.New("Force start requires the own-project broker decision publisher")
	}
	if !fact.Prepared {
		return intake.ForceStartRefusal("FORCE_START_UNAUTHORIZED", "read the persisted Dispatch request before applying Force start"), nil
	}
	// Invalid identities never occupy the real request's immutable decision key
	// and never queue a result publication for a request Dispatch did not authorize.
	if fact.Request == nil {
		if fact.Refusal != nil {
			return fact.Refusal, nil
		}
		return intake.ForceStartRefusal("FORCE_START_UNAUTHORIZED", "the request has no authoritative Dispatch authorization"), nil
	}
	request := *fact.Request
	if request.RequestID != fact.RequestID || request.Issue != fact.Issue || request.Project != a.project || !claim.KeyOfProject(a.project, fact.Issue) {
		return intake.ForceStartRefusal("FORCE_START_REQUEST_FOREIGN", "the authorized request belongs to another issue or project"), nil
	}
	target, err := a.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return nil, err
	}
	result := dispatch.ForceStartResult{RequestID: request.RequestID, Issue: request.Issue, State: "refused"}
	if target != nil {
		result.Generation = &target.Generation
	}
	finish := func(refusal *intake.Refusal) (*intake.Refusal, error) {
		if refusal != nil {
			result.Code, result.Message = refusal.Code, refusal.Message
		} else {
			result.State = "started"
		}
		decision := record.ForceStartDecision{Request: request, Result: result, Action: "force-start", DecidedAt: a.now().UTC()}
		if err := a.store.PutForceStartDecision(ctx, tx, decision); err != nil {
			return nil, err
		}
		if err := a.enqueue(ctx, tx, fact.Issue, record.ForceStartPublish{RequestID: fact.RequestID}, a.now()); err != nil {
			return nil, err
		}
		return refusal, nil
	}
	refuse := func(code, message string) (*intake.Refusal, error) {
		return finish(intake.ForceStartRefusal(code, message))
	}
	if !a.now().Before(request.Deadline) {
		return refuse("FORCE_START_EXPIRED", "the authorized Force start request expired before a new decision")
	}
	if fact.Refusal != nil {
		return finish(fact.Refusal)
	}
	if target == nil {
		return refuse("FORCE_START_OUTSIDE_WORKFLOW", "the issue is not recorded in the Legion workflow")
	}
	root := target
	if target.Tree != target.Key {
		root, err = a.store.Issue(ctx, tx, target.Tree)
		if err != nil {
			return nil, err
		}
	}
	if fact.Target != intake.ForceStartFenceOf(target) || fact.Root != intake.ForceStartFenceOf(root) {
		return refuse("FORCE_START_SUPERSEDED", "the target or owning root changed generation, tree, parent or tree run during preparation")
	}
	if !record.InWorkflow(*target) {
		return refuse("FORCE_START_OUTSIDE_WORKFLOW", "the issue is outside the Legion workflow")
	}
	if _, paused, err := a.readStallFloor(ctx, tx); err != nil {
		return nil, err
	} else if paused {
		return refuse("FORCE_START_PROJECT_PAUSED", "the project is paused")
	}
	var selfHoldStamp uint64
	for _, key := range []string{target.Key, target.Tree} {
		if a.catchingUpFor(key) {
			return refuse("FORCE_START_INTAKE_HELD", "the target or owning root is held for intake or boot catch-up")
		}
		blocked, stamp := a.forceStartHold(key, target.Key, fact.RequestSeq, request.LastSeq)
		if blocked {
			return refuse("FORCE_START_INTAKE_HELD", "the target or owning root is held for intake or boot catch-up")
		}
		if key == target.Key && stamp != 0 {
			selfHoldStamp = stamp
		}
	}
	heldBeforeStart := target.Phase == phase.Held && target.Hold != nil && target.Hold.From == phase.Admitted
	if heldBeforeStart && target.Hold.Reason == record.HoldTaskStopped {
		return refuse("FORCE_START_TASK_STOPPED", "the task is stopped before its first step")
	}
	if record.Continues(*target) || target.CarriesRun() && !heldBeforeStart || target.Awaiting != nil || target.ReleasedForWaitAt != nil || target.HandedOverFrom != "" {
		return refuse("FORCE_START_ALREADY_STARTED", "this run already has permission or started work; Force start is not a resume")
	}
	read, err := a.readPass(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, slot := range read.slots {
		if slot.Issue == target.Key {
			return refuse("FORCE_START_ALREADY_STARTED", "this run already holds an admission slot")
		}
	}
	judged, err := a.judge(ctx, tx, read)
	if err != nil {
		return nil, err
	}
	var selected *record.LineEntry
	for i := range judged.line {
		if judged.line[i].Issue.Key == fact.Issue {
			selected = &judged.line[i]
			break
		}
	}
	if selected == nil {
		for _, held := range record.HeldList(read.issues, record.OwnSlots(read.issues, read.slots), judged.line, judged.dropped, judged.judgedFacts) {
			if held.Issue == fact.Issue {
				return refuse("FORCE_START_"+strings.ToUpper(string(held.Reason)), fmt.Sprintf("the normal start prerequisite %s holds this issue%s", held.Reason, forceHeldBy(held.HeldBy)))
			}
		}
		return refuse("FORCE_START_NOT_ELIGIBLE", "the normal admission judgement offers no new start for this issue")
	}
	if selected.Kind != record.LineQueuedRoot && selected.Kind != record.LineFirstPhase {
		return refuse("FORCE_START_ALREADY_STARTED", "the normal candidate is returned or resumed work, not a new run")
	}
	if on := blockers.LineWaitsOn(judged.rows, *selected); len(on) != 0 {
		return refuse("FORCE_START_DISPATCH_BLOCKER", "unfinished dependencies hold this issue: "+strings.Join(on, ", "))
	}
	// No capHold, gateFor, promoteHolds or ordering walk: only this target's
	// ceiling and measured signals are bypassed. Every other judgement above is
	// the ordinary candidate judgement, made under the same fact lock.
	session := ""
	if request.Actor.Act != nil && request.Actor.Act.SessionProven {
		session = request.Actor.Act.Session
	}
	permit := record.RunPermit{Generation: target.Generation, GrantedAt: a.now().UTC(), Source: record.RunPermitForce, Owner: request.Actor.ID, Session: session}
	err = store.Savepoint(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return a.engine.StartTargetFact(ctx, tx, fact.Issue, func(ctx context.Context, tx pgx.Tx) error {
			_, refusal, err := a.startNewCandidate(ctx, tx, *selected, read.slots, read.issues, judged.rows, judged.judgedFacts, &permit)
			if err != nil {
				return err
			}
			if refusal != nil {
				return &forceNoStart{refusal}
			}
			current, err := a.store.Issue(ctx, tx, fact.Issue)
			if err != nil {
				return err
			}
			started, err := a.store.InitialStartQueued(ctx, tx, fact.Issue, target.Generation)
			if err != nil {
				return err
			}
			if current == nil || current.Phase == phase.Held || !started {
				message := "the initial task did not start; a required role or task prerequisite is unavailable"
				plan, err := a.store.Plan(ctx, tx, fact.Issue, target.Generation)
				if err != nil {
					return err
				}
				if plan != nil {
					for _, task := range plan.Tasks {
						if task.StoppedReason != "" {
							message += ": " + task.StoppedReason
						}
					}
				}
				return &forceNoStart{intake.ForceStartRefusal("FORCE_START_INITIAL_TASK_HELD", message)}
			}
			if !a.now().Before(request.Deadline) {
				return &forceNoStart{intake.ForceStartRefusal("FORCE_START_EXPIRED", "the request expired before the initial task decision")}
			}
			return nil
		})
	})
	if err != nil {
		var noStart *forceNoStart
		if errors.As(err, &noStart) {
			return finish(noStart.refusal)
		}
		return nil, err
	}
	if selfHoldStamp != 0 {
		key, stamp := target.Key, selfHoldStamp
		pg.OnCommit(ctx, func() {
			a.mu.Lock()
			if a.pending[key].stamp == stamp {
				delete(a.pending, key)
			}
			a.mu.Unlock()
		})
	}
	return finish(nil)
}

// forceStartHold says whether Reconcile's pending hold on key still blocks a Force start decision.
// When the daemon boots while an issue's own Force start request is already in the notification
// stream, Reconcile defers targetKey because Dispatch's last_seq advanced to that request's own
// sequence while the consumer has not yet acknowledged it. When the ordered durable stream then
// delivers that event (requestSeq == lastSeq) and Reconcile saw no later sequence on targetKey
// (0 < hold.summary.Seq <= lastSeq), every earlier event on targetKey has already been delivered
// in stream order and the hold is the request's own self-hold, not an unapplied later event.
// Every other hold — an owning root's hold, a zero-sequence hold, an out-of-band HTTP call before
// stream delivery, or a hold whose summary names a sequence above lastSeq — still refuses.
func (a *Admission) forceStartHold(key, targetKey string, requestSeq, lastSeq int64) (blocked bool, selfStamp uint64) {
	a.mu.Lock()
	hold, held := a.pending[key]
	a.mu.Unlock()
	if !held {
		return false, 0
	}
	if key == targetKey && requestSeq > 0 && requestSeq == lastSeq && hold.summary.Seq > 0 && hold.summary.Seq <= lastSeq {
		return false, hold.stamp
	}
	return true, 0
}

func forceHeldBy(keys []string) string {
	if len(keys) == 0 {
		return ""
	}
	return ": " + strings.Join(keys, ", ")
}
