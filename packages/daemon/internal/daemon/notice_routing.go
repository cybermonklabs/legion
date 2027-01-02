package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

func (r *outbox) readVerificationCloseState(ctx context.Context, issue, result string) (dispatch.CloseState, error) {
	client, ok := r.dispatch.(interface {
		ReadVerificationCloseState(context.Context, string, string) (dispatch.CloseState, error)
	})
	if !ok {
		return dispatch.CloseState{}, errors.New("Dispatch client cannot read verification deliveries")
	}
	state, err := client.ReadVerificationCloseState(ctx, issue, result)
	if err != nil {
		return dispatch.CloseState{}, fmt.Errorf("read outstanding Verification checks of %s: %w", issue, err)
	}
	return state, nil
}

func (r *outbox) readOutstandingDeliveryChecks(ctx context.Context, issue string, trigger record.OutstandingDeliveryCheckRead) error {
	state, err := r.readVerificationCloseState(ctx, issue, trigger.Result)
	if err != nil {
		return err
	}
	if state.Issue != issue || state.State != "open" {
		return nil
	}
	if state.Verification == nil {
		if trigger.OnlyWithResult {
			return nil
		}
		return wait.Errorf("Dispatch has not yet supplied the verification deliveries of %s", issue)
	}
	matched := false
	for _, delivery := range state.Verification.Deliveries {
		if trigger.Result == "" && (delivery.MergeCommit != trigger.MergeCommit ||
			!strings.EqualFold(delivery.Repository, trigger.Repository) || delivery.PullRequest != trigger.PullRequest) {
			continue
		}
		matched = true
		if trigger.OnlyWithResult {
			if delivery.HasResult == nil {
				return wait.Errorf("Dispatch has not yet supplied the result coverage of %s#%d at %s", delivery.Repository, delivery.PullRequest, delivery.MergeCommit)
			}
			if !*delivery.HasResult {
				continue
			}
		}
		if err := queueOutstandingDeliveryChecks(ctx, r.pool, r.records, state, delivery, r.now(), r.wake); err != nil {
			return err
		}
	}
	if trigger.Result == "" && !matched && !trigger.OnlyWithResult {
		return wait.Errorf("Dispatch has not yet supplied delivery %s#%d at %s for %s", trigger.Repository, trigger.PullRequest, trigger.MergeCommit, issue)
	}
	return nil
}

func (r *outbox) verificationNoticeCurrent(ctx context.Context, issue, reason string) (bool, error) {
	state, err := r.readVerificationCloseState(ctx, issue, "")
	if err != nil {
		return false, err
	}
	if state.Issue != issue || state.State != "open" || state.Verification == nil || reason == "" {
		return false, nil
	}
	return slices.ContainsFunc(state.Verification.Deliveries, func(delivery dispatch.CloseVerificationDelivery) bool {
		return outstandingDeliveryNoticeReason(delivery) == reason
	}), nil
}

func (w *workflowRuntime) tellOutstandingDeliveryChecks(ctx context.Context, state dispatch.CloseState, repository string, pullRequest int, mergeCommit string) error {
	delivery := dispatch.CloseVerificationDelivery{Repository: repository, PullRequest: pullRequest, MergeCommit: mergeCommit}
	for _, blocker := range state.Blockers {
		if blocker.Rule != "CLOSE_CHECK_PENDING" && blocker.Rule != "CLOSE_CHECK_FAILED" {
			continue
		}
		for _, check := range blocker.Checks {
			if check.MergeCommit == mergeCommit && check.PullRequest == pullRequest && strings.EqualFold(check.Repository, repository) {
				delivery.Checks = append(delivery.Checks, dispatch.CloseOutstandingCheck{Check: check.Check, ResultID: check.ResultID})
			}
		}
	}
	return queueOutstandingDeliveryChecks(ctx, w.pool, w.records, state, delivery, w.clockNow(), w.wakeOutbox)
}

func outstandingDeliveryNoticeReason(delivery dispatch.CloseVerificationDelivery) string {
	if delivery.Repository == "" || delivery.MergeCommit == "" || len(delivery.Checks) == 0 {
		return ""
	}
	names := make([]string, 0, len(delivery.Checks))
	for _, check := range delivery.Checks {
		names = append(names, check.Check)
	}
	slices.Sort(names)
	pull := delivery.Repository
	if delivery.PullRequest > 0 {
		pull = fmt.Sprintf("%s#%d", pull, delivery.PullRequest)
	}
	return fmt.Sprintf("%s at %s still needs a passing result for %s.", pull, delivery.MergeCommit, strings.Join(slices.Compact(names), ", "))
}

