package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// ownerStepWaitRefusal refuses an end of the owner's step while the merge forward pr holds is
// asked of the owner and stands, and that step waits for it: 409 OWNER_STEP_WAITS_FOR_MERGE_FORWARD,
// which records nothing, so the same end is taken once the ask ended and the step was told again.
// The ask stands while it is open (record.PullRequest.MergeForwardOpen) and owed where the task
// stands (record.MergeForwardOwedAt), whatever phase it was made in: an ask made in reviewing that
// the reviewer's approval carried into the owner's acceptance holds that acceptance as an ask made
// there does. The step is the owner's place on s, and neither its retro nor the implementation step
// where the merge is its agent's own work (MergeForward.Own). While the ask is open the owner's
// slot holds the implement App; ending the waiting step would record its review and move the task
// on as the App that authored the pull request. The owner's complete_step, sign_off and
// request_backward_move all read this rule. Only by, the agent actually asked for the merge, waits.
// An architect above the owner retains its direct acceptance acts.
func ownerStepWaitRefusal(s TaskScope, pr *record.PullRequest, by claim.Token) *intake.Refusal {
	if !ownerOfStep(s) || pr == nil || !pr.MergeForwardOpen() {
		return nil
	}
	owner, err := record.OwnerClaim(s.issue)
	m := pr.MergeForward
	if err == nil && by == m.Agent && m.Agent == owner && !m.Own && record.MergeForwardOwedAt(*m, s.issue, s.standsAt()) && s.walk.Place.Kind != record.PlaceRetro {
		return refused("OWNER_STEP_WAITS_FOR_MERGE_FORWARD", "your step waits while your slot acts for the open forward merge; finish the merge and report after Legion tells the step again; nothing was recorded").Refusal
	}
	return nil
}

// reviewedCommit is the commit an end of a review step that its verdict ends on s records as its
// reviewed commit - the owner's review step, the fresh agent of acceptance, or the reviewer of a
// task with no pull request - or a refusal that records nothing. It first refuses an end while the
// owner's own merge forward holds the step (ownerStepWaitRefusal). A place with no step, or a step
// of another type, returns no review commit. The record's merge forward has landed where landingOf
// answers a head:
// the landing a synchronize read, or the head the pull request merged at past the head asked. An
// explicit commit is kept as named unless that landing, or one of the record's earlier landings,
// replaced that head (replacedOwnerHead).
//
// A direct sign_off or request_backward_move that names no commit reads the nearest earlier
// step's HandoffCommit on the same task, never an explicit caller's evidence. Where the caller's
// recorded contract requires a commit (required), a landing or no such earlier commit refuses the
// call OWNER_COMMIT_REQUIRED, naming the landed head where there is one: only the caller knows
// which head it read. A caller whose contract permits omission records the pull request's current
// head after a landing. The sign-off (signOff, after every hold of the acceptance) and both direct
// moves read this before recording the review.
func (e *Engine) reviewedCommit(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, by claim.Token, commit string, direct, required bool) (string, *intake.Refusal, error) {
	if refusal := ownerStepWaitRefusal(s, pr, by); refusal != nil {
		return "", refusal, nil
	}
	step, found := record.StepAt(s.walk.Steps, s.walk.Place)
	if !found || step.Type != plan.TypeReview {
		return "", nil, nil
	}
	landing := landingOf(pr)
	landed := landing != ""
	if landed && commit != "" {
		m := pr.MergeForward
		for _, old := range m.Earlier {
			if old.Head == commit {
				return "", replacedOwnerHead(old.Head, old.Landed), nil
			}
		}
		if m.Head == commit {
			return "", replacedOwnerHead(m.Head, landing), nil
		}
	}
	if commit == "" && direct {
		rows, err := e.store.Phases(ctx, tx, s.issue.Key)
		if err != nil {
			return "", nil, err
		}
		commit = ownersReadCommit(s.walk, rows, s.walk.Place.Position)
		if required && (landed || commit == "") {
			message := "name commit, the full SHA you actually reviewed, or report with complete_step; nothing was recorded"
			if landed {
				message = "the forward merge landed at " + landing + "; " + message
			}
			return "", refused("OWNER_COMMIT_REQUIRED", message).Refusal, nil
		}
		if landed && !required {
			commit = pr.HeadSHA
		}
	}
	return commit, nil, nil
}

