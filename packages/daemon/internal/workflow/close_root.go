package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const personRequestLabel = "person-request"

func (e *Engine) closeRoot(ctx context.Context, tx pgx.Tx, fact intake.CloseRoot) (intake.Result, error) {
	root, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || root == nil {
		return intake.Result{}, err
	}
	refusal, when, err := e.closeRootRefusal(ctx, tx, *root, fact)
	if err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	if err := e.store.DropStatusWrites(ctx, tx, root.Key); err != nil {
		return intake.Result{}, err
	}
	if when == intake.ClosedAfterMerge {
		if err := e.endCloseWait(ctx, tx, root); err != nil {
			return intake.Result{}, err
		}
	}
	if err := e.enqueue(ctx, tx, root.Key, record.CloseStatusWrite("done", root.Status, fact.Message(when), root.Generation)); err != nil {
		return intake.Result{}, err
	}
	if fact.Carrier != "" {
		if err := e.enqueue(ctx, tx, fact.Carrier, record.MessagePost{Body: fact.CarrierMessage()}); err != nil {
			return intake.Result{}, err
		}
	}
	root.Status = "done"
	return intake.Result{}, e.leave(ctx, tx, *root, "done", "its root architect (close_root)")
}

func (e *Engine) CloseRootRefusal(ctx context.Context, tx pgx.Tx, fact intake.CloseRoot) (*intake.Refusal, error) {
	root, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || root == nil {
		return nil, err
	}
	if refusal, err := e.requestRefusal(ctx, tx, fact); err != nil || refusal != nil {
		return refusal, err
	}
	refusal, _, err := e.closeRootRefusal(ctx, tx, *root, fact)
	return refusal, err
}

func (e *Engine) closeRootRefusal(ctx context.Context, tx pgx.Tx, root record.Issue, fact intake.CloseRoot) (*intake.Refusal, string, error) {
	if !claim.IsTreeRoot(root.Key, root.Tree) {
		return refused("ROOT_REQUIRED", fmt.Sprintf("%s is a child of %s. close_root ends a tree root.", root.Key, root.Tree)+" "+record.EndChildRule).Refusal, "", nil
	}
	if root.Lingers() || record.OutOfWorkflow(root.Status) {
		return refused("CLOSE_AFTER_PHASE_STARTED", fmt.Sprintf("%s is in phase %s with status %s: its tree is leaving the workflow already, so close_root changed nothing",
			root.Key, root.Phase, root.Status)).Refusal, "", nil
	}
	merged, err := e.mergedThisGeneration(ctx, tx, root)
	if err != nil {
		return nil, "", err
	}
	started, when := merged || !closableAtPhase(root.Phase), intake.ClosedBeforeFirstPhase
	var unread *intake.Refusal
	if !merged && root.Phase == phase.Held {
		if started, unread, err = e.heldWorkRan(ctx, tx, root, fact.Branches); err != nil {
			return nil, "", err
		}
		when = intake.ClosedBeforeWorkRan
	}
	var shown map[string]record.DispatchIssueRow
	if started || fact.Carrier != "" {
		if shown, err = e.dispatchCopies(ctx, tx, root.Key, fact.Carrier); err != nil {
			return nil, "", err
		}
	}
	if fact.Carrier != "" {
		if refusal, err := e.carrierRefusal(ctx, tx, root, fact.Carrier, shown); err != nil || refusal != nil {
			return refusal, "", err
		}
	}
	members, err := e.treeMembers(ctx, tx, root)
	if err != nil {
		return nil, "", err
	}
	if beneath := record.OpenBeneath(root, members); len(beneath) > 0 {
		hold := acceptanceHold{code: signOffChildInWorkflow, names: strings.Join(beneath, ", ")}
		refusal, _ := hold.refusal(root.Key)
		return refusal.Refusal, "", nil
	}
	held, err := e.acceptanceHeldOver(ctx, tx, root, members)
	if err != nil {
		return nil, "", err
	}
	if refusal, refuses := held.refusal(root.Key); refuses {
		return refusal.Refusal, "", nil
	}
	if fact.Carrier != "" {
		dependents, err := e.store.OpenDependents(ctx, tx, root.Project, root.Key)
		if err != nil {
			return nil, "", err
		}
		if len(dependents) > 0 {
			return dependentsOpen(root.Key, fact.Carrier, dependents), "", nil
		}
	}
	if !started {
		return unread, when, nil
	}
	var own *record.DispatchIssueRow
	if row, ok := shown[root.Key]; ok {
		own = &row
	}
	return e.startedCloseRefusal(ctx, tx, root, members, fact, merged, own)
}

