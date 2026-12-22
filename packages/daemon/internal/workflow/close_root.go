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

// closeRoot ends a tree its root architect closes before any of its work ran: a human decided no
// change at the design gate, the issue is moot, or a person decided to end a root held before its
// first worker's turn (heldCloseRefusal). sign_off
// needs the production check and a backward move a phase worker, so without this only a human's
// status write could end such a tree. The close_root route writes done in Dispatch before it
// applies this fact, so Dispatch refuses the close while a child of another project is open; the
// fact queues the daemon's own close row behind it, whose reason the outbox posts on the issue
// after the status (Dispatch takes a message on a closed issue), and lingers the tree as any
// close does; the admission slot is released in the same fact.
//
// It is refused, as the sign-off is and with the same code, while any issue beneath the root is
// still in the workflow (OpenBeneath), a child that waits in verifying included: the close lingers
// the whole tree, which would suspend those issues mid-turn and lose their work, and a child in
// verifying has its checks and any next change still to happen in that tree (D10). This is wider
// than the sign-off's hold, which a child in verifying no longer holds (WorkBeneath), because the
// sign-off accepts work and this ends the tree. A root at admitted with children running is
// exactly the shape children-first creates, so this is the common case rather than a corner of
// it. The close is also refused while a Dispatch child of the root is open (SIGNOFF_CHILD_OPEN).
// A child filed and never released is open, so a root at admitted with only
// such children closes once each of them is closed or in icebox, which the refusal says. The
// judgement is CloseRootRefusal's, which the route asks first in a read-only transaction of its
// own, before it writes done in Dispatch.
//
// A root waiting on a person (phase.AwaitingPerson) closes the same way, because it has started
// no phase either: a root reaches that phase only from admitted, and it is where the answer
// "close this" arrives (dispatch://INFRA-545, whose architect could not end its tree and whose
// controller's own Dispatch close the daemon set back, as a session's write on a waiting root).
// It keeps its slot while it waits (blockers.waitsOf), and leave frees that slot once.
//
// A held root closes too where none of its work ran (heldCloseRefusal): its task was stopped, or
// its claim failed, before any worker of it began a turn, so nothing it would lose exists — no
// worker's turn, no commit on a branch of its plan, no open pull request (dispatch://INFRA-3570: a
// person answered "Close it" on a root held from implementing, its architect's close was refused
// as a tree past its first phase, and the daemon set back a session's done). Every
// other held root is refused as a tree past its first phase, naming what ran.
//
// It is refused for a root whose work of this generation merged (CLOSE_AFTER_MERGE,
// mergedThisGeneration): such a root closes by the checks of its goal or by a person (D16, door
// 8), whether it waits in verifying, a next change of it is open in any phase, or its pull request
// merged before it reached merging. Its architect withdraws each defect it judges moot and asks a
// person, whose done closes it. A root re-run after an earlier generation's merge keeps that
// merge's snapshot, and nothing of its own generation has merged, so its architect closes it as
// any other.
//
// The event of the route's own done write can reach the record before this fact. It is no
// departure while the record holds the root in the workflow (closeRootWriteAhead, which
// dispatchIssue asks before it leaves the tree on a done), so this fact alone decides the close,
// with every refusal below: one refused, a first phase started since the route's judgement among
// them, has the route write back the status Dispatch showed before its write. A close that is
// taken drops every status row queued for the root before its own (as dispatchIssue does before
// every leave): the set-back the route queued before its write (the API's queueSetBack) among
// them, which the close leaves nothing to undo.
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
		return refused("ROOT_REQUIRED", fmt.Sprintf("%s is a child of %s. close_root ends a tree root.", root.Key, root.Tree)+" "+record.EndChildRule).Refusal, nil
	}
	merged, err := e.mergedThisGeneration(ctx, tx, root)
	if err != nil {
		return nil, err
	}
	if merged {
		return refused("CLOSE_AFTER_MERGE", fmt.Sprintf("Pull request #%d of %s merged, so %s closes by the checks of its goal. "+
			"Withdraw each defect you judge moot with its reason, then ask a person, whose done closes it. "+
			"A check you judge wrong goes into a new version of the Verification document that a person approves.",
			root.Merge.Number, root.Key, root.Key)).Refusal, nil
	}
	// A held root whose read of its branches decides nothing yet (intake.CloseBranchesUnread) is
	// refused so only after every refusal the record makes alone, so the route's judgement before
	// its read of GitHub (api's refusedBeforeRead) answers each of those whatever GitHub answers.
	leaving := root.Lingers() || record.OutOfWorkflow(root.Status)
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
			"Closing it would linger the tree and stop them mid-turn. Close the tree again when each of them has left the workflow. %s",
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