// ownersReadCommit is the commit the task of the review step at place (from 1) on w gave its agent
// to read: the HandoffCommit, spelled as a head is (reviewround.IsHead), of the nearest step before
// it whose phases row among rows holds one, each read by the one rule of a role's row at a step
// (record.PhaseRowAt: the row that step's runs wrote, else the role's row of no step that stands for
// it), "" where none does.
func ownersReadCommit(w Walk, rows []record.PhaseRow, place int) string {
	for n := min(place-1, len(w.Steps)); n >= 1; n-- {
		at := record.TaskPlace{Kind: record.PlaceStep, Position: n}
		row := record.PhaseRowAt(rows, claim.Role(w.Steps[n-1].Role), w.storedTask(), at, w.Steps, w.Merges, w.placePhase())
		if reviewround.IsHead(row.HandoffCommit) {
			return row.HandoffCommit
		}
	}
	return ""
}

// replacedOwnerHead is the refusal of a report at head, which the merge forward replaced with
// landed: HANDOFF_HEAD_MERGED_FORWARD, naming the head the caller must read before reporting again.
func replacedOwnerHead(head, landed string) *intake.Refusal {
	return refused("HANDOFF_HEAD_MERGED_FORWARD", fmt.Sprintf(
		"the forward merge replaced %s with %s; read and report the landed head; nothing was recorded", head, landed)).Refusal
}

// recordOwnersReview writes commit, the commit the owner's review step on s read, onto that
// step's row as both its reviewed head (recordReview), which its next run is told
// (namingTheReviewRound), and the commit its report carries (HandoffCommit), which the next step
// reads. Its caller has already judged that commit (reviewedCommit). Only a commit spelled
// as a head is (reviewround.IsHead) is written; another spelling leaves the row's commit unchanged.
// The row names the owner's architect claim, and keeps verdict and summary, with CompletedAt set
// only where either is given. The write runs in the move's transaction before its transition, so
// the row still belongs to the step the owner read. A place with no step or of another type writes
// nothing.
func (e *Engine) recordOwnersReview(ctx context.Context, tx pgx.Tx, s TaskScope, commit, verdict, summary string) error {
	step, found := record.StepAt(s.walk.Steps, s.walk.Place)
	if !found || step.Type != plan.TypeReview {
		return nil
	}
	row, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.Role(step.Role))
	if err != nil {
		return err
	}
	row.Claim = factClaim(s.issue, claim.RoleArchitect, "")
	row.Verdict, row.Summary, row.CompletedAt = verdict, summary, time.Time{}
	if verdict != "" || summary != "" {
		row.CompletedAt = e.now()
	}
	if reviewround.IsHead(commit) {
		run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, row.Role)
		if err != nil {
			return err
		}
		if err := recordReview(s.issue, &row, run.Entry.Entry, commit); err != nil {
			return err
		}
		row.HandoffCommit = commit
	}
	return e.store.PutPhase(ctx, tx, row)
}

// ownerReviewTask gives work the review-round history of the owner's review step on s: the row
// and entry of its own run (phaseRowIn, entryRunOn), and the other agent's review that this round
// reads (otherReviewForRound), passed through the same namingTheReviewRound as a worker's start.
// It changes nothing at a step not done by the owner, or at a step of another type. A later plan's
// row or another agent's history never stands in for the owner's own run. rows is the issue's
// phases rows where the caller read them in this transaction, nil for none, which it reads then.
func (e *Engine) ownerReviewTask(ctx context.Context, tx pgx.Tx, s TaskScope, work string, rows []record.PhaseRow) (string, error) {
	if !ownerOfStep(s) {
		return work, nil
	}
	step, found := record.StepAt(s.walk.Steps, s.walk.Place)
	if !found || step.Type != plan.TypeReview {
		return work, nil
	}
	role := claim.Role(step.Role)
	if rows == nil {
		var err error
		if rows, err = e.store.Phases(ctx, tx, s.issue.Key); err != nil {
			return "", err
		}
	}
	row := phaseRowIn(rows, s.issue, s.walk, role)
	run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, role)
	if err != nil {
		return "", err
	}
	other, err := otherReviewForRound(s.issue, s.at(), s.plan, rows, row)
	if err != nil {
		return "", err
	}
	return namingTheReviewRound(work, role, s.at(), s.plan, row, other, roundEntry(run)), nil
}
