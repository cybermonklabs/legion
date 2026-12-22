package record

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// StartedWait is what a started issue waits on and gives its admission slot back for
// (blockers.waitsOf, LineFacts.Waits): the Dispatch issues, by key, and the text of its workers'
// declared wait (LineFacts.DeclaredWait). The declared wait names no issue, so it is held apart
// from Issues, which every reader of a wait's issues reads as keys.
type StartedWait struct {
	Issues    []string
	WaitingOn string
}

// Waits says whether w names any wait at all.
func (w StartedWait) Waits() bool {
	return len(w.Issues) > 0 || w.WaitingOn != ""
}

// DeclaredWait is the declaration issue waits on (DeclaredWaits) while nothing it does beside its
// declared waits keeps a slot under the facts' rule (SlotRule.KeepsSlotAt): no start it owes and
// no running step whose run declared no wait stands in such a phase (declaredAtWork). A declared
// wait is its own task's, so one worker's wait gives the issue's slot back only while every other
// act that needs the slot waits too, and an act that needs the slot takes it back
// (DeclaredWaitReturns).
func (f LineFacts) DeclaredWait(issue Issue) (RunWait, bool) {
	declared, stands := f.DeclaredWaits[issue.Key]
	if !stands {
		return RunWait{}, false
	}
	rule := f.Rule.OrMain()
	for _, at := range f.declaredAtWork[issue.Key] {
		if rule.KeepsSlotAt(issue, at) {
			return RunWait{}, false
		}
	}
	return declared, true
}

// readDeclaredWaits is the declared-wait facts of one admission pass over issues
// (LineFacts.DeclaredWaits, LineFacts.declaredAtWork, LineFacts.DeclaredWaitReturns), with owed
// the starts the project owes (Store.OwedStarts). The declarations with no recorded end are one
// read of the project's (Store.WaitingRuns), each judged by WaitEndCause, since an end the fact's
// own transaction caused is recorded only when the fact settles (workflow's WaitReconciler); an
// issue keeps the first declaration of its own that stands, whose text the line shows, and the
// phases of what it does beside its declarations (atWorkBeside). The returns are read only where
// a release for its workers' declared waits alone (Issue.ReleasedForDeclaredWait) may no longer
// hold the issue: no declaration stands, or something it does beside them may keep a slot under
// the reader's rule. They are read from the latest runs of those issues (Store.Runs), each judged
// by returnsFromDeclaredWait, so an act beside a standing declaration takes the issue's row back.
// A release for an issue wait returns through no declaration: it waits for a free row. An issue
// that is not among issues reads none of them.
func readDeclaredWaits(ctx context.Context, tx pgx.Tx, store Store, project string, issues []Issue, owed []OwedStart,
) (map[string]RunWait, map[string][]phase.Phase, map[string]struct{}, error) {
	byKey := make(map[string]Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	open, err := store.WaitingRuns(ctx, tx, project)
	if err != nil {
		return nil, nil, nil, err
	}
	standing := make(map[string]RunWait)
	declaredAt := make(map[string]declaredRuns)
	for _, run := range open {
		issue, ours := byKey[run.Ref.Issue()]
		if !ours || run.Wait == nil {
			continue
		}
		cause, err := WaitEndCause(ctx, store, tx, issue, run)
		if err != nil {
			return nil, nil, nil, err
		}
		if cause != "" {
			continue
		}
		if _, kept := standing[issue.Key]; !kept {
			standing[issue.Key] = *run.Wait
			declaredAt[issue.Key] = declaredRuns{places: make(map[StepPlace]struct{}), claims: make(map[claim.Token]struct{})}
		}
		declaredAt[issue.Key].places[run.Ref.Place()] = struct{}{}
		declaredAt[issue.Key].claims[run.Claim] = struct{}{}
	}
	owedOf := make(map[string][]OwedStart)
	for _, start := range owed {
		if _, declares := standing[start.Issue]; declares {
			owedOf[start.Issue] = append(owedOf[start.Issue], start)
		}
	}
	beside := make(map[string][]phase.Phase)
	for key := range standing {
		if at := atWorkBeside(byKey[key], owedOf[key], declaredAt[key]); len(at) > 0 {
			beside[key] = at
		}
	}
	var released []string
	for _, issue := range issues {
		_, declares := standing[issue.Key]
		if _, works := beside[issue.Key]; issue.ReleasedForWaitAt != nil && issue.ReleasedForDeclaredWait && (!declares || works) {
			released = append(released, issue.Key)
		}
	}
	latest, err := store.Runs(ctx, tx, released)
	if err != nil {
		return nil, nil, nil, err
	}
	returns := make(map[string]struct{})
	for _, run := range latest {
		if issue := byKey[run.Ref.Issue()]; returnsFromDeclaredWait(issue, run) {
			returns[issue.Key] = struct{}{}
		}
	}
	return standing, beside, returns, nil
}

// returnsFromDeclaredWait says whether run gives issue back the row a release for its workers'
// declared waits alone took (Issue.ReleasedForDeclaredWait): run's declaration at the issue's
// generation ended at or after the release, or has no recorded end. A release for an issue wait
// returns through no declaration, whether one stood beside it or ended after it.
func returnsFromDeclaredWait(issue Issue, run Run) bool {
	if issue.ReleasedForWaitAt == nil || !issue.ReleasedForDeclaredWait || run.Wait == nil || run.Ref.Generation() != issue.Generation {
		return false
	}
	return run.Wait.EndedAt == nil || !run.Wait.EndedAt.Before(*issue.ReleasedForWaitAt)
}

// declaredRuns is where the runs of one issue whose workers declared a standing wait stand
// (Run.Ref.Place) and the claims they run on.
type declaredRuns struct {
	places map[StepPlace]struct{}
	claims map[claim.Token]struct{}
}

// atWorkBeside is the phase of each act of issue beside its declared runs: each start it owes
// (owed), which waits for its slot, that stands (OwedStart.Stands) at the issue's generation and
// is not of a claim whose worker declared the wait, since the resume of a waiting worker keeps
// its wait; and each running step it stands at (Issue.Running) that is not held and whose run at
// its own place (RunningStep.At) declared no wait. A step of a join stands at its own place, so
// the reviewer of tester+reviewer is at work while the tester waits. A step whose start waits for
// its agent, its join or an attestation is no running step: what it waits on is at work, or waits.
func atWorkBeside(issue Issue, owed []OwedStart, declared declaredRuns) []phase.Phase {
	var at []phase.Phase
	for _, start := range owed {
		if _, waits := declared.claims[start.Claim]; !start.Stands || start.Generation != issue.Generation || waits {
			continue
		}
		at = append(at, start.Phase)
	}
	for _, step := range issue.Running {
		if step.Held {
			continue
		}
		if _, waits := declared.places[step.At.StepPlace(step.Task)]; !waits {
			at = append(at, step.Phase)
		}
	}
	return at
}
