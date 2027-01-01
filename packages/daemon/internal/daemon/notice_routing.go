package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func noticeSummary(kind record.NoticeKind, issue string) string {
	return string(kind) + noticeSummarySeparator + issue
}

func parseNoticeSummary(summary string) (record.NoticeKind, string, bool) {
	kind, issue, found := strings.Cut(summary, noticeSummarySeparator)
	return record.NoticeKind(kind), issue, found && kind != "" && issue != ""
}

const noticeSummarySeparator = " on "

const noticeOrigin = "daemon"

type markedNotice struct {
	record.Notice
	Origin string             `json:"origin"`
	Class  record.NoticeClass `json:"class"`
	Key    string             `json:"key"`
}

var errNoticeWaits = wait.New("the notice waits for its architect")

const noticeBehindRecheck = time.Second

var errNoticeUnroutable = errors.New("the notice has no architect to go to")

var errNoticeRowGone = errors.New("the notice row was deleted under its lease")

var errGoalCheckEnded = errors.New("the goal-check notice's opening no longer stands")

var errChildArchitectFailureEnded = errors.New("the child's architect failure no longer needs action")

type changesSuperseded struct{ approved int }

func (s changesSuperseded) Error() string {
	return fmt.Sprintf("the person approved version %d of the document after the changes request", s.approved)
}

func (r *outbox) stillOwed(ctx context.Context, tx pgx.Tx, row record.OutboxRow, payload record.OutboxPayload) error {
	leased, err := r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
	if err != nil {
		return err
	}
	if !leased {
		return errNoticeRowGone
	}
	request, asks := record.ChangesRequest(payload)
	if !asks {
		return nil
	}
	gates, err := r.records.GatesOf(ctx, tx, row.Issue)
	if err != nil {
		return err
	}
	if superseded := workflow.NoticeSuperseded(gates, r.gatedSteps, row.Issue, request, record.DecisionDesignChangesRequested); superseded != nil {
		return changesSuperseded{approved: superseded.By.Version}
	}
	return nil
}

type noticeRoute struct {
	project string
	root    record.Issue
	issues  map[string]record.Issue
	coming  map[claim.Token]bool
}

type treeSnapshot struct {
	noticeRoute
	earlier      []record.OutboxRow
	phaseRead    *closeWaitRead
	goalPlan     record.PlanVersion
	childFailure *record.ChildArchitectFailure
}

func closeWaitHolds(kind record.NoticeKind, issue record.Issue) (holds, judged bool) {
	switch kind {
	case record.CloseWaitStandingNotice:
		return issue.Phase == phase.Verifying, true
	case record.CloseWaitNoResultNotice:
		return record.InWorkflow(issue), true
	}
	return false, false
}

type closeWaitRead struct {
	holds  bool
	phase  phase.Phase
	status string
	at     time.Time
}

func (c closeWaitRead) fields() []any {
	return []any{"phase", c.phase, "status", c.status, "phase_read_at", c.at}
}

type recomposedCatchUp struct {
	tree     record.CatchUpTree
	reason   string
	decided  string
	withheld bool
}

