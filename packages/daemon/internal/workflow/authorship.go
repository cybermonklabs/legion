package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// authorshipStart is the store snapshot shared by the gate, its fact and its repair sweep.
// Starts is the count before this start, not the count the new run will allocate.
type authorshipStart struct {
	read   record.StepAuthor
	starts int64
	runs   []record.Run
	heads  []string
	ready  bool
}

func needsAuthor(s TaskScope) bool {
	step, ok := s.walk.stepAt(s.walk.Place)
	return s.plan != nil && s.plan.TaskAttestations && ok && record.AttestingStep(step)
}

func (e *Engine) readAuthorship(ctx context.Context, tx pgx.Tx, s TaskScope) (authorshipStart, error) {
	candidate, err := placeClaim(s, s.walk.placePhase())
	if err != nil {
		return authorshipStart{}, err
	}
	starts, err := e.store.RunStarts(ctx, tx, s.taskID, s.walk.Place)
	if err != nil {
		return authorshipStart{}, err
	}
	runs, err := e.store.AllRuns(ctx, tx, s.issue.Key)
	if err != nil {
		return authorshipStart{}, err
	}
	rows, err := e.store.Phases(ctx, tx, s.issue.Key)
	if err != nil {
		return authorshipStart{}, err
	}
	heads, ready, fence := record.AuthorshipSnapshot(s.plan, rows, runs, starts, s.walk.Task, s.walk.Place.Position, s.walk.JoinAttempt, candidate)
	read := record.StepAuthor{Generation: s.issue.Generation, Task: s.walk.Task, Position: s.walk.Place.Position,
		Attempt: s.walk.JoinAttempt, Candidate: candidate, Fence: fence}
	return authorshipStart{read: read, starts: starts, runs: runs, heads: heads, ready: ready}, nil
}

// waitForAuthor gates a new attesting run before it reserves or starts any agent. A retry or an
// owed entry never comes through this door: it sends its existing run's entry and decision. A step
// that runs again beside its task's merge (TaskScope.rerun) writes no wait and keeps no waited start
// on the task, which stands at its merge: it queues the read once (record.Store.StepAuthorQueued)
// and waits, and the derive asks again at each settle (settleMergeRerun), the settle of the read's
// own fact among them (besideMergeAuthorRead).
func (e *Engine) waitForAuthor(ctx context.Context, tx pgx.Tx, s *TaskScope, begun record.WaitedStart) (bool, error) {
	if !needsAuthor(*s) {
		return false, nil
	}
	at, err := e.readAuthorship(ctx, tx, *s)
	if err != nil {
		return false, err
	}
	read := at.read
	task, _ := s.plan.TaskOf(read.Task)
	decision := task.AuthorDecision
	if !at.ready || decision == nil || decision.Position != read.Position || decision.Starts != at.starts ||
		decision.Candidate != read.Candidate || decision.Fence != read.Fence {
		// The screen reads the candidate's runs first: a candidate that ran no implementation step of
		// the tasks the judged change takes in authored none of it, whatever the heads, and no commit
		// is read (dispatch://INFRA-6539/comment/ad93994d-39ae-4fab-9b52-e4e47ba5f1ee: "No GitHub read
		// happens at all while the claim ran no such run"). Unavailable heads are not a known empty
		// change, so only a screen that needs a read of them is undecidable, with no read.
		result, _ := record.ScreenAuthorship(s.plan, read.Task, read.Position, read.Candidate, at.runs, at.heads)
		if !at.ready && result.Verdict == record.AuthorshipReadNeeded {
			result = record.AuthorshipResult{Verdict: record.AuthorshipUndecidable, Reason: "judged heads are unavailable"}
		}
		if result.Verdict == record.AuthorshipReadNeeded {
			if s.rerun == nil {
				if task.StepWait != record.StepWaitAuthor {
					since := e.now()
					if err := e.store.SetStepWait(ctx, tx, s.issue.Key, read.Generation, read.Task, record.StepWaitAuthor, &since); err != nil {
						return false, err
					}
				}
				if err := e.store.KeepWaitedStart(ctx, tx, s.issue.Key, read.Generation, read.Task, begun); err != nil {
					return false, err
				}
			}
			queued, err := e.store.StepAuthorQueued(ctx, tx, s.issue.Key, read)
			if err != nil || queued {
				return true, err
			}
			return true, e.enqueue(ctx, tx, s.issue.Key, read)
		}
		decision = &record.AuthorDecision{Position: read.Position, Starts: at.starts, Candidate: read.Candidate,
			Fence: read.Fence, Verdict: result.Verdict, Reason: result.Reason, DecidedAt: e.now()}
		if err := e.store.SetAuthorDecision(ctx, tx, s.issue.Key, read.Generation, read.Task, decision); err != nil {
			return false, err
		}
	}
	var fresh claim.Agent
	if decision.Verdict != record.AuthorshipNotAuthor {
		earlier, err := e.store.PlanStepsOf(ctx, tx, s.issue.Key)
		if err != nil {
			return false, err
		}
		held, err := e.store.KeyNames(ctx, tx, s.issue.Key)
		if err != nil {
			return false, err
		}
		claims, err := e.nameClaims(ctx, tx, s.issue)
		if err != nil {
			return false, err
		}
		fresh = record.FreshAgentName(s.walk.endingRole(s.walk.placePhase()), earlier, held, claims, at.runs)
		if err := e.store.SetStepAgent(ctx, tx, s.issue.Key, read.Generation, read.Task, read.Position, fresh); err != nil {
			return false, err
		}
	}
	// Refresh the effective claim and the hand-off, but do not screen that fresh claim again:
	// the run must keep the decision about the original candidate that required its replacement.
	if s.rerun != nil {
		*s, err = e.besideMergeScopeAgain(ctx, tx, *s)
	} else {
		*s, err = e.scopeAgain(ctx, tx, *s)
	}
	if err != nil {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: an attesting start applies its authorship decision", "issue", s.issue.Key,
		"task", read.Task, "position", read.Position, "candidate", decision.Candidate, "verdict", decision.Verdict,
		"reason", decision.Reason, "default_commit", decision.DefaultCommit, "fresh_agent", fresh)
	return false, nil
}

