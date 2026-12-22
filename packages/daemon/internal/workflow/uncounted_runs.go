package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// OpenUncountedRuns is the boot's one pass over the runs no start of this release counted. Each
// issue of the project that stands in a step whose runs are recorded, whose place has no run in the
// store — a run the release before this one started — or whose latest run the roll forward of a
// rollback marked uncounted — a run an earlier release started after the rollback — and whose run is
// open now (uncountedRunOpen: this release's end rule does not hold it over, its tree is not the
// operator's, and its generation started a run) gets an open run there
// (record.Store.OpenUncountedStep), with the claim and the moment its start would have named
// (upgradedStart). Each task of an issue's run is read on its own scope (scopesOn), each
// task's step its own. So a member of a lingering or closed tree, and every issue of a tree whose
// root waits for the promotion that opens it — a root a hand-over carried in, and the members of a
// tree admitted again — get none. It queues no record: the run reaches Dispatch with its end,
// as an uncounted run's end does (endStep). A merge GitHub made before any merger started gets no
// run, as at its move into merging (startNamedStep): the boot writes the whole record of such a
// merge the release before left in merging, and nothing for one into another issue's branch
// (recordUpgradedMerge). From then on a run it opened is an open run like any other: the settle
// ends it (settleRuns), and the record names its claim (record.RunsAStepOn), so a fact that
// agent's request applies waits for the agent's stream first. A place whose latest run is open or
// ended is a run a start counted, or one a boot before this one opened, and stays as it stands, so
// a boot that runs again opens nothing. A step whose role or model the deployment no longer defines
// gets none either (Walk.lostWork): no agent of it can run, and the engine refused its start
// (refuseLostStart), so the task stands there with its start owed and no run. Nor does a step whose
// start the engine refused that way and the core still owes, whose role or model this deployment
// defines again (CoreEvents.Refused): no release started it, and the boot's fact starts it
// (booted's handBackRefusedStarts). Nor does any step of an issue held for its plan's tasks that no
// task needs (record.SinksHold): the version that ends the hold starts each task it leaves standing
// at a step with no open run (endSinksHold), the starts the hold deferred among them, and a step the
// release before started, which then starts again at its next entry. Nor does the step of a running
// task a later version gave a need it has not joined (record.PlanTask.JoinsNeeds): the engine holds
// that start until the need is done and the join has ended, and the core still owes it
// (heldForNeeds). It answers how many runs it opened. The daemon runs it at each boot, before any
// fact applies (internal/daemon's openUncountedRuns).
func (e *Engine) OpenUncountedRuns(ctx context.Context, tx pgx.Tx) (int, error) {
	ctx = pods.WithClaimRoles(ctx, e.claimRoles)
	issues, err := e.store.LiveIssues(ctx, tx, e.cfg.Project)
	if err != nil {
		return 0, err
	}
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	runs, err := e.store.Runs(ctx, tx, keys)
	if err != nil {
		return 0, err
	}
	counted := make(map[runAt]bool, len(runs))
	for _, row := range runs {
		if row.Mark != record.RunUncounted {
			counted[runAt{issue: row.Ref.Issue(), place: row.Ref.Place()}] = true
		}
	}
	read := func(key string) (*record.Issue, error) { return e.store.Issue(ctx, tx, key) }
	// No fact runs at the boot, so no linger is closed by one (mergeCanLand).
	booting := &factRuns{}
	opened := 0
	for _, issue := range issues {
		stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return 0, err
		}
		// An issue held for its plan's unrecorded needs gets no run: a step of it with no
		// run may be a start a fact made during the hold, which the core refused and the version
		// that ends the hold makes (giveStarts, endSinksHold), and an open run there would read as
		// that start made, so the version would start nothing and the start would be lost.
		if _, held := record.SinksHold(issue, stored); held {
			continue
		}
		// The issue's experiment variant is read once, at the first run of it opened here.
		var drawn *record.StepExperiment
		drawnRead := false
		for _, s := range scopesOn(issue, stored) {
			step, ok := standingStep(s)
			if !ok || counted[runAt{issue: issue.Key, place: step.place}] {
				continue
			}
			if row, found := stored.TaskOf(s.walk.Task); found && row.JoinsNeeds {
				continue
			}
			if _, _, lost := s.walk.lostWork(s.walk.taskPlaceOf(step.place), e.cfg.Deployment); lost {
				continue
			}
			refused, err := e.coreEvents.Refused(ctx, tx, issue.Key, s.walk.Task, s.walk.taskPlaceOf(step.place))
			if err != nil {
				return 0, err
			}
			if refused {
				continue
			}
			_, open, err := e.uncountedRunOpen(ctx, tx, booting, s, read)
			if err != nil {
				return 0, err
			}
			if !open {
				continue
			}
			agent, startedAt, err := e.upgradedStart(ctx, tx, s, step)
			if err != nil {
				return 0, err
			}
			// A merge with no agent has no run; the boot writes its record whole.
			if agent == "" {
				if err := e.recordUpgradedMerge(ctx, tx, issue, s.taskID, step); err != nil {
					return 0, err
				}
				continue
			}
			if !drawnRead {
				if drawn, err = e.variantOf(ctx, tx, issue.Key); err != nil {
					return 0, err
				}
				drawnRead = true
			}
			first, err := e.store.OpenUncountedStep(ctx, tx, s.taskID, step.place.TaskPlace(), record.RunStart{Claim: agent,
				StartedAt: startedAt, Record: func(ref record.StepRef) record.StepRecord {
					write := stepWrite(issue, drawn, step.place, step.role, step.typ, string(agent), ref.Starts())
					if !startedAt.IsZero() {
						write.StartedAt = new(startedAt)
					}
					return write
				}})
			if err != nil {
				return 0, err
			}
			// The pass read this place's row as missing or uncounted in this transaction, under the
			// lock every fact applies under, so the store opens it: a refusal is a broken read.
			if !first {
				return 0, fmt.Errorf("open the uncounted run of %s at %+v: the store holds it counted, which this pass read as not", issue.Key, step.place)
			}
			opened++
		}
	}
	return opened, nil
}
