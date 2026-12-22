package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Unlike sign-off, close_root ends the whole tree. Verifying children still
// have checks to run, and an unrecorded Dispatch child can still prevent the close.
// A root whose own work has merged closes on its checks or on a person's decision.
//
// The route writes done in Dispatch first, so Dispatch can refuse it for an open
// child of another project. The echo cannot close the tree: a worker may have
// started since the route checked, and only this fact can decide the close.
func (e *Engine) closeRoot(ctx context.Context, tx pgx.Tx, fact intake.CloseRoot) (intake.Result, error) {
	root, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || root == nil {
		return intake.Result{}, err
	}
	planOf := func() (*record.StoredPlan, error) { return e.store.Plan(ctx, tx, root.Key, root.Generation) }
	if refusal, err := e.closeRootRefusal(ctx, tx, *root, planOf, fact.Held); err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	if err := e.store.DropStatusWrites(ctx, tx, root.Key); err != nil {
		return intake.Result{}, err
	}
	if err := e.enqueue(ctx, tx, root.Key, record.CloseStatusWrite("done", root.Status, fact.Message(), root.Generation)); err != nil {
		return intake.Result{}, err
	}
	root.Status = "done"
	return intake.Result{}, e.leave(ctx, tx, *root, "done", "its root architect (close_root)")
}

// CloseRootRefusal is the refusal the root architect's close_root fact meets as the daemon records
// its root now, nil where the close is taken, and nil for an issue it does not record: the fences
// every architect's request meets (requestRefusal), then the hold of a root for its plan's
// unrecorded needs (sinksHeldCallOn, on the plan it reads once for the hold and the held root's
// branches alike), as the fact meets them in the same order (Engine.apply), then every refusal of
// closeRoot, read and never written, so the close_root route judges a close in a read-only
// transaction before it writes anything in Dispatch, and the fact judges it again in its own. So a
// root so held is answered PLAN_SINKS_HELD before its branches are read (api's refusedBeforeRead)
// and never a refusal of its open worker or pull request.
func (e *Engine) CloseRootRefusal(ctx context.Context, tx pgx.Tx, fact intake.CloseRoot) (*intake.Refusal, error) {
	root, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || root == nil {
		return nil, err
	}
	if refusal, err := e.requestRefusal(ctx, tx, fact); err != nil || refusal != nil {
		return refusal, err
	}
	stored, err := e.store.Plan(ctx, tx, root.Key, root.Generation)
	if err != nil {
		return nil, err
	}
	if refusal := e.sinksHeldCallOn(ctx, fact, *root, stored); refusal != nil {
		return refusal, nil
	}
	return e.closeRootRefusal(ctx, tx, *root, func() (*record.StoredPlan, error) { return stored, nil }, fact.Held)
}