// stepAuthorRead mirrors taskJoined: a result belongs to one waiting start, and ending its wait
// and starting the step commit together. A second delivery finds no author wait and does nothing.
func (e *Engine) stepAuthorRead(ctx context.Context, tx pgx.Tx, fact intake.StepAuthorRead) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Generation != fact.Generation {
		return intake.Result{}, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return intake.Result{}, err
	}
	task, ok := stored.TaskOf(fact.Task)
	if ok && task.State == record.TaskRunning && task.Place.Kind == record.PlaceMerge {
		return intake.Result{}, e.besideMergeAuthorRead(ctx, tx, *issue, stored, task, fact)
	}
	if !ok || task.State != record.TaskRunning || task.StepWait != record.StepWaitAuthor || task.JoinAttempt != fact.Attempt ||
		task.Place.Kind != record.PlaceStep || task.Place.Position != fact.Position {
		return intake.Result{}, nil
	}
	merging, _ := stored.MergingTask()
	before := scopeOfTask(*issue, stored, task, merging)
	if !needsAuthor(before) || record.StartHeldByChildren(*issue, stored, task.Task, before.walk.placePhase()) {
		return intake.Result{}, nil
	}
	at, err := e.readAuthorship(ctx, tx, before)
	if err != nil {
		return intake.Result{}, err
	}
	role := before.walk.endingRole(before.walk.placePhase())
	if !at.ready || fact.Candidate != at.read.Candidate || fact.Fence != at.read.Fence {
		return intake.Result{}, e.start(ctx, tx, before, role, task.WaitedStart, taskPull{})
	}
	decision := &record.AuthorDecision{Position: fact.Position, Starts: at.starts, Candidate: fact.Candidate,
		Fence: fact.Fence, Verdict: fact.Verdict, Reason: fact.Reason, DefaultCommit: fact.DefaultCommit, DecidedAt: e.now()}
	if err := e.store.SetAuthorDecision(ctx, tx, issue.Key, issue.Generation, fact.Task, decision); err != nil {
		return intake.Result{}, err
	}
	if err := e.store.SetStepWait(ctx, tx, issue.Key, issue.Generation, fact.Task, record.StepWaitNone, nil); err != nil {
		return intake.Result{}, err
	}
	s, err := e.scopeAgain(ctx, tx, before)
	if err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.start(ctx, tx, s, role, task.WaitedStart, taskPull{})
}