func (r *outbox) readNoticeTree(ctx context.Context, row record.OutboxRow, payload record.Notice) (record.Issue, treeSnapshot, *recomposedCatchUp, error) {
	var issue record.Issue
	var tree treeSnapshot
	var recomposed *recomposedCatchUp
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.stillOwed(ctx, tx, row, payload); err != nil {
			return err
		}
		if payload.GoalCheck != nil {
			goal, err := r.records.GoalCheckOf(ctx, tx, row.Issue)
			if err != nil {
				return err
			}
			if goal == nil || goal.Opening != payload.GoalCheck.Opening {
				return errGoalCheckEnded
			}
		}
		var err error
		if issue, tree.noticeRoute, err = r.readNoticeRoute(ctx, tx, row.Issue, map[string]noticeRoute{}); err != nil {
			return err
		}
		tree.childFailure = payload.ChildArchitectFailure
		if legacyChildArchitectFailure(issue.Key, payload) {
			tree.childFailure, err = r.readLegacyChildArchitectFailure(ctx, tx, issue, row.CreatedAt, payload.Failure)
			if err != nil {
				return err
			}
		}
		if tree.childFailure != nil {
			if err := r.childArchitectFailureHolds(ctx, tx, issue, tree.root, tree.childFailure); err != nil {
				return err
			}
		}
		if payload.GoalCheck != nil {
			if tree.root.Key != row.Issue {
				return errGoalCheckEnded
			}
			plans, err := r.records.PlanVersionsInUse(ctx, tx, []string{row.Issue})
			if err != nil {
				return err
			}
			tree.goalPlan = plans[row.Issue]
		}
		if holds, judged := closeWaitHolds(payload.Kind, issue); judged {
			tree.phaseRead = &closeWaitRead{holds: holds, phase: issue.Phase, status: issue.Status, at: r.now().UTC()}
		}
		if tree.earlier, err = r.records.EarlierNotices(ctx, tx, tree.root.Key, row.ID); err != nil {
			return err
		}
		if payload.CatchUp == nil || row.FirstPublish != nil {
			return nil
		}
		state, reason, err := workflow.TreeCatchUp(ctx, tx, r.records, r.gatedSteps, issue)
		if err != nil {
			return err
		}
		recomposed = &recomposedCatchUp{tree: state, reason: workflow.CatchUpReason(payload.CatchUp.Relaunch, reason),
			decided: payload.CatchUp.Decided}
		if kept := payload.CatchUp.Kept; kept != nil {
			gates, err := workflow.ReadKeptGates(ctx, tx, r.records, tree.root.Key, *kept)
			if err != nil {
				return err
			}
			recomposed.decided, _ = workflow.KeptDecisionsTask(gates, r.gatedSteps, tree.root.Key, *kept)
			recomposed.withheld = workflow.KeptApprovalWithheld(gates, r.gatedSteps, tree.root.Key, kept.KeptApproval)
		}
		return nil
	}); err != nil {
		return record.Issue{}, treeSnapshot{}, nil, fmt.Errorf("read the tree of notice row %d: %w", row.ID, err)
	}
	return issue, tree, recomposed, nil
}

// Earlier workflow daemons gave their child-owner failure a fixed prefix. A named task launch has its
// own explanation and does not carry this form, even when its worker has the architect role.
func legacyChildArchitectFailure(issue string, notice record.Notice) bool {
	if notice.ChildArchitectFailure != nil || notice.Kind != "worker-died" || notice.Role != claim.RoleArchitect || notice.Claim != "" {
		return false
	}
	reason, found := strings.CutPrefix(notice.Reason, issue+"'s own architect failed")
	return found && (strings.HasPrefix(reason, "; its notices come to you") || strings.HasPrefix(reason, " at its acceptance,"))
}

func (r *outbox) readLegacyChildArchitectFailure(ctx context.Context, tx pgx.Tx, child record.Issue, queuedAt time.Time, failure *record.NoticeFailure) (*record.ChildArchitectFailure, error) {
	if failure == nil || failure.Cause == "" || child.Generation == 0 {
		return nil, errChildArchitectFailureEnded
	}
	token, err := record.OwnerClaim(child)
	if err != nil {
		return nil, err
	}
	held, err := r.heldClaim(ctx, tx, token)
	if err != nil {
		return nil, err
	}
	// The older notice carries no launch number. It can describe the current failure only if the
	// claim still holds that failure and the failure was already recorded when the notice was queued.
	if held.State != supervise.StateFailed || held.Generation == 0 || held.FailedAt.IsZero() ||
		held.FailedAt.After(queuedAt) || failure.Cause != string(held.FailureCause) || failure.Detail != held.Failure {
		return nil, errChildArchitectFailureEnded
	}
	return &record.ChildArchitectFailure{Generation: child.Generation, Launch: held.Generation}, nil
}

