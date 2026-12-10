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

// noticeRole is the role a conflict notice of an issue standing at at is assigned to: the phase's
// role (RoleFor), or the architect where the phase has none or is the architect's. It is the one
// rule of whose a notice is, which the assignment (tellConfirmedConflict) and every later send of
// the notice read (holdsNotice): the token a notice is addressed to is the claim of the worker on
// that role's step, whose slot names its agent (implementer-2, reviewer-2, a tester on the
// reviewer's step) and not the role, so no reader decides by the token.
func noticeRole(at phase.Phase) claim.Role {
	if role := RoleFor(at); role != "" {
		return role
	}
	return claim.RoleArchitect
}

// holdsNotice says whether a conflict notice of pr, of an issue standing at notice.Phase, waits
// for the end of the tree's wait on a person (hold): a notice whose role pushes does (noticeRole,
// pushesTo). A notice to the architect or the reviewer is told as ever, with no read of the wait.
func holdsNotice(ctx context.Context, records record.Store, tx pgx.Tx, hold PushHold, issue record.Issue, pr *record.PullRequest,
	notice record.ConflictDelivery, token claim.Token) (bool, error) {
	role := noticeRole(notice.Phase)
	if !pushesTo(role) {
		return false, nil
	}
	return hold.holds(ctx, records, tx, issue, "conflict notice", "role", role, "token", token, "pullRequest", pr.Number, "head", pr.HeadSHA)
}

