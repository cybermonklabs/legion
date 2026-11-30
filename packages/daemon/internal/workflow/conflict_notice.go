package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func conflictNoticePayload(issue record.Issue, pr *record.PullRequest) record.ConflictDelivery {
	return record.ConflictDelivery{Generation: issue.Generation, Phase: record.StandsAt(issue),
		Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA}
}

// conflictNoticeOf ignores an assignment once the pull request leaves its head or generation.
func conflictNoticeOf(pr *record.PullRequest, generation uint64) *record.ConflictNoticeState {
	state := pr.ConflictNotice
	if state == nil || state.Head != pr.HeadSHA || state.Generation != generation {
		return nil
	}
	return state
}

func conflictNoticeOwed(issue record.Issue, pr *record.PullRequest) bool {
	if pr == nil || pr.State != record.PullRequestOpen || !record.InWorkflow(issue) || !classify.ConflictRound(*pr) {
		return false
	}
	_, asked := record.OwedMergeForward(*pr, record.StandsAt(issue))
	return !asked
}

// conflictNoticeRole is the role a confirmed conflict's notice is told to while issue stands at at:
// the worker of that phase, at step the role of the running step (record.Issue.RoleAt), and the
// architect where no worker holds the phase.
func conflictNoticeRole(issue record.Issue, at phase.Phase) claim.Role {
	if role := issue.RoleAt(at); role != "" && role != claim.RoleArchitect {
		return role
	}
	return claim.RoleArchitect
}

// conflictStepLeft says whether owner, the claim a notice of issue standing at at was addressed
// to, no longer works the step the notice is owed to there, at step alone: every step of a role
// the deployment defines runs as step, so there only the claim tells the addressee from the agent
// of the step now running, the claim of the worker on the running step's role (workerClaimOf, over
// issue's phases rows as phases reads them in tx), which the steps of one key make one claim, so a
// notice to that key's agent stays with it from one of its steps to the next. Where no worker holds
// the step the notice is the architect's, and an owner that is no architect's claim has left. In
// every other phase the phase says it, and this answers false.
func conflictStepLeft(ctx context.Context, phases record.PhaseReader, tx pgx.Tx, issue record.Issue, at phase.Phase, owner claim.Token) (bool, error) {
	if at != phase.Step {
		return false, nil
	}
	role := conflictNoticeRole(issue, at)
	if role == claim.RoleArchitect {
		_, agent, _ := owner.Cut()
		return agent != claim.Agent(claim.RoleArchitect), nil
	}
	worker, err := workerClaimOf(ctx, phases, tx, issue, role)
	if err != nil {
		return false, err
	}
	return owner != worker, nil
}

