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

// conflictAt is the phase a confirmed conflict of a pull request read on s (pullRequestScopeIn) is
// told and fenced at: where s's task stands (TaskScope.standsAt), never the issue's phase, which
// names the least finished task of a plan of several. That holds for the task's own pull request
// and for a link of the issue, which is read on the scope of the task that merges, whose agent
// works the issue's links (ofAgentTask). A run with no plan rows reads where the issue stands
// (record.StandsAt), its one task's standing.
func conflictAt(s TaskScope) phase.Phase {
	if s.walk.Stored {
		return s.standsAt()
	}
	return record.StandsAt(s.issue)
}

// conflictNoticePayload is the notice of pr's confirmed conflict: s's issue's generation and the
// phase the conflict is told at (conflictAt).
func conflictNoticePayload(s TaskScope, pr *record.PullRequest) record.ConflictDelivery {
	return record.ConflictDelivery{Generation: s.issue.Generation, Phase: conflictAt(s),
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

// conflictNoticeOwed says whether pr's confirmed conflict is owed a notice at the phase it is told
// at (conflictAt): no merge forward owed there stands open.
func conflictNoticeOwed(s TaskScope, pr *record.PullRequest) bool {
	if pr == nil || pr.State != record.PullRequestOpen || !record.InWorkflow(s.issue) || !classify.ConflictRound(*pr) {
		return false
	}
	_, asked := record.OwedMergeForward(*pr, s.issue, nil, conflictAt(s))
	return !asked
}

func architectConflictRole(role claim.Role) bool {
	return role == "" || role == claim.RoleArchitect
}

// conflictRecipientLeft keeps the task's claim fence when the phase alone is not enough:
// custom steps share a phase, and a takeover can change the architect without moving the task.
func conflictRecipientLeft(ctx context.Context, records record.Store, tx pgx.Tx, s TaskScope, at phase.Phase, owner claim.Token, runs []record.Run) (bool, error) {
	role := s.walk.endingRole(at)
	if architectConflictRole(role) {
		owns, err := record.ArchitectAbove(ctx, records, tx, owner, s.issue)
		return err == nil && !owns, err
	}
	if at != phase.Step {
		return false, nil
	}
	if runs == nil {
		var err error
		if runs, err = records.OpenRuns(ctx, tx, []string{s.issue.Key}); err != nil {
			return false, err
		}
	}
	worker, err := taskWorker(s, role, runs)
	return err == nil && owner != worker, err
}

// tellConfirmedConflict keeps a delivered notice with its owner. An undelivered notice can
// change hands if the task moves or a takeover displaces its architect.
func (e *Engine) tellConfirmedConflict(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	issue := s.issue
	if !conflictNoticeOwed(s, pr) {
		return nil
	}
	state := conflictNoticeOf(pr, issue.Generation)
	at := conflictAt(s)
	if state != nil && state.Delivered {
		return nil
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	if state != nil && state.Phase == at {
		left, err := conflictRecipientLeft(ctx, e.store, tx, s, at, state.Owner, runs)
		if err != nil || !left {
			return err
		}
	}
	if lingers, err := record.IssueTreeLingers(ctx, e.store, tx, issue); err != nil || lingers {
		return err
	}
	unnamable := e.logUnnamable(ctx, "workflow: could not address a conflict notice", "pullRequest", pr.Number)
	to := roleRecipient{issue: issue.Key, role: s.walk.endingRole(at), row: issue.Key}
	if architectConflictRole(to.role) {
		owner, err := e.owningArchitect(ctx, tx, issue)
		if err != nil {
			return err
		}
		to.issue, to.role = owner, claim.RoleArchitect
	} else {
		if to.worker, err = taskWorker(s, to.role, runs); err != nil {
			return unnamable(to, err)
		}
	}
	addressed, err := e.addressRoles(ctx, tx, issue.Project, []roleRecipient{to}, unnamable, nil)
	if err != nil || len(addressed) == 0 {
		return err
	}
	owner := addressed[0]
	notice := conflictNoticePayload(s, pr)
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

// ConflictNoticeAt judges the named pull request's own scope and the claim that works its step.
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
	if !conflictNoticeOwed(s, pr) || conflictAt(s) != notice.Phase || !matchesConflictNotice(pr, notice, token) {
		return nil, nil, nil
	}
	if left, err := conflictRecipientLeft(ctx, records, tx, s, notice.Phase, token, nil); err != nil || left {
		return nil, nil, err
	}
	issue = &s.issue
	if lingers, err := record.IssueTreeLingers(ctx, records, tx, *issue); err != nil || lingers {
		return nil, nil, err
	}
	return issue, pr, nil
}

// tellConflictAgain queues a notice for a launch that neither a pending row nor a prior
// delivery covers. The row end checks again in case ready arrived before that row ended. s is the
// scope of the task whose pull request pr is.
func tellConflictAgain(ctx context.Context, records record.Store, tx pgx.Tx, s TaskScope, pr *record.PullRequest,
	token claim.Token, launch uint64, now time.Time,
) error {
	issue := s.issue
	notice := conflictNoticePayload(s, pr)
	if !matchesConflictNotice(pr, notice, token) || launch <= pr.ConflictNotice.SentLaunch {
		return nil
	}
	if architectConflictRole(s.walk.endingRole(notice.Phase)) {
		if owns, err := record.ArchitectAbove(ctx, records, tx, token, issue); err != nil || !owns {
			return err
		}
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
			if ofAgentTask(pr, task, merging) && conflictNoticeOwed(s, &pr) {
				owed = append(owed, pr)
			}
		}
		if len(owed) == 0 {
			return nil
		}
		if lingers, err := record.IssueTreeLingers(ctx, e.store, tx, owner); err != nil || lingers {
			return err
		}
		for at := range owed {
			if err := tellConflictAgain(ctx, e.store, tx, s, &owed[at], token, fact.Launch, e.now()); err != nil {
				return err
			}
		}
		return nil
	}
	return e.architectConflictNotices(ctx, tx, owner, token, fact.Launch)
}

func (e *Engine) architectConflictNotices(ctx context.Context, tx pgx.Tx, owner record.Issue, token claim.Token, launch uint64) error {
	tree := owner.ManagingTree()
	if tree != owner.Tree {
		return nil
	}
	lifecycle := owner.LifecycleTree()
	if lingers, err := record.TreeLingers(ctx, e.store, tx, lifecycle); err != nil || lingers {
		return err
	}
	// Read managed issues before their workers join the receiving environment. Each notice
	// still belongs to the pull request's own task, not necessarily the task that merges.
	members, err := e.store.ReadManagement(ctx, tx, tree)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(members))
	for _, issue := range members {
		if issue.ManagingTree() == tree && record.InWorkflow(issue) {
			keys = append(keys, issue.Key)
		}
	}
	pulls, err := e.store.PullRequestSetsOf(ctx, tx, keys)
	if err != nil {
		return err
	}
	project, _ := token.Project()
	var byKey map[string]record.Issue
	var holdsRole func(claim.Token) bool
	for _, issue := range members {
		var planned bool
		checkedLinger := issue.LifecycleTree() == lifecycle
		var plan *record.StoredPlan
		for _, pr := range pulls[issue.Key] {
			state := conflictNoticeOf(&pr, issue.Generation)
			if state == nil {
				continue
			}
			reassign := state.Owner != token
			if reassign {
				slot, _ := state.Owner.Slot()
				if state.Delivered || slot != claim.Agent(claim.RoleArchitect) {
					continue
				}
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
			if !conflictNoticeOwed(s, &pr) {
				continue
			}
			if reassign {
				at := conflictAt(s)
				if state.Phase != at || !architectConflictRole(s.walk.endingRole(at)) {
					continue
				}
				if owns, err := record.ArchitectAbove(ctx, e.store, tx, state.Owner, issue); err != nil {
					return err
				} else if owns {
					continue
				}
				if byKey == nil {
					byKey = record.TreeByKey(members)
					if holdsRole, err = record.ArchitectRuns(ctx, e.store, tx, project, byKey); err != nil {
						return err
					}
				}
				if record.OwningIssue(project, byKey, issue, false, holdsRole) != owner.Key {
					continue
				}
			}
			if !checkedLinger {
				lingers, err := record.IssueTreeLingers(ctx, e.store, tx, issue)
				if err != nil {
					return err
				}
				if lingers {
					break
				}
				checkedLinger = true
			}
			if reassign {
				state.Owner = token
				if err := e.store.PutConflictNotice(ctx, tx, issue.Key, pr.Repo, pr.Number, *state); err != nil {
					return err
				}
			}
			if err := tellConflictAgain(ctx, e.store, tx, s, &pr, token, launch, e.now()); err != nil {
				return err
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
// its task's scope gives the phase its step stands at, as ConflictNoticeAt reads it.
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
			// An in-flight publish can reach the old owner while its assignment moves.
			// Keep the first actual delivery; the replacement row then no longer matches.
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
	if !conflictNoticeOwed(s, pr) {
		return nil
	}
	if lingers, err := record.IssueTreeLingers(ctx, records, tx, s.issue); err != nil || lingers {
		return err
	}
	return tellConflictAgain(ctx, records, tx, s, pr, token, current, now)
}