// tellConfirmedConflict assigns the notice and queues its first row in one transaction.
// A notice that reached its owner does not move to a different phase. A notice to a role that
// pushes to the pull request (noticeRole, pushesTo) is neither assigned nor queued while the tree
// waits on a person (PushHold): the end of the wait reads the pull request again, and that read
// tells it (resumePushes). A notice to a role that pushes nothing, the architect or the reviewer,
// is told as ever.
func (e *Engine) tellConfirmedConflict(ctx context.Context, tx pgx.Tx, issue record.Issue, pr *record.PullRequest) error {
	if !conflictNoticeOwed(issue, pr) {
		return nil
	}
	state := conflictNoticeOf(pr, issue.Generation)
	at := record.StandsAt(issue)
	if state != nil && (state.Delivered || state.Phase == at) {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	role, owner := noticeRole(at), issue.Key
	if role == claim.RoleArchitect {
		var err error
		owner, err = e.owningArchitect(ctx, tx, issue)
		if err != nil {
			return err
		}
	} else if held, err := holdsNotice(ctx, e.store, tx, e.pushHold(), issue, pr, conflictNoticePayload(issue, pr), ""); err != nil || held {
		return err
	}
	addressed, err := e.addressRoles(ctx, tx, issue.Project, []roleRecipient{{issue: owner, role: role, row: issue.Key}},
		e.logUnnamable(ctx, "workflow: could not address a conflict notice", "pullRequest", pr.Number), nil)
	if err != nil || len(addressed) == 0 {
		return err
	}
	to := addressed[0]
	notice := conflictNoticePayload(issue, pr)
	pr.ConflictNotice = &record.ConflictNoticeState{Generation: notice.Generation, Head: notice.Head, Phase: at, Owner: to.token}
	if err := e.store.PutConflictNotice(ctx, tx, issue.Key, pr.Number, *pr.ConflictNotice); err != nil {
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

// ConflictNoticeAt fences a queued notice against the issue and pull request on each attempt. The
// pull request is the row the notice names by its repository and number (record.ConflictDelivery's
// Repo and Number), which must be of the issue keyed key, so the notice of a task that does not
// merge, and of a pull request the issue links, is judged against its own row. A notice whose role
// pushes (holdsNotice) is not delivered while the tree waits on a person (hold), so its row ends
// undelivered; the end of the wait sends it to the launch then current (resumePushes).
func ConflictNoticeAt(ctx context.Context, records record.Store, tx pgx.Tx, hold PushHold, key string, notice record.ConflictDelivery, token claim.Token) (*record.Issue, *record.PullRequest, error) {
	issue, err := records.Issue(ctx, tx, key)
	if err != nil || issue == nil || !record.InWorkflow(*issue) || issue.Generation != notice.Generation || record.StandsAt(*issue) != notice.Phase {
		return nil, nil, err
	}
	pr, err := records.PullRequestRowByNumber(ctx, tx, notice.Repo, notice.Number)
	if err != nil || pr == nil || pr.Issue != key || !conflictNoticeOwed(*issue, pr) || !matchesConflictNotice(pr, notice, token) {
		return nil, nil, err
	}
	if lingers, err := record.TreeLingers(ctx, records, tx, issue.Tree); err != nil || lingers {
		return nil, nil, err
	}
	if held, err := holdsNotice(ctx, records, tx, hold, *issue, pr, notice, token); err != nil || held {
		return nil, nil, err
	}
	return issue, pr, nil
}

// tellConflictAgain queues a notice for a launch that neither a pending row nor a prior
// delivery covers. The row end checks again in case ready arrived before that row ended. Nothing is
// queued for a notice whose role pushes while the tree waits on a person (hold, holdsNotice).
func tellConflictAgain(ctx context.Context, records record.Store, tx pgx.Tx, hold PushHold, issue record.Issue, pr *record.PullRequest,
	token claim.Token, launch uint64, now time.Time,
) error {
	notice := conflictNoticePayload(issue, pr)
	if !matchesConflictNotice(pr, notice, token) || launch <= pr.ConflictNotice.SentLaunch {
		return nil
	}
	if queued, err := records.QueuedConflictNotice(ctx, tx, issue.Key, token, notice); err != nil || queued {
		return err
	}
	if held, err := holdsNotice(ctx, records, tx, hold, issue, pr, notice, token); err != nil || held {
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
// notice of that no row or earlier delivery covers (tellConflictAgain). token is the claim of the
// worker on a phase worker's ready's role's step, and workers the read of the issue's phases rows
// that claim was read from, both of which claimReady reads; an architect's ready passes neither,
// and its claim is the architect's own token, whose row runs no step. A phase worker's notices are
// of the pull requests of owner's set (pullRequestSet) of the task whose running step its agent
// holds (agentTask, on stored, the plan of owner's run, and workers, which the architect's ready
// does not read): each of that task's, and where that task is the one that merges, each the issue
// links that no task holds (ofAgentTask).
func (e *Engine) conflictNoticesAtLaunch(ctx context.Context, tx pgx.Tx, owner record.Issue, stored *record.StoredPlan, fact intake.ClaimReady,
	token claim.Token, workers *stepWorkers,
) error {
	if fact.Launch == 0 || !record.InWorkflow(owner) {
		return nil
	}
	if token == "" {
		var err error
		if token, err = stepClaim(owner, owner.Key, fact.Role); err != nil {
			return err
		}
	}
	if fact.Role != claim.RoleArchitect {
		task, err := agentTask(ctx, e.store, tx, owner, stored, fact.Role, token, workers)
		if err != nil {
			return err
		}
		prs, err := e.pullRequestSet(ctx, tx, owner.Key)
		if err != nil {
			return err
		}
		var merging string
		if stored != nil {
			merging, _ = stored.MergingTask()
		}
		var owed []record.PullRequest
		for _, pr := range prs {
			if ofAgentTask(pr, task, merging) && conflictNoticeOwed(owner, &pr) {
				owed = append(owed, pr)
			}
		}
		if len(owed) == 0 {
			return nil
		}
		if lingers, err := record.TreeLingers(ctx, e.store, tx, owner.Tree); err != nil || lingers {
			return err
		}
		for at := range owed {
			if err := tellConflictAgain(ctx, e.store, tx, e.pushHold(), owner, &owed[at], token, fact.Launch, e.now()); err != nil {
				return err
			}
		}
		return nil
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
	pulls, err := e.store.PullRequestSetsOf(ctx, tx, keys)
	if err != nil {
		return err
	}
	for _, issue := range members {
		for at := range pulls[issue.Key] {
			pr := &pulls[issue.Key][at]
			if conflictNoticeOwed(issue, pr) {
				if err := tellConflictAgain(ctx, e.store, tx, e.pushHold(), issue, pr, token, fact.Launch, e.now()); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// ofAgentTask says whether pr, a pull request of an issue's set, is of the agent working task, of
// the plan whose task that merges is merging ("" for none, and for a run with no plan rows): a
// pull request of task (record.PullRequest.Task), and one no task holds, a link of the issue, for
// the agent of the task that merges, which works the issue's links. A run with no plan rows reads
// task "" and holds no task's pull request, so each of its set is its agent's.
func ofAgentTask(pr record.PullRequest, task, merging string) bool {
	return pr.Task == task || pr.Task == "" && task == merging
}

// ConflictNoticeEnded records the confirmed recipient and catches a ready that arrived while
// the old row was still queued. The caller finishes the leased row under the same fact lock. The
// pull request is the row the notice names by its repository and number, as ConflictNoticeAt
// reads it.
func ConflictNoticeEnded(ctx context.Context, records record.Store, tx pgx.Tx, hold PushHold, key string, notice record.ConflictDelivery,
	token claim.Token, delivered bool, told, current uint64, now time.Time,
) error {
	issue, err := records.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Generation != notice.Generation {
		return err
	}
	pr, err := records.PullRequestRowByNumber(ctx, tx, notice.Repo, notice.Number)
	if err != nil || pr == nil || pr.Issue != key || pr.Repo != notice.Repo || pr.Number != notice.Number || pr.HeadSHA != notice.Head {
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
			if err := records.PutConflictNotice(ctx, tx, key, pr.Number, *pr.ConflictNotice); err != nil {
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
	return tellConflictAgain(ctx, records, tx, hold, *issue, pr, token, current, now)
}