// tellConfirmedConflict assigns the notice and queues its first row in one transaction, to the
// claim of the worker on the role's step (addressRoles). A notice that reached its owner does not
// move to a different phase. One not yet delivered moves when the issue stands in another phase,
// or, at step, when the agent of another step runs there (conflictStepLeft): the phase stays step
// when the task moves from one step to the next.
func (e *Engine) tellConfirmedConflict(ctx context.Context, tx pgx.Tx, issue record.Issue, pr *record.PullRequest) error {
	if !conflictNoticeOwed(issue, pr) {
		return nil
	}
	state := conflictNoticeOf(pr, issue.Generation)
	at := record.StandsAt(issue)
	if state != nil && state.Delivered {
		return nil
	}
	if state != nil && state.Phase == at {
		if left, err := conflictStepLeft(ctx, e.store, tx, issue, at, state.Owner); err != nil || !left {
			return err
		}
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	role, owner := conflictNoticeRole(issue, at), issue.Key
	if role == claim.RoleArchitect {
		var err error
		owner, err = e.owningArchitect(ctx, tx, issue)
		if err != nil {
			return err
		}
	}
	addressed, err := e.addressRoles(ctx, tx, issue.Project, []roleRecipient{{issue: owner, role: role, row: issue.Key}},
		e.logUnnamable(ctx, "workflow: could not address a conflict notice", "pullRequest", pr.Number))
	if err != nil || len(addressed) == 0 {
		return err
	}
	to := addressed[0]
	notice := conflictNoticePayload(issue, pr)
	pr.ConflictNotice = &record.ConflictNoticeState{Generation: notice.Generation, Head: notice.Head, Phase: at, Owner: to.token}
	if err := e.store.PutConflictNotice(ctx, tx, issue.Key, *pr.ConflictNotice); err != nil {
		return err
	}
	if queued, err := e.store.QueuedConflictNotice(ctx, tx, to.issue, to.token, notice); err != nil || queued {
		return err
	}
	return e.enqueue(ctx, tx, to.issue, record.RoleMessage{Role: string(to.token), Body: record.ConflictNotice(pr), Conflict: &notice})
}

func matchesConflictNotice(pr *record.PullRequest, notice record.ConflictDelivery, token claim.Token) bool {
	state := conflictNoticeOf(pr, notice.Generation)
	return pr.Repo == notice.Repo && pr.Number == notice.Number && pr.HeadSHA == notice.Head &&
		state != nil && state.Phase == notice.Phase && state.Owner == token
}

// ConflictNoticeAt fences a queued notice against the issue and pull request on each attempt. At
// step a row whose addressee no longer works the running step is fenced as one whose phase the
// issue left (conflictStepLeft).
func ConflictNoticeAt(ctx context.Context, records record.Store, tx pgx.Tx, key string, notice record.ConflictDelivery, token claim.Token) (*record.Issue, *record.PullRequest, error) {
	issue, err := records.Issue(ctx, tx, key)
	if err != nil || issue == nil || !record.InWorkflow(*issue) || issue.Generation != notice.Generation || record.StandsAt(*issue) != notice.Phase {
		return nil, nil, err
	}
	if left, err := conflictStepLeft(ctx, records, tx, *issue, notice.Phase, token); err != nil || left {
		return nil, nil, err
	}
	pr, err := records.PullRequestRow(ctx, tx, key)
	if err != nil || !conflictNoticeOwed(*issue, pr) || !matchesConflictNotice(pr, notice, token) {
		return nil, nil, err
	}
	if lingers, err := record.TreeLingers(ctx, records, tx, issue.Tree); err != nil || lingers {
		return nil, nil, err
	}
	return issue, pr, nil
}

// tellConflictAgain queues a notice for a launch that neither a pending row nor a prior
// delivery covers. The row end checks again in case ready arrived before that row ended.
func tellConflictAgain(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, pr *record.PullRequest,
	token claim.Token, launch uint64, now time.Time,
) error {
	notice := conflictNoticePayload(issue, pr)
	if !matchesConflictNotice(pr, notice, token) || launch <= pr.ConflictNotice.SentLaunch {
		return nil
	}
	if queued, err := records.QueuedConflictNotice(ctx, tx, issue.Key, token, notice); err != nil || queued {
		return err
	}
	notice.SentLaunch = launch
	row, err := queuedRow(ctx, tx, records, issue.Key, record.RoleMessage{
		Role: string(token), Body: record.ConflictNotice(pr), Conflict: &notice,
	}, now)
	if err != nil {
		return err
	}
	return records.Enqueue(ctx, tx, row)
}

// conflictNoticesAtLaunch tells a launch of the claim fact names the confirmed conflicts it owns a
// notice of that no row or earlier delivery covers (tellConflictAgain). The claim is the ready's
// own (intake.ClaimReady.Claim), or, for a ready that names none, the claim of the worker on the
// ready's role's step (workerClaim), as claimReady reads it, so a keyed agent's launch is told the
// notices addressed to its claim whichever of its steps' roles the ready names.
func (e *Engine) conflictNoticesAtLaunch(ctx context.Context, tx pgx.Tx, owner record.Issue, fact intake.ClaimReady) error {
	if fact.Launch == 0 || !record.InWorkflow(owner) {
		return nil
	}
	token := fact.Claim
	if token == "" {
		var err error
		if token, err = e.workerClaim(ctx, tx, owner, fact.Role); err != nil {
			return err
		}
	}
	if fact.Role != claim.RoleArchitect {
		pr, err := e.store.PullRequestRow(ctx, tx, owner.Key)
		if err != nil || !conflictNoticeOwed(owner, pr) {
			return err
		}
		if lingers, err := record.TreeLingers(ctx, e.store, tx, owner.Tree); err != nil || lingers {
			return err
		}
		return tellConflictAgain(ctx, e.store, tx, owner, pr, token, fact.Launch, e.now())
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, owner.Tree); err != nil || lingers {
		return err
	}
	// The claim can own notices about other issues in its tree. Read their pull requests together.
	members, err := e.store.TreeIssues(ctx, tx, owner.Tree)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(members))
	for _, issue := range members {
		if record.InWorkflow(issue) {
			keys = append(keys, issue.Key)
		}
	}
	pulls, err := e.store.PullRequestsOf(ctx, tx, keys)
	if err != nil {
		return err
	}
	for _, issue := range members {
		if pr, ok := pulls[issue.Key]; ok && conflictNoticeOwed(issue, &pr) {
			if err := tellConflictAgain(ctx, e.store, tx, issue, &pr, token, fact.Launch, e.now()); err != nil {
				return err
			}
		}
	}
	return nil
}

// ConflictNoticeEnded records the confirmed recipient and catches a ready that arrived while
// the old row was still queued. The caller finishes the leased row under the same fact lock.
func ConflictNoticeEnded(ctx context.Context, records record.Store, tx pgx.Tx, key string, notice record.ConflictDelivery,
	token claim.Token, delivered bool, told, current uint64, now time.Time,
) error {
	issue, err := records.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Generation != notice.Generation {
		return err
	}
	pr, err := records.PullRequestRow(ctx, tx, key)
	if err != nil || pr == nil || pr.Repo != notice.Repo || pr.Number != notice.Number || pr.HeadSHA != notice.Head {
		return err
	}
	state := conflictNoticeOf(pr, notice.Generation)
	reached := launchReached(delivered, told, notice.SentLaunch)
	if state != nil && reached != 0 {
		own := matchesConflictNotice(pr, notice, token)
		switch {
		case own && reached > state.SentLaunch, !own && !state.Delivered:
			// The old owner may receive the notice while a phase move assigns a new row.
			// Only the assignment whose owner first received it remains eligible.
			pr.ConflictNotice = &record.ConflictNoticeState{Head: notice.Head, Generation: notice.Generation,
				Phase: notice.Phase, Owner: token, Delivered: true, SentLaunch: reached}
			if err := records.PutConflictNotice(ctx, tx, key, *pr.ConflictNotice); err != nil {
				return err
			}
		}
	}
	if current == 0 || !conflictNoticeOwed(*issue, pr) {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, records, tx, issue.Tree); err != nil || lingers {
		return err
	}
	return tellConflictAgain(ctx, records, tx, *issue, pr, token, current, now)
}
