package workflow

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// raiseEntry captures the entered place before afterStarts hands the observation to the runner.
// A later move in the same fact does not retarget the earlier observation.
func (e *Engine) raiseEntry(ctx context.Context, tx pgx.Tx, s TaskScope, kind coreworkflow.EntryKind) error {
	if !recordsSteps(s.issue) {
		return nil
	}
	entry := coreworkflow.EntryApplied{Generation: int64(s.issue.Generation), Kind: kind}
	if s.walk.Stored {
		entry.Task = s.walk.Task
		switch s.walk.Place.Kind {
		case record.PlaceStep:
			entry.Place = int64(s.walk.Place.Position)
		case record.PlaceRetro:
			entry.Place = int64(len(s.walk.Steps) + 1)
		case record.PlaceMerge:
			entry.Place = int64(len(s.walk.Steps) + 1)
			if !s.walk.RetroBesideMerge {
				entry.Place++
			}
		}
	} else {
		entry.Place = int64(slices.Index(s.walk.Line, record.PlacedAt(s.issue)) + 1)
	}
	if entry.Place == 0 {
		return nil
	}
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	// The fact's intake key and its count of occurrences name the entry. A fact with no intake key
	// (a sweep, the boot's reconcile, the outbox's settling, a fixture) names its entries by a nonce
	// of its own, not by its apply's outer key: that key, such as settle:<issue>, stays unspent and
	// every such fact reuses it, so a later distinct entry of the same task at the same place would
	// be answered as a repeat and carry no merge forward.
	identity, occurrence := intake.NextFactOccurrence(ctx)
	if occurrence == 0 {
		runs.entryOccurrence++
		occurrence = runs.entryOccurrence
		if runs.entryNonce == "" {
			runs.entryNonce = rand.Text()
		}
		identity = runs.entryNonce
	}
	key := fmt.Sprintf("entry:%s:%d:%d:%q:%d", identity, occurrence, entry.Generation, entry.Task, entry.Place)
	issue := s.issue.Key
	apply := func(ctx context.Context, tx pgx.Tx) error {
		return e.coreEvents.Entry(ctx, tx, issue, key, entry)
	}
	if afterStarts(ctx, issue, apply) {
		return nil
	}
	return apply(ctx, tx)
}

// entryScope keeps a terminal place on its own task's line even when that task is not the sink.
func entryScope(issue record.Issue, stored *record.StoredPlan, task string) (TaskScope, bool) {
	s, ok := scopeOrNoPlan(issue, stored, task)
	if ok && (s.walk.Place.Kind == record.PlaceMerge || s.walk.Place.Kind == record.PlaceRetro) && !s.walk.Merges {
		s.walk.Merges = true
		s.walk.walkLine(stored.RetroBesideMerge)
	}
	return s, ok
}