func (e *Engine) startedCloseRefusal(ctx context.Context, tx pgx.Tx, root record.Issue, members []record.Issue, fact intake.CloseRoot,
	merged bool, shown *record.DispatchIssueRow,
) (*intake.Refusal, string, error) {
	code, state := "CLOSE_AFTER_PHASE_STARTED", fmt.Sprintf("%s is in phase %s", root.Key, root.Phase)
	if merged {
		code, state = "CLOSE_AFTER_MERGE", fmt.Sprintf("the work of %s merged", root.Key)
	}
	blocked := func(obstacle, remedy string) (*intake.Refusal, string, error) {
		return refused(code, fmt.Sprintf("%s, and %s, so close_root changed nothing. %s", state, obstacle, remedy)).Refusal, "", nil
	}
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return nil, "", err
	}
	inTurn, err := e.store.TreeWorkersInTurn(ctx, tx, project, root.Tree)
	if err != nil {
		return nil, "", err
	}
	if len(inTurn) > 0 {
		names := make([]string, len(inTurn))
		for i, token := range inTurn {
			names[i] = string(token)
		}
		return blocked(fmt.Sprintf("its worker %s began a turn and is still in it, which the close would stop", strings.Join(names, ", ")),
			"Close again once that turn ends.")
	}
	sets, err := e.store.PullRequestSetsOf(ctx, tx, treeKeys(root, members))
	if err != nil {
		return nil, "", err
	}
	if open := recordedOpenPullRequests(sets); len(open) > 0 {
		return blocked("pull request "+strings.Join(open, ", ")+" is open, which the close would leave behind",
			"Close it with your own App (gh pr close) unless its work should merge, then close again.")
	}
	if shown == nil {
		return blocked(fmt.Sprintf("the daemon holds no Dispatch copy of it yet to tell whether a person asked for it (the label %s)", personRequestLabel),
			"Close again once the daemon has read the issue.")
	}
	if slices.Contains(shown.Labels, personRequestLabel) {
		return blocked(fmt.Sprintf("it holds the label %s, so a person asked for it", personRequestLabel), "That person's done closes it.")
	}
	defects, err := e.store.OpenDefects(ctx, tx, root.Key)
	if err != nil {
		return nil, "", err
	}
	if len(defects) > 0 {
		ids := make([]string, len(defects))
		for i, defect := range defects {
			ids[i] = strconv.FormatInt(defect.ID, 10)
		}
		return blocked(fmt.Sprintf("its defect %s is open", strings.Join(ids, ", ")),
			"Withdraw each one you judge moot with its reason (withdraw_defect), then close again; a person's request ends only by that person's done.")
	}
	when := intake.ClosedWithNoPullRequest
	switch {
	case merged:
		when = intake.ClosedAfterMerge
	case fact.Carrier != "":
		when = intake.ClosedAfterWorkStarted
	default:
		var opened []string
		for _, key := range slices.Sorted(maps.Keys(sets)) {
			for _, pr := range sets[key] {
				opened = append(opened, fmt.Sprintf("%s#%d", pr.Repo, pr.Number))
			}
		}
		if len(opened) > 0 {
			return blocked(fmt.Sprintf("pull request %s of its tree was opened while none of its work merged, and the close names no carrier", strings.Join(opened, ", ")),
				"Name the open issue it folds into as the carrier, or ask a person, whose done closes it.")
		}
	}
	plan, err := e.store.Plan(ctx, tx, root.Key, root.Generation)
	if err != nil {
		return nil, "", err
	}
	branches := record.IssueBranches(root.Key, plan)
	read := branchesShown(fact.Branches)
	for _, branch := range branches {
		if _, ok := read[branch]; !ok {
			return branchesUnread(root, branch, branches), "", nil
		}
	}
	var open, unmerged []string
	for _, branch := range branches {
		got := read[branch]
		if len(got.OpenPullRequests) > 0 {
			numbers := make([]string, len(got.OpenPullRequests))
			for i, number := range got.OpenPullRequests {
				numbers[i] = fmt.Sprintf("#%d", number)
			}
			open = append(open, fmt.Sprintf("pull request %s is open on %s", strings.Join(numbers, ", "), branch))
		}
		if got.Unmerged() {
			unmerged = append(unmerged, got.Words())
		}
	}
	if len(open) > 0 {
		return blocked(strings.Join(open, ", and ")+", which the close would leave behind",
			"Close it with your own App (gh pr close) unless its work should merge, then close again.")
	}
	if len(unmerged) > 0 {
		return blocked(strings.Join(unmerged, ", and ")+", which the close would leave behind",
			"Merge that work or delete the branch, then close again.")
	}
	return nil, when, nil
}