// closeRootRefusal is CloseRootRefusal of root as the caller read it, branches being the route's
// read of the branches of a root it found held (intake.CloseRoot.Held), and planOf the plan of
// root's run at its generation, which only a held root's judgement reads (heldCloseRefusal): the
// plan its caller read already, or a read of it.
func (e *Engine) closeRootRefusal(ctx context.Context, tx pgx.Tx, root record.Issue, planOf func() (*record.StoredPlan, error), branches *intake.HeldRead) (*intake.Refusal, error) {
	if !claim.IsTreeRoot(root.Key, root.Tree) {
		return refused("ROOT_REQUIRED", fmt.Sprintf("%s is a child of %s. close_root ends a tree root.", root.Key, root.Tree)+" "+record.ChildCloseRule).Refusal, nil
	}
	waits, requester, err := e.CloseWaits(ctx, tx, root)
	if err != nil {
		return nil, err
	}
	if requester != "" {
		return refused("CLOSE_AFTER_MERGE", fmt.Sprintf("Only %s's own close or a merged pull request ends the change on %s.", requester, root.Key)).Refusal, nil
	}
	if waits || record.OnNextChange(root) {
		return refused("CLOSE_AFTER_MERGE", fmt.Sprintf("%s has a close that waits for its checks or a person's decision. "+
			"Withdraw each defect you judge moot with its reason, or ask a person to close it. "+
			"A check you judge wrong goes into a new version of the Verification document that a person approves.", root.Key)).Refusal, nil
	}
	// The route checks refusals the record can decide before it reads branches from GitHub.
	leaving := record.OutOfWorkflow(root.Status)
	var unread *intake.Refusal
	if root.Phase == phase.Held && !leaving {
		refusal, err := e.heldCloseRefusal(ctx, tx, root, planOf, branches)
		if err != nil {
			return nil, err
		}
		if refusal != nil && refusal.Code != intake.CloseBranchesUnread {
			return refusal, nil
		}
		unread = refusal
	} else if !closableAtPhase(root.Phase) || leaving {
		return refused("CLOSE_AFTER_PHASE_STARTED", fmt.Sprintf("%s is in phase %s with status %s; close_root ends a tree only while its root has started no phase — at admitted, whether or not it holds its slot, or waiting on a person — or is held with none of its work run, and a tree past that, or one already leaving, ends through its workflow or a human", root.Key, root.Phase, root.Status)).Refusal, nil
	}
	members, err := e.treeMembers(ctx, tx, root)
	if err != nil {
		return nil, err
	}
	if beneath := record.OpenBeneath(root, members); len(beneath) > 0 {
		return refused(signOffChildInWorkflow, fmt.Sprintf("%s is not closed while these issues beneath it are still in the workflow: %s. "+
			"Closing it would stop the tree during their work. Close the tree again when each of them has left the workflow. %s",
			root.Key, strings.Join(beneath, ", "), endChildrenFirst("close"))).Refusal, nil
	}
	open, err := e.childrenOpen(ctx, tx, root, members)
	if err != nil {
		return nil, err
	}
	if len(open) != 0 {
		return refused(signOffChildOpen, fmt.Sprintf("%s is not closed while these Dispatch children of it are open: %s. "+
			"A parent closes after its children, and a child that was never released holds the close until it is done or in icebox: close the tree again once none of them is open. "+
			"%s A child that runs as a tree of its own is moved by its own architect or a person. %s",
			root.Key, openChildNames(open), otherProjectChild, endChildrenFirst("close"))).Refusal, nil
	}
	return unread, nil
}

// closeRootWriteAhead says whether fact is the event of a close_root's own done write that the
// daemon has not recorded as a close: the daemon wrote it (intake.DispatchIssue.DaemonActor), and
// the record still holds the issue in the workflow (record.InWorkflow). Every other done the
// daemon writes, a close status row, is queued by a fact that took the issue out of the workflow
// first. The route writes the done before the close's fact, and writes back the status it replaced
// when that fact is refused, so the event is no departure: left on it, a tree whose first phase
// started after the route's judgement would be closed with no refusal, and the write back, which
// writes nothing over an issue out of the workflow, could not undo it.
func closeRootWriteAhead(recorded *record.Issue, fact intake.DispatchIssue) bool {
	return fact.DaemonActor && fact.Status == record.DoneStatus && recorded != nil && record.InWorkflow(*recorded)
}

// closableAtPhase says whether a root at this phase has started no phase of its tree, which is
// what close_root ends. Both are states a root sits in with its design gate unanswered.
func closableAtPhase(p phase.Phase) bool {
	return p == phase.Admitted || p == phase.AwaitingPerson
}

