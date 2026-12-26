package workflow

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func conflictAt(s TaskScope) phase.Phase {
	if s.walk.Stored {
		return s.standsAt()
	}
	return record.StandsAt(s.issue)
}

func conflictNoticePayload(s TaskScope, pr *record.PullRequest) record.ConflictDelivery {
	return record.ConflictDelivery{Generation: s.issue.Generation, Phase: conflictAt(s),
		Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA}
}

func conflictNoticeOf(pr *record.PullRequest, generation uint64) *record.ConflictNoticeState {
	state := pr.ConflictNotice
	if state == nil || state.Head != pr.HeadSHA || state.Generation != generation {
		return nil
	}
	return state
}

func conflictNoticeOwed(s TaskScope, pr *record.PullRequest) bool {
	return pr != nil && pr.State == record.PullRequestOpen && record.InWorkflow(s.issue) && classify.ConflictRound(*pr)
}

func conflictPullStillKept(ctx context.Context, records record.Store, tx pgx.Tx, s TaskScope, pr *record.PullRequest) (bool, error) {
	if pr.Linked || s.plan.HoldsBranch(s.issue, pr.Repo, pr.Branch) {
		return true, nil
	}
	// Unlinking removes the recorded row unless a task holds its branch. Keep
	// numbered own pulls in the issue repository, including older branches.
	if !record.HoldsPullRequest(&s.issue, pr, strings.EqualFold) {
		return false, nil
	}
	link, err := records.PullRequestLinkOf(ctx, tx, pr.Repo, pr.Number)
	return err == nil && (link == nil || link.Issue != s.issue.Key), err
}

func conflictStepLeft(s TaskScope, at phase.Phase, owner claim.Token, runs []record.Run) (bool, error) {
	if at != phase.Step {
		return false, nil
	}
	return conflictWorkerLeft(s, at, owner, runs)
}

func conflictWorkerLeft(s TaskScope, at phase.Phase, owner claim.Token, runs []record.Run) (bool, error) {
	role := s.walk.endingRole(at)
	if role == "" || role == claim.RoleArchitect {
		slot, _ := owner.Slot()
		return slot != claim.Agent(claim.RoleArchitect), nil
	}
	worker, err := taskWorker(s, role, runs)
	return err == nil && owner != worker, err
}

func (e *Engine) tellConfirmedConflict(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	issue := s.issue
	if !conflictNoticeOwed(s, pr) {
		return nil
	}
	if kept, err := conflictPullStillKept(ctx, e.store, tx, s, pr); err != nil || !kept {
		return err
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
		left, err := conflictStepLeft(s, at, state.Owner, runs)
		if err != nil || !left {
			return err
		}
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
	runs, err := records.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, nil, err
	}
	if left, err := conflictWorkerLeft(s, notice.Phase, token, runs); err != nil || left {
		return nil, nil, err
	}
	if !record.InWorkflow(s.issue) || conflictAt(s) != notice.Phase ||
		!conflictNoticeOwed(s, pr) || !matchesConflictNotice(pr, notice, token) {
		return nil, nil, err
	}
	if kept, err := conflictPullStillKept(ctx, records, tx, s, pr); err != nil || !kept {
		return nil, nil, err
	}
	issue = &s.issue
	if lingers, err := record.TreeLingers(ctx, records, tx, issue.Tree); err != nil || lingers {
		return nil, nil, err
	}
	return issue, pr, nil
}

func tellConflictAgain(ctx context.Context, records record.Store, tx pgx.Tx, s TaskScope, pr *record.PullRequest,
	token claim.Token, launch uint64, now time.Time,
) error {
	issue := s.issue
	notice := conflictNoticePayload(s, pr)
	if !matchesConflictNotice(pr, notice, token) || launch <= pr.ConflictNotice.SentLaunch {
		return nil
	}
	if kept, err := conflictPullStillKept(ctx, records, tx, s, pr); err != nil || !kept {
		return err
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
		if lingers, err := record.TreeLingers(ctx, e.store, tx, owner.Tree); err != nil || lingers {
			return err
		}
		for at := range owed {
			if err := tellConflictAgain(ctx, e.store, tx, s, &owed[at], token, fact.Launch, e.now()); err != nil {
				return err
			}
		}
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, owner.Tree); err != nil || lingers {
		return err
	}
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
			if conflictNoticeOwed(s, &pr) {
				if err := tellConflictAgain(ctx, e.store, tx, s, &pr, token, fact.Launch, e.now()); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func ofAgentTask(pr record.PullRequest, task, merging string) bool {
	return pr.Task == task || pr.Task == "" && task == merging
}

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
	if state != nil && delivered {
		reached := max(told, notice.SentLaunch)
		own := matchesConflictNotice(pr, notice, token)
		switch {
		case reached == 0:
		case own && reached > state.SentLaunch, !own && !state.Delivered:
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
	if lingers, err := record.TreeLingers(ctx, records, tx, s.issue.Tree); err != nil || lingers {
		return err
	}
	return tellConflictAgain(ctx, records, tx, s, pr, token, current, now)
}