func (e *Engine) dispatchCopies(ctx context.Context, tx pgx.Tx, keys ...string) (map[string]record.DispatchIssueRow, error) {
	rows, err := e.store.DispatchIssuesOf(ctx, tx, slices.DeleteFunc(keys, func(key string) bool { return key == "" }))
	if err != nil {
		return nil, err
	}
	shown := make(map[string]record.DispatchIssueRow, len(rows))
	for _, row := range rows {
		shown[row.Key] = row
	}
	return shown, nil
}

func (e *Engine) carrierRefusal(ctx context.Context, tx pgx.Tx, root record.Issue, carrier string, shown map[string]record.DispatchIssueRow) (*intake.Refusal, error) {
	invalid := func(format string, args ...any) *intake.Refusal {
		return refused("CLOSE_CARRIER_INVALID", fmt.Sprintf(format, args...)+"; close_root changed nothing").Refusal
	}
	row, copied := shown[carrier]
	switch {
	case carrier == root.Key:
		return invalid("%s cannot fold into itself: name the open issue it folds into", root.Key), nil
	case !claim.KeyOfProject(root.Project, carrier):
		return invalid("the carrier %s is not an issue of project %s, the project of %s: name an open issue of %s", carrier, root.Project, root.Key, root.Project), nil
	case !copied:
		return invalid("the daemon holds no Dispatch copy of the carrier %s: name an open issue of project %s, or close again once the daemon has read %s",
			carrier, root.Project, carrier), nil
	case row.Status == record.DoneStatus || row.Status == "icebox" || record.AcceptedStatus(row.Status):
		return invalid("the carrier %s is %s in Dispatch, so it is not open: name an open issue", carrier, row.Status), nil
	}
	recorded, err := e.store.Issue(ctx, tx, carrier)
	if err != nil || recorded == nil {
		return nil, err
	}
	if record.Lingering(*recorded, e.now()) || record.AcceptedStatus(recorded.Status) {
		return invalid("the daemon records the carrier %s as %s, closed or leaving the workflow, so it is not open: name an open issue", carrier, recorded.Status), nil
	}
	return nil, nil
}

func dependentsOpen(root, carrier string, dependents []string) *intake.Refusal {
	others := slices.DeleteFunc(slices.Clone(dependents), func(key string) bool { return key == carrier })
	var held, steps []string
	if len(others) > 0 {
		held = append(held, fmt.Sprintf("%s is blocked_by %s, and the done of %s would start them before %s, the issue it folds into, is done",
			strings.Join(others, ", "), root, root, carrier))
		steps = append(steps, fmt.Sprintf("Move each onto the carrier first: dispatch issue blocker add --issue <dependent> --blocked-by %s, then dispatch issue blocker remove --issue <dependent> --blocked-by %s",
			carrier, root))
	}
	if len(others) < len(dependents) {
		held = append(held, fmt.Sprintf("the carrier %s is blocked_by %s", carrier, root))
		steps = append(steps, fmt.Sprintf("Remove the carrier's own blocker rather than move it, since Dispatch refuses an issue blocked by itself: dispatch issue blocker remove --issue %s --blocked-by %s",
			carrier, root))
	}
	words := strings.Join(held, ", and ")
	return refused("CLOSE_DEPENDENTS_OPEN", strings.ToUpper(words[:1])+words[1:]+", so close_root changed nothing. "+strings.Join(steps, ". ")+"; then close again").Refusal
}