func (r *outbox) childArchitectFailureHolds(ctx context.Context, tx pgx.Tx, child, root record.Issue, failure *record.ChildArchitectFailure) error {
	if failure.Generation != child.Generation || !record.WantsChildArchitect(child) ||
		record.Stopped(root) || root.StoppedBy != "" {
		return errChildArchitectFailureEnded
	}
	token, err := record.OwnerClaim(child)
	if err != nil {
		return err
	}
	run, err := r.records.RoleRun(ctx, tx, token, child, claim.RoleArchitect)
	if err != nil {
		return err
	}
	held := run.Claim
	ownTreeFailure := held != nil && held.Tree == child.Key && held.State == supervise.StateFailed
	if held == nil || held.Tree != child.Tree && !ownTreeFailure || held.Launch != failure.Launch ||
		held.StopHolds() || workflow.ActingStop(run, root) != 0 {
		return errChildArchitectFailureEnded
	}
	if held.State == supervise.StateFailed {
		return nil
	}
	if held.State == supervise.StateLaunching {
		view := r.supervisedClaim(token)
		if view.Generation == failure.Launch && view.WakeWaiting != nil && view.WakeWaiting.Kind == supervise.WakeLaunchHeld {
			return nil
		}
	}
	return errChildArchitectFailureEnded
}

func (r *outbox) recheckChildArchitectParent(ctx context.Context, child, parent string, failure *record.ChildArchitectFailure) error {
	return store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, child)
		if err != nil {
			return err
		}
		if issue == nil || issue.Generation != failure.Generation || issue.Tree == "" {
			return errChildArchitectFailureEnded
		}
		root, err := r.records.Issue(ctx, tx, issue.Tree)
		if err != nil {
			return err
		}
		if root == nil {
			return errChildArchitectFailureEnded
		}
		if err := r.childArchitectFailureHolds(ctx, tx, *issue, *root, failure); err != nil {
			return err
		}
		if issue.Parent == nil || *issue.Parent != parent {
			return wait.Routine(wait.New("the child architect's failure waits for its new parent"))
		}
		return nil
	})
}

func (r *outbox) goalCheckPlanLink(ctx context.Context, issue string, plan record.PlanVersion) string {
	if plan.ArtifactID == "" {
		return ""
	}
	byID := fmt.Sprintf("`dispatch doc-read --issue %s --artifact %s --version %d`", issue, plan.ArtifactID, plan.Version)
	if r.dispatch == nil {
		return byID
	}
	metadata, err := r.dispatch.Approval(ctx, plan.ArtifactID)
	if err == nil && (metadata.IssueKey != issue || metadata.Slug == "") {
		err = fmt.Errorf("the plan document is on %q with slug %q", metadata.IssueKey, metadata.Slug)
	}
	if err != nil {
		r.log.Warn("outbox goal-check notice names its plan by id: Dispatch did not give the plan document's slug on its issue",
			"issue", issue, "artifact", plan.ArtifactID, "version", plan.Version, "error", err)
		return byID
	}
	return fmt.Sprintf("%s@v%d", dispatch.DocumentRef(issue, false, metadata.Slug), plan.Version)
}

func (r *outbox) readNoticeRoute(ctx context.Context, tx pgx.Tx, key string, routes map[string]noticeRoute) (record.Issue, noticeRoute, error) {
	if !claim.IsIssueKey(key) {
		return record.Issue{}, noticeRoute{}, fmt.Errorf("%w: %q is not an issue key", errNoticeUnroutable, key)
	}
	recorded, err := r.records.Issue(ctx, tx, key)
	if err != nil {
		return record.Issue{}, noticeRoute{}, err
	}
	if recorded == nil {
		return record.Issue{}, noticeRoute{}, fmt.Errorf("%w: workflow issue %s is not recorded", errNoticeUnroutable, key)
	}
	if recorded.Tree == "" {
		return record.Issue{}, noticeRoute{}, fmt.Errorf("%w: issue %s has no tree root", errNoticeUnroutable, key)
	}
	if route, ok := routes[recorded.Tree]; ok {
		return route.issues[key], route, nil
	}
	var route noticeRoute
	if route.project, err = claim.ProjectToken(recorded.Project); err != nil {
		return record.Issue{}, noticeRoute{}, fmt.Errorf("%w: %w", errNoticeUnroutable, err)
	}
	members, err := r.records.TreeIssues(ctx, tx, recorded.Tree)
	if err != nil {
		return record.Issue{}, noticeRoute{}, err
	}
	route.issues = record.TreeByKey(members)
	var ok bool
	if route.root, ok = route.issues[recorded.Tree]; !ok {
		return record.Issue{}, noticeRoute{}, fmt.Errorf("%w: the root %s of %s is not recorded", errNoticeUnroutable, recorded.Tree, key)
	}
	if route.coming, err = r.architectsComing(ctx, tx, route.project, route.issues); err != nil {
		return record.Issue{}, noticeRoute{}, err
	}
	routes[recorded.Tree] = route
	return route.issues[key], route, nil
}