// besideMergeAuthorRead is the authorship read of a start of a step of task, which stands at its
// merge, that runs again beside the merge (startMergeRerun): it keeps its decision where it is the
// read of the start the derive would make now — the merger held at the head the task's work stands
// at, no run again open, the earliest stale step at the fact's position, the task's join attempt and
// the same candidate and fence (readAuthorship) — and then the derive starts that step
// (settleMergeRerunOf). Any other read decides nothing, and the derive reads the authorship again.
// It writes no wait: the task waited for none.
func (e *Engine) besideMergeAuthorRead(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask,
	fact intake.StepAuthorRead) error {
	s, ok := scopeOn(issue, stored, task.Task)
	if !ok || !standsAtMerge(s) || task.JoinAttempt != fact.Attempt {
		return nil
	}
	s, err := scopeWithRun(ctx, e.store, tx, s)
	if err != nil {
		return err
	}
	pr, err := e.scopePullRequest(ctx, tx, s)
	if err != nil || pr == nil || pr.MergeRerun == nil || pr.MergeRerun.Stage != record.MergeRerunHeld || pr.MergeRerun.Head != task.JoinedHead {
		return err
	}
	if _, open, err := e.openBesideMerge(ctx, tx, s); err != nil || open {
		return err
	}
	evidence, err := e.store.Attestations(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	stale, found := staleStepPass(stored, task, evidence)
	if !found || stale.Position != fact.Position {
		return nil
	}
	rs := mergeRerunScope(s, record.TaskPlace{Kind: record.PlaceStep, Position: fact.Position},
		record.RunRerun{Cause: pr.MergeRerun.Cause, Head: pr.MergeRerun.Head}, record.StepRef{})
	if !needsAuthor(rs) {
		return nil
	}
	at, err := e.readAuthorship(ctx, tx, rs)
	if err != nil {
		return err
	}
	if at.ready && fact.Candidate == at.read.Candidate && fact.Fence == at.read.Fence {
		decision := &record.AuthorDecision{Position: fact.Position, Starts: at.starts, Candidate: fact.Candidate,
			Fence: fact.Fence, Verdict: fact.Verdict, Reason: fact.Reason, DefaultCommit: fact.DefaultCommit, DecidedAt: e.now()}
		if err := e.store.SetAuthorDecision(ctx, tx, issue.Key, issue.Generation, task.Task, decision); err != nil {
			return err
		}
	}
	return e.settleMergeRerunOf(ctx, tx, issue.Key, task.Task)
}

// authorAgain repairs a lost read-only outbox row through the same start door as taskJoined's
// joinAgain sweep. A start held on children or in a lingering tree stays held. A step that runs
// again beside its task's merge waits for no read (TaskScope.rerun), so this sweep does not visit
// it: SettleFact runs settleAttestations on every issue it hands this sweep, before it, and that
// derive (settleMergeRerun) reaches waitForAuthor, which queues again a read the store no longer holds.
func (e *Engine) authorAgain(ctx context.Context, tx pgx.Tx, keys []string) error {
	for _, key := range keys {
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			continue
		}
		lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
		if err != nil {
			return err
		}
		if lingers {
			continue
		}
		stored, err := e.store.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		if stored == nil {
			continue
		}
		merging, _ := stored.MergingTask()
		for _, task := range stored.Tasks {
			if task.State != record.TaskRunning || task.StepWait != record.StepWaitAuthor {
				continue
			}
			s := scopeOfTask(*issue, stored, task, merging)
			if record.StartHeldByChildren(*issue, stored, task.Task, s.walk.placePhase()) {
				continue
			}
			at, err := e.readAuthorship(ctx, tx, s)
			if err != nil {
				return err
			}
			queued, err := e.store.StepAuthorQueued(ctx, tx, key, at.read)
			if err != nil {
				return err
			}
			if queued {
				continue
			}
			if err := e.start(ctx, tx, s, s.walk.endingRole(s.walk.placePhase()), task.WaitedStart, taskPull{}); err != nil {
				return err
			}
		}
	}
	return nil
}