// EntryFacts reads the exact task's standing and workers after its start, not the triggering run's.
func (e *Engine) EntryFacts(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, entry coreworkflow.EntryApplied, into *coreworkflow.State) error {
	s, ok := entryScope(issue, stored, entry.Task)
	if !ok {
		return nil
	}
	var runs []record.Run
	if !s.walk.Stored {
		var err error
		runs, err = e.store.Runs(ctx, tx, []string{issue.Key})
		if err != nil {
			return err
		}
		if place, ok := s.walk.PlaceOf(record.PlacedAt(issue)); ok {
			for _, run := range runs {
				if run.Ref.Generation() == issue.Generation && run.Ref.Place() == place.StepPlace(s.walk.Task) {
					s.run = run.Ref
					break
				}
			}
		}
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || pr == nil {
		return err
	}
	current, h := s.standing()
	at := record.StandsAtOf(current, h)
	if s.walk.Stored {
		runs, err = e.store.Runs(ctx, tx, []string{issue.Key})
		if err != nil {
			return err
		}
	}
	var hold claim.Role
	if worker, reaches := record.MergeForwardWorker(record.MergeForwardHold, issue, runs, s.walk.Task, at); reaches {
		hold = worker
	}
	implementation, _ := implementationAgent(s.walk, at)
	workers := &into.EntryWorkers
	workers.RunningRole = string(issue.RunWorkerAt(nil, s.walk.Task, at))
	workers.LatestRunRole = string(issue.RunWorkerAt(runs, s.walk.Task, at))
	workers.ImplementationRole, workers.HoldRole = string(implementation), string(hold)
	into.EntryPullRequest = entryPull(pr)
	into.EntryForwardReadPresent = pr.ForwardRead != nil
	into.EntryCurrentPhase, into.EntryEffectivePhase = coreworkflow.Phase(current), coreworkflow.Phase(at)
	if hold != "" {
		// A missing worker is not an identity match. The writer reports it if an operation
		// actually needs that worker (for instance, withdrawing a removed role's ask).
		workerOf := func(role claim.Role) string {
			if role == "" {
				return ""
			}
			token, _ := mergeForwardAskedWorker(s, role, runs)
			return string(token)
		}
		workers.HoldClaim = workerOf(hold)
		workers.ImplementationClaim = workerOf(implementation)
		if at == phase.Merging {
			workers.MergerClaim = workerOf(claim.RoleMerger)
		}
		if pr.MergeForward != nil {
			workers.AskedClaim = workerOf(pr.MergeForward.Asked())
		}
	}
	if pr.MergeForward != nil && pr.MergeForward.Asked() == claim.RoleMerger && !into.Lingers {
		into.EntryReask, err = e.entryReask(ctx, tx, s, entry.Task, runs)
	}
	return err
}

func (e *Engine) entryReask(ctx context.Context, tx pgx.Tx, s TaskScope, task string, runs []record.Run) (coreworkflow.EntryReask, error) {
	issue := s.issue
	token, err := mergeForwardAskedWorker(s, claim.RoleMerger, runs)
	if err != nil {
		return coreworkflow.EntryReask{}, err
	}
	claimTask, run, ran, err := agentRun(ctx, e.store, tx, issue, s.plan, claim.RoleMerger, token)
	if s.plan == nil {
		run, ran, err = claimRun(ctx, e.store, tx, issue, token)
	}
	if err != nil {
		return coreworkflow.EntryReask{}, err
	}
	if claimTask != task && sharedMerger(s) {
		// The claim can be serving a sibling. That run names none of this entry's work;
		// look for the claim's prior run of the entering task, including an ended one.
		run, ran, err = e.store.LastRunOfRole(ctx, tx, issue.Key, issue.Generation, task, claim.RoleMerger)
		if err != nil {
			return coreworkflow.EntryReask{}, err
		}
		if ran {
			ran = run.Claim == token
		}
		claimTask = task
	}
	r := coreworkflow.EntryReask{Task: claimTask, Known: ran, Recipient: string(token)}
	s, ok := entryScope(issue, s.plan, claimTask)
	if !ok || s.walk.State == record.TaskLeft {
		r.Left = true
		return r, nil
	}
	var pr *record.PullRequest
	if ran {
		pr, err = e.store.PullRequestRowOfRun(ctx, tx, run.Ref)
	} else {
		var prs []record.PullRequest
		prs, err = e.store.TaskPullRequestRows(ctx, tx, issue.Key)
		pr = pullRequestOfTaskIn(prs, claimTask)
	}
	if err != nil {
		return r, err
	}
	at := s.standsAt()
	r.Effective, r.RunningRole = coreworkflow.Phase(at), string(issue.RunWorkerAt(runs, s.walk.Task, at))
	pr = e.issuesOwn(s, pr)
	r.Known = ran || pr != nil
	r.Row = entryPull(pr)
	if pr != nil && pr.MergeForward != nil && pr.MergeForward.Asked() != claim.RoleMerger {
		owner, _ := mergeForwardAskedWorker(s, pr.MergeForward.Asked(), runs)
		r.AskedClaim = string(owner)
	}
	return r, nil
}

func entryPull(pr *record.PullRequest) coreworkflow.PullRequest {
	if pr == nil {
		return coreworkflow.PullRequest{}
	}
	p := coreworkflow.PullRequest{Repo: pr.Repo, Number: int64(pr.Number), State: string(pr.State),
		Task: pr.Task, Head: pr.HeadSHA, ConflictingHead: pr.ConflictingHead}
	if ask := pr.MergeForward; ask != nil {
		p.MergeForward = coreworkflow.MergeForward{Head: ask.Head, Base: ask.Base, Role: string(ask.Role), Phase: coreworkflow.Phase(ask.Phase),
			Own: ask.Own, Landed: ask.Landed, Withdrawn: ask.Withdrawn}
	}
	return p
}