func earlierNoticeFor(tree treeSnapshot, architect claim.Token, runs func(claim.Token) bool) (earlier int64, due time.Time, held bool) {
	for _, other := range tree.earlier {
		payload, err := record.DecodeOutboxPayload(other)
		if err != nil {
			continue
		}
		notice, ok := payload.(record.Notice)
		if !ok {
			continue
		}
		issue, ok := tree.issues[other.Issue]
		if !ok {
			continue
		}
		if owner, err := noticeArchitect(tree.project, tree.issues, issue, notice, runs); err == nil && owner == architect {
			if record.CatchUpIsHeld(other.NextAt) {
				return other.ID, time.Time{}, true
			}
			return other.ID, other.NextAt, false
		}
	}
	return 0, time.Time{}, false
}

func (r *outbox) waitForEarlierNotice(row record.OutboxRow, tree treeSnapshot, architect claim.Token, runs func(claim.Token) bool) error {
	if earlier, due, held := earlierNoticeFor(tree, architect, runs); earlier != 0 {
		if held {
			estimate := r.catchUps.estimate(earlier)
			if !estimate.After(r.now()) {
				estimate = r.now().Add(parkedWakeBound)
			}
			return r.parkedWait(estimate, fmt.Sprintf("%s's notice row %d waits behind its catch-up, row %d, which the wake pacing holds",
				architect, row.ID, earlier))
		}
		if soon := r.now().UTC().Add(noticeBehindRecheck); due.Before(soon) {
			return wait.Routine(wait.Until(soon, fmt.Sprintf("%s's notice row %d waits behind its row %d, which is due now",
				architect, row.ID, earlier)))
		}
		return wait.Until(due, fmt.Sprintf("%s's notice row %d waits behind its row %d, due at %s",
			architect, row.ID, earlier, due.Format(time.RFC3339)))
	}
	return nil
}

func noticeArchitect(project string, tree map[string]record.Issue, issue record.Issue, notice record.Notice, runs func(claim.Token) bool) (claim.Token, error) {
	if notice.ChildArchitectFailure != nil || legacyChildArchitectFailure(issue.Key, notice) {
		if issue.Parent == nil || *issue.Parent == issue.Key || tree[*issue.Parent].Key == "" {
			return "", nil
		}
		return claim.NewToken(project, *issue.Parent, claim.RoleArchitect)
	}
	if notice.CatchUp != nil || notice.Kind == record.OwnerStepNotice || notice.Kind == record.GoalCheckNotice ||
		notice.Kind == record.RefreshHeldNotice {
		return claim.NewToken(project, issue.Key, claim.RoleArchitect)
	}
	if record.LaunchesFailing(notice) && issue.Parent != nil {
		if _, ok := tree[*issue.Parent]; ok {
			return claim.NewToken(project, *issue.Parent, claim.RoleArchitect)
		}
	}
	fromParent := notice.Claim == "" && record.NoticeStartsAtParent(notice.Kind, notice.Role)
	return record.OwningArchitect(project, tree, issue, fromParent, runs)
}

func activeNoticeArchitect(tree map[string]record.Issue, runs func(claim.Token) bool) func(claim.Token) bool {
	return func(token claim.Token) bool {
		key, _ := token.IssueKey()
		ancestor, ok := tree[key]
		return ok && record.InWorkflow(ancestor) && runs(token)
	}
}

func holdsRole(held supervise.ClaimView) bool {
	return supervise.HoldsRole(held.State) && !held.Stopping
}

