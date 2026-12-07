package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// OpenUncountedRuns is the boot's one pass over the runs no start of this release counted. Each
// issue of the project that stands in a step whose runs are recorded, whose place has no run in the
// store — a run the release before this one started — or whose latest run the roll forward of a
// rollback marked uncounted — a run an earlier release started after the rollback — and whose run is
// open now (uncountedRunOpen: this release's end rule does not hold it over, its tree is not the
// operator's, and its generation started a run) gets an open run there
// (record.Store.OpenUncountedStep), with the claim and the moment its start would have named
// (upgradedStart). Each task of an issue's run is read on its own scope (scopes), each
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
// a boot that runs again opens nothing. It answers how many runs it opened. The daemon runs it at
// each boot, before any fact applies (internal/daemon's openUncountedRuns).
func (e *Engine) OpenUncountedRuns(ctx context.Context, tx pgx.Tx) (int, error) {
	issues, err := e.store.LiveIssues(ctx, tx, e.cfg.Project)
	if err != nil {
		return 0, err
	}
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	stored, err := e.store.Runs(ctx, tx, keys)
	if err != nil {
		return 0, err
	}
	counted := make(map[runAt]bool, len(stored))
	for _, row := range stored {
		if row.Mark != record.RunUncounted {
			counted[runAt{issue: row.Ref.Issue(), place: row.Ref.Place()}] = true
		}
	}
	read := func(key string) (*record.Issue, error) { return e.store.Issue(ctx, tx, key) }
	// No fact runs at the boot, so no linger is closed by one (mergeCanLand).
	booting := &factRuns{}
	opened := 0
	for _, issue := range issues {
		plan, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return 0, err
		}
		// The issue's experiment variant is read once, at the first run of it opened here.
		var drawn *record.StepExperiment
		drawnRead := false
		for _, s := range scopesOn(issue, plan) {
			s.attachRun(stored)
			view := s.issue
			step, ok := standingStep(s)
			if !ok || counted[runAt{issue: issue.Key, place: step.place}] {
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
			// A merge GitHub made before any merger started runs no step, so no run starts there
			// (startNamedStep) and the boot opens none; it writes the record of such a merge the
			// release before left in merging (recordUpgradedMerge).
			if agent == "" {
				if err := e.recordUpgradedMerge(ctx, tx, view, step); err != nil {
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
			place := record.TaskPlace{Kind: step.place.Kind, Position: step.place.Place}
			first, err := e.store.OpenUncountedStep(ctx, tx, s.taskID, place, record.RunStart{Claim: agent,
				StartedAt: startedAt, Record: func(ref record.StepRef) record.StepRecord {
					write := stepWrite(view, drawn, step.place, step.role, step.typ, string(agent), ref.Starts())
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