// heldCloseRefusal judges close_root of root, a held root in the workflow, nil where the close is
// taken: where none of its work ran, so the close loses nothing. It is refused, as a tree past its
// first phase is (CLOSE_AFTER_PHASE_STARTED), naming what ran, where any of these holds:
//   - A claim of the root in any role but the architect's, in any state and of any generation,
//     ever began a turn (record.IssueClaim.Turned). The tree's architect is no worker of it, and
//     a claim of a child is the child's, which OpenBeneath and childrenOpen judge (closeRootRefusal).
//   - The record holds an open pull request of the root: its task's own, another on its branch,
//     or one it links (record.Store.PullRequestSetsOf).
//   - held, the route's read of GitHub, shows a branch of the root's plan (record.IssueBranches)
//     holding a commit the root's default branch lacks, or an open pull request on one.
//
// A held that is nil, or that read none of a branch the plan names now, is refused
// CLOSE_BRANCHES_UNREAD: the route read GitHub only where it found the root held, so the root came
// to be held, or its plan gained a branch, after that read, and its architect closes again on a
// fresh one. A commit pushed between the route's read and this fact goes unseen: a held root runs
// no worker, so only a person pushes there.
func (e *Engine) heldCloseRefusal(ctx context.Context, tx pgx.Tx, root record.Issue, planOf func() (*record.StoredPlan, error), held *intake.HeldRead) (*intake.Refusal, error) {
	from := "no phase"
	if root.Hold != nil && root.Hold.From != "" {
		from = string(root.Hold.From)
	}
	ran := func(what string) *intake.Refusal {
		return refused("CLOSE_AFTER_PHASE_STARTED", fmt.Sprintf("%s is held from %s, and %s; close_root ends a held tree only where no worker of its root ever began a turn, "+
			"no branch of its plan holds a commit %s lacks and no pull request of it is open, and a tree past that ends through its workflow or a human",
			root.Key, from, what, root.DefaultBranch)).Refusal
	}
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return nil, err
	}
	claims, err := e.store.IssueClaims(ctx, tx, project, root.Key)
	if err != nil {
		return nil, err
	}
	var turned []string
	for _, c := range claims {
		if c.Turned && c.Role != claim.RoleArchitect {
			turned = append(turned, string(c.Token))
		}
	}
	if len(turned) > 0 {
		return ran("its worker " + strings.Join(turned, ", ") + " began a turn"), nil
	}
	sets, err := e.store.PullRequestSetsOf(ctx, tx, []string{root.Key})
	if err != nil {
		return nil, err
	}
	var open []string
	for _, pr := range sets[root.Key] {
		if pr.State == record.PullRequestOpen {
			open = append(open, fmt.Sprintf("%s#%d", pr.Repo, pr.Number))
		}
	}
	if len(open) > 0 {
		return ran("pull request " + strings.Join(open, ", ") + " is open"), nil
	}
	plan, err := planOf()
	if err != nil {
		return nil, err
	}
	branches := record.IssueBranches(root.Key, plan)
	read := map[string]intake.BranchRead{}
	if held != nil {
		for _, branch := range held.Branches {
			read[branch.Branch] = branch
		}
	}
	for _, branch := range branches {
		shown, ok := read[branch]
		if !ok {
			return refused(intake.CloseBranchesUnread, fmt.Sprintf("the close of %s read nothing of its branch %s on GitHub, which its plan names now (its branches: %s): "+
				"it came to be held, or its plan gained the branch, after the read. Nothing changed; close again", root.Key, branch, strings.Join(branches, ", "))).Refusal, nil
		}
		if shown.Ahead > 0 {
			commits := "commits"
			if shown.Ahead == 1 {
				commits = "commit"
			}
			return ran(fmt.Sprintf("its branch %s holds %d %s %s lacks", branch, shown.Ahead, commits, root.DefaultBranch)), nil
		}
		if len(shown.OpenPullRequests) > 0 {
			numbers := make([]string, len(shown.OpenPullRequests))
			for i, number := range shown.OpenPullRequests {
				numbers[i] = fmt.Sprintf("#%d", number)
			}
			return ran(fmt.Sprintf("pull request %s is open on %s", strings.Join(numbers, ", "), branch)), nil
		}
	}
	return nil, nil
}