func (r *outbox) supervisedClaim(token claim.Token) supervise.ClaimView {
	machine, ok := r.supervisor.supervisedMachine(token)
	if !ok {
		return supervise.ClaimView{}
	}
	return machine.View()
}

func (r *outbox) heldClaim(ctx context.Context, tx pgx.Tx, token claim.Token) (supervise.ClaimView, error) {
	if r.supervisor == nil {
		return supervise.ClaimView{}, nil
	}
	if machine, ok := r.supervisor.supervisedMachine(token); ok {
		return machine.View(), nil
	}
	if r.supervisor.store == nil {
		return supervise.ClaimView{}, nil
	}
	var c supervise.Claim
	var found bool
	var err error
	if tx == nil {
		c, found, err = r.supervisor.store.ClaimOfProject(ctx, r.project, token)
	} else {
		c, found, err = r.supervisor.store.ClaimOfProjectTx(ctx, tx, r.project, token)
	}
	if err != nil {
		return supervise.ClaimView{}, fmt.Errorf("read held claim %s: %w", token, err)
	}
	if !found {
		return supervise.ClaimView{}, nil
	}
	return supervise.ClaimView{Claim: c}, nil
}

func (r *outbox) failedChildRecovered(ctx context.Context, project string, issue record.Issue, notice record.Notice) (bool, error) {
	if !record.LaunchesFailing(notice) || claim.IsTreeRoot(issue.Key, issue.Tree) {
		return false, nil
	}
	child, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
	if err != nil {
		return false, err
	}
	held, err := r.heldClaim(ctx, nil, child)
	return supervise.SaidReady(held.State), err
}

func (r *outbox) claimState(token claim.Token) supervise.ClaimState {
	return r.supervisedClaim(token).State
}

func (r *outbox) commentReviews() bool {
	return r.supervisor != nil && r.supervisor.deps.CommentReviews
}

func (r *outbox) architectsComing(ctx context.Context, tx pgx.Tx, project string, tree map[string]record.Issue) (map[claim.Token]bool, error) {
	return record.StartsComing(ctx, r.records, tx, project, tree, func(token claim.Token) bool {
		held := r.supervisedClaim(token)
		return record.SessionEnded(held.State, held.Session)
	})
}

func (r *outbox) ownerRuns(coming map[claim.Token]bool) func(claim.Token) bool {
	return func(token claim.Token) bool {
		held := r.supervisedClaim(token)
		return record.WalkHolds(holdsRole(held), held.State, held.Session, coming[token] || held.ProjectReleased())
	}
}

func (r *outbox) liveOwnerRuns(ctx context.Context, tx pgx.Tx, project string, tree map[string]record.Issue) (func(claim.Token) bool, error) {
	coming, err := r.architectsComing(ctx, tx, project, tree)
	if err != nil {
		return nil, err
	}
	return r.ownerRuns(coming), nil
}

func architectEnded(tree treeSnapshot, state supervise.ClaimState) string {
	if tree.root.Lingers() {
		return "its tree lingers or has closed"
	}
	if record.ClaimEnded(state) {
		return "its claim has failed or is not supervised"
	}
	return ""
}

func (r *outbox) architectComing(ctx context.Context, tree treeSnapshot, token claim.Token, state supervise.ClaimState) (bool, error) {
	if tree.root.Lingers() || !record.ClaimEnded(state) || r.pool == nil || r.records == nil {
		return false, nil
	}
	for _, issue := range tree.issues {
		owner, err := claim.NewToken(tree.project, issue.Key, claim.RoleArchitect)
		if err != nil || owner != token {
			continue
		}
		var coming bool
		err = store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			run, err := r.records.RoleRun(ctx, tx, token, issue, claim.RoleArchitect)
			if err != nil {
				return err
			}
			coming = run.StartQueued()
			return nil
		})
		if err != nil {
			return false, err
		}
		return coming || (state == "" && r.claimState(token) != ""), nil
	}
	return false, nil
}

func stoppedWithTree(lingers bool, held supervise.ClaimView) bool {
	return lingers && (!holdsRole(held) || supervise.RunsNothingState(held.State) && !held.ProjectReleased())
}