func queueOutstandingDeliveryChecks(ctx context.Context, pool *store.Pool, records record.Store, state dispatch.CloseState,
	delivery dispatch.CloseVerificationDelivery, now time.Time, wake func(string, record.OutboxKind),
) error {
	reason := outstandingDeliveryNoticeReason(delivery)
	if state.State != "open" || reason == "" {
		return nil
	}
	keys := make([]string, 0, len(delivery.Checks))
	for _, check := range delivery.Checks {
		keys = append(keys, check.Check+"\x00"+check.ResultID)
	}
	slices.Sort(keys)
	const kind = record.ProductionVerificationEndedNotice
	source := fmt.Sprintf("%s/%s/%s/%d/%s", kind, state.Issue, strings.ToLower(delivery.Repository), delivery.PullRequest, delivery.MergeCommit)
	mark := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(slices.Compact(keys), "\x00"))))
	var queued bool
	err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		notice := record.Notice{Kind: kind, Role: claim.RoleArchitect, Reason: reason}
		row, err := record.NewOutboxRow(state.Issue, notice, now)
		if err != nil {
			return err
		}
		id, err := record.EnqueueMarkedVerificationNotice(ctx, tx, records, row, source, mark)
		queued = id != 0
		return err
	})
	if err == nil && queued {
		wake(state.Issue, record.OutboxKindNotice)
	}
	return err
}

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
	earlier   []record.OutboxRow
	phaseRead *closeWaitRead
	goalPlan  record.PlanVersion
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
	kept     *record.KeptDecisions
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
		if payload.Kind != record.ProductionVerificationEndedNotice {
			if tree.earlier, err = r.records.EarlierNotices(ctx, tx, tree.root.Key, row.ID); err != nil {
				return err
			}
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
			standing, err := r.keptAfterTakeBack(ctx, tx, *kept)
			if err != nil {
				return err
			}
			recomposed.kept = &standing
			gates, err := workflow.ReadKeptGates(ctx, tx, r.records, tree.root.Key, standing)
			if err != nil {
				return err
			}
			recomposed.decided, _ = workflow.KeptDecisionsTask(gates, r.gatedSteps, tree.root.Key, standing)
			recomposed.withheld = workflow.KeptApprovalWithheld(gates, r.gatedSteps, tree.root.Key, standing.KeptApproval)
		}
		return nil
	}); err != nil {
		return record.Issue{}, treeSnapshot{}, nil, fmt.Errorf("read the tree of notice row %d: %w", row.ID, err)
	}
	return issue, tree, recomposed, nil
}

func (r *outbox) keptAfterTakeBack(ctx context.Context, tx pgx.Tx, kept record.KeptDecisions) (record.KeptDecisions, error) {
	standing := record.KeptDecisions{KeptApproval: kept.KeptApproval}
	if kept.Approved > 0 {
		withdrawn, err := r.records.KeptApprovalWithdrawn(ctx, tx, "", kept.KeptApproval)
		if err != nil {
			return record.KeptDecisions{}, err
		}
		if withdrawn {
			standing.KeptApproval = record.KeptApproval{}
		}
	}
	for _, mark := range kept.Decisions {
		reopened, err := r.records.KeptAskReopened(ctx, tx, mark)
		if err != nil {
			return record.KeptDecisions{}, err
		}
		if !reopened {
			standing.Decisions = append(standing.Decisions, mark)
		}
	}
	return standing, nil
}