func treeKeys(root record.Issue, members []record.Issue) []string {
	keys := []string{root.Key}
	for _, member := range members {
		if member.Key != root.Key {
			keys = append(keys, member.Key)
		}
	}
	return keys
}

func recordedOpenPullRequests(sets map[string][]record.PullRequest) []string {
	var open []string
	for _, key := range slices.Sorted(maps.Keys(sets)) {
		for _, pr := range sets[key] {
			if pr.State == record.PullRequestOpen {
				open = append(open, fmt.Sprintf("%s#%d", pr.Repo, pr.Number))
			}
		}
	}
	return open
}

func branchesShown(read *intake.BranchesRead) map[string]intake.BranchRead {
	shown := map[string]intake.BranchRead{}
	if read != nil {
		for _, branch := range read.Branches {
			shown[branch.Branch] = branch
		}
	}
	return shown
}

func branchesUnread(root record.Issue, branch string, branches []string) *intake.Refusal {
	return refused(intake.CloseBranchesUnread, fmt.Sprintf("the close of %s read nothing of its branch %s on GitHub, which its plan names now (its branches: %s): "+
		"it started or came to be held, or its plan gained the branch, after the read. Nothing changed; close again", root.Key, branch, strings.Join(branches, ", "))).Refusal
}

func (e *Engine) endCloseWait(ctx context.Context, tx pgx.Tx, root *record.Issue) error {
	stored, err := storedWaitOf(*root)
	if err != nil {
		return err
	}
	now := e.now()
	stored.Closed = &now
	if err := putStoredWait(root, stored); err != nil {
		return err
	}
	root.NextChange = 0
	return e.WriteIssue(ctx, tx, *root)
}

func closeRootWriteAhead(recorded *record.Issue, fact intake.DispatchIssue) bool {
	return fact.DaemonActor && fact.Status == record.DoneStatus && recorded != nil && record.InWorkflow(*recorded)
}

func closableAtPhase(p phase.Phase) bool {
	return p == phase.Admitted || p == phase.AwaitingPerson
}

func (e *Engine) heldWorkRan(ctx context.Context, tx pgx.Tx, root record.Issue, held *intake.BranchesRead) (bool, *intake.Refusal, error) {
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return false, nil, err
	}
	claims, err := e.store.IssueClaims(ctx, tx, project, root.Key)
	if err != nil {
		return false, nil, err
	}
	if slices.ContainsFunc(claims, func(c record.IssueClaim) bool { return c.Turned && c.Role != claim.RoleArchitect }) {
		return true, nil, nil
	}
	sets, err := e.store.PullRequestSetsOf(ctx, tx, []string{root.Key})
	if err != nil {
		return false, nil, err
	}
	if slices.ContainsFunc(sets[root.Key], func(pr record.PullRequest) bool { return pr.State == record.PullRequestOpen }) {
		return true, nil, nil
	}
	plan, err := e.store.Plan(ctx, tx, root.Key, root.Generation)
	if err != nil {
		return false, nil, err
	}
	branches := record.IssueBranches(root.Key, plan)
	read := branchesShown(held)
	for _, branch := range branches {
		shown, ok := read[branch]
		if !ok {
			return false, branchesUnread(root, branch, branches), nil
		}
		if shown.Ahead > 0 || len(shown.OpenPullRequests) > 0 {
			return true, nil, nil
		}
	}
	return false, nil, nil
}
