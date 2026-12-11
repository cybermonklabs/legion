package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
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

// tellConfirmedConflict assigns the notice of the confirmed conflict of pr, the pull request of s's
// task, and queues its first row in one transaction. A notice that reached its owner does not move
// to a different phase. The notice goes to the role of the phase s's copy stands at, at the claim
// of that role's open run of s's task (taskWorkerOf), as mergeForward addresses its ask of the same
// pull request; a role with no open run of the task is told on its own claim. A phase that is the
// architect's, or that no role works, tells the architect that owns the issue. The claim told is
// the notice's owner (record.ConflictNoticeState.Owner), which a later launch of that agent is
// matched against (conflictNoticesAtLaunch). s's task is the pull request's own
// (record.PullRequest.Task): its callers read s on that pull request (mergeability, through
// issueOfPullRequest) or the pull request on s (mergeForwardOnEntry).
func (e *Engine) tellConfirmedConflict(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	issue := s.issue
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
	unnamable := e.logUnnamable(ctx, "workflow: could not address a conflict notice", "pullRequest", pr.Number)
	to := roleRecipient{issue: issue.Key, role: s.walk.endingRole(at), row: issue.Key}
	if to.role == "" || to.role == claim.RoleArchitect {
		owner, err := e.owningArchitect(ctx, tx, issue)
		if err != nil {
			return err
		}
		to.issue, to.role = owner, claim.RoleArchitect
	} else {
		var err error
		if to.worker, err = e.taskWorkerOf(ctx, tx, s, to.role); err != nil {
			return unnamable(to, err)
		}
	}
	addressed, err := e.addressRoles(ctx, tx, issue.Project, []roleRecipient{to}, unnamable, nil)
	if err != nil || len(addressed) == 0 {
		return err
	}
	owner := addressed[0]
	notice := conflictNoticePayload(issue, pr)
	pr.ConflictNotice = &record.ConflictNoticeState{Generation: notice.Generation, Head: notice.Head, Phase: at, Owner: owner.token}
	if err := e.store.PutConflictNotice(ctx, tx, issue.Key, pr.Repo, pr.Number, *pr.ConflictNotice); err != nil {
		return err
	}
	if queued, err := e.store.QueuedConflictNotice(ctx, tx, owner.issue, owner.token, notice); err != nil || queued {
		return err
	}
	return e.enqueue(ctx, tx, owner.issue, record.RoleMessage{Role: string(owner.token), Body: record.ConflictNotice(pr), Conflict: &notice})
}

func matchesConflictNotice(pr *record.PullRequest, notice record.ConflictDelivery, token claim.Token) bool {
	state := conflictNoticeOf(pr, notice.Generation)
	return pr.Repo == notice.Repo && pr.Number == notice.Number && pr.HeadSHA == notice.Head &&
		state != nil && state.Phase == notice.Phase && state.Owner == token
}

// ConflictNoticeAt fences a queued notice against the issue and pull request on each attempt. The
// pull request is the row the notice names by its repository and number (record.ConflictDelivery's
// Repo and Number), which must be of the issue keyed key, so the notice of a task that does not
// merge, of one repository's pull request and of a pull request the issue links is judged against
// its own row. The pull request's scope keeps the issue's standing unchanged (pullRequestScopeIn),
// so the notice is judged at the issue's phase, the same phase conflictNoticePayload records.
func ConflictNoticeAt(ctx context.Context, records record.Store, tx pgx.Tx, key string, notice record.ConflictDelivery, token claim.Token) (*record.Issue, *record.PullRequest, error) {
	issue, err := records.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Generation != notice.Generation {
		return nil, nil, err
	}
	pr, err := records.PullRequestRowByNumber(ctx, tx, notice.Repo, notice.Number)
	if err != nil || pr == nil || pr.Issue != key {
		return nil, nil, err
	}
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, nil, err
	}
	s, err := pullRequestScopeIn(*issue, stored, *pr)
	if err != nil {
		return nil, nil, err
	}
	issue = &s.issue
	if !record.InWorkflow(*issue) || record.StandsAt(*issue) != notice.Phase ||
		!conflictNoticeOwed(*issue, pr) || !matchesConflictNotice(pr, notice, token) {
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
// notice of that no row or earlier delivery covers (tellConflictAgain). token is the claim of the
// worker on a phase worker's ready's role's step, the claim of the open run the role works, which
// claimReady reads; an architect's ready passes none, and its claim is the architect's own token,
// which runs no step. A phase worker's notices are of the pull requests of owner's set
// (pullRequestSet) of the task of the run its claim runs (agentTask, on stored, the plan of owner's
// run): each of that task's, and where that task is the one that merges, each the issue links that
// no task holds (ofAgentTask).
func (e *Engine) conflictNoticesAtLaunch(ctx context.Context, tx pgx.Tx, owner record.Issue, stored *record.StoredPlan, fact intake.ClaimReady,
	token claim.Token,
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
		task, err := agentTask(ctx, e.store, tx, owner, stored, fact.Role, token)
		if err != nil {
			return err
		}
		s, ok := scopeOrNoPlan(owner, stored, task)
		if !ok {
			return nil
		}
		owner = s.issue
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
			if err := tellConflictAgain(ctx, e.store, tx, owner, &owed[at], token, fact.Launch, e.now()); err != nil {
				return err
			}
		}
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, owner.Tree); err != nil || lingers {
		return err
	}
	// An architect can own notices of any task of each issue in its tree, not only the task that
	// merges. Each notice is replayed on the scope of its own pull request.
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
		var planned bool
		var plan *record.StoredPlan
		for _, pr := range pulls[issue.Key] {
			state := conflictNoticeOf(&pr, issue.Generation)
			if state == nil || state.Owner != token {
				continue
			}
			if !planned {
				if plan, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
					return err
				}
				planned = true
			}
			s, err := pullRequestScopeIn(issue, plan, pr)
			if err != nil {
				return err
			}
			if conflictNoticeOwed(s.issue, &pr) {
				if err := tellConflictAgain(ctx, e.store, tx, s.issue, &pr, token, fact.Launch, e.now()); err != nil {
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
// pull request is the row the notice names by its repository and number and must belong to key;
// its scope keeps the issue's phase, as ConflictNoticeAt reads it.
func ConflictNoticeEnded(ctx context.Context, records record.Store, tx pgx.Tx, key string, notice record.ConflictDelivery,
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
			if err := records.PutConflictNotice(ctx, tx, key, pr.Repo, pr.Number, *pr.ConflictNotice); err != nil {
				return err
			}
		}
	}
	if current == 0 {
		return nil
	}
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	s, err := pullRequestScopeIn(*issue, stored, *pr)
	if err != nil {
		return err
	}
	issue = &s.issue
	if !conflictNoticeOwed(*issue, pr) {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, records, tx, issue.Tree); err != nil || lingers {
		return err
	}
	return tellConflictAgain(ctx, records, tx, *issue, pr, token, current, now)
}