func (r *outbox) replaceCatchUpAfterTakeBack(ctx context.Context, row record.OutboxRow, queued record.Notice, first record.FirstPublish) (bool, error) {
	var pinned markedNotice
	if err := json.Unmarshal([]byte(first.Payload), &pinned); err != nil {
		return false, fmt.Errorf("read the saved catch-up of outbox row %d: %w", row.ID, err)
	}
	if !pinned.NamesKept() {
		return false, nil
	}
	kept := *pinned.CatchUp.Kept
	reopened, err := store.ReadOnly(ctx, r.pool, "check the saved catch-up for a reopened ask", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		standing, err := r.keptAfterTakeBack(ctx, tx, kept)
		return len(standing.Decisions) < len(kept.Decisions) || standing.Approved < kept.Approved, err
	})
	if err != nil || !reopened {
		return false, err
	}
	_, key := queued.Published(row.ID)
	err = r.writeSettlement(ctx, row.Issue, row.ID, func(ctx context.Context, tx pgx.Tx) error {
		told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
		if err != nil || told {
			return err
		}
		if err := record.LockCatchUps(ctx, tx, row.Issue); err != nil {
			return err
		}
		if err := r.recordOwedNotice(ctx, tx, row); err != nil {
			return err
		}
		if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
			return err
		}
		issue, err := r.records.Issue(ctx, tx, row.Issue)
		if err != nil || issue == nil {
			return err
		}
		successor, queuedLater, err := record.LaterCatchUpLaunch(ctx, tx, row.Issue, row.ID)
		if err != nil {
			return err
		}
		launches, err := r.records.ArchitectLaunches(ctx, tx, r.project, []string{row.Issue})
		if err != nil {
			return err
		}
		launch := max(queued.CatchUp.Launch, successor, launches[row.Issue])
		if queuedLater {
			return workflow.QueueKeptCatchUpBeside(ctx, tx, r.records, r.gatedSteps, *issue, launch, r.now().UTC())
		}
		relaunch := queued.CatchUp.Relaunch
		if issue.Generation != queued.CatchUp.Generation || launch != queued.CatchUp.Launch {
			relaunch = ""
		}
		return workflow.QueueCatchUp(ctx, tx, r.records, r.gatedSteps, *issue, launch, relaunch, r.now().UTC())
	})
	return true, err
}

// tellTakenBack tells architect each decision, and the approval kept for the root, that the catch-up of row
// named in first and that stopped standing after the catch-up's check read it: a person took the answer back,
// or Dispatch opened the ask again. The catch-up has said it, and a sent notice cannot be recalled. Dispatch
// tells the opening only to the sessions that it told the answer to, and here the daemon told it, so the
// daemon tells the opening too. What still stands is recorded as told to architect, so that the intake of a
// later take-back tells it (record.TellTakenBack). A catch-up that was not told, or that nobody read, tells
// nothing.
func (r *outbox) tellTakenBack(ctx context.Context, row record.OutboxRow, payload record.Notice, first record.FirstPublish, architect claim.Token) error {
	var pinned markedNotice
	if err := json.Unmarshal([]byte(first.Payload), &pinned); err != nil {
		return fmt.Errorf("read the sent catch-up of outbox row %d: %w", row.ID, err)
	}
	if !pinned.NamesKept() {
		return nil
	}
	_, key := payload.Published(row.ID)
	var opened record.KeptDecisions
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		opened = record.KeptDecisions{}
		told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
		if err != nil || !told {
			return err
		}
		if unread, err := r.records.Processed(ctx, tx, record.KeptUnreadSource, key); err != nil || unread {
			return err
		}
		opened, err = record.TellTakenBackOfCatchUp(ctx, tx, r.records, row.Issue, key, string(architect), *pinned.CatchUp.Kept, r.now())
		return err
	}); err != nil {
		return fmt.Errorf("tell %s that a decision the catch-up of outbox row %d named no longer stands: %w", architect, row.ID, err)
	}
	for _, mark := range opened.Decisions {
		r.log.Info("outbox catch-up named a decision that no longer stands: its architect is told", "row", row.ID, "issue", row.Issue,
			"architect", architect, "ref", mark.Ref, "decision", mark.Decision)
	}
	if opened.Approved > 0 {
		r.log.Info("outbox catch-up named an approval that no longer stands: its architect is told", "row", row.ID, "issue", row.Issue,
			"architect", architect, "step", opened.Step.OrSpec(), "artifact", opened.Artifact, "approved", opened.Approved)
	}
	return nil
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
		if !ok || notice.Kind == record.ProductionVerificationEndedNotice {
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
	if notice.CatchUp != nil || notice.Kind == record.OwnerStepNotice || notice.Kind == record.GoalCheckNotice ||
		notice.Kind == record.RefreshHeldNotice || notice.Kind == record.ProductionVerificationEndedNotice {
		return claim.NewToken(project, issue.Key, claim.RoleArchitect)
	}
	if (record.LaunchesFailing(notice) || record.DiesWithWork(notice)) && issue.Parent != nil {
		if _, ok := tree[*issue.Parent]; ok {
			return claim.NewToken(project, *issue.Parent, claim.RoleArchitect)
		}
	}
	return record.OwningArchitect(project, tree, issue, record.NoticeStartsAtParent(notice.Kind, notice.Role), runs)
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
	launches, deaths := record.LaunchesFailing(notice), record.DiesWithWork(notice)
	if !launches && !deaths || claim.IsTreeRoot(issue.Key, issue.Tree) {
		return false, nil
	}
	child, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
	if err != nil {
		return false, err
	}
	held, err := r.heldClaim(ctx, nil, child)
	if deaths {
		return held.State != "" && held.Budgets.Deaths == 0, err
	}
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
