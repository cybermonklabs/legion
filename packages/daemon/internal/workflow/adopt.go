package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Moving returns a parked member and its recorded descendants, parents before children.
// The whole subtree follows the committed parent link, not the siblings left in the old tree.
func (e *Engine) Moving(ctx context.Context, tx pgx.Tx, member record.Issue) ([]record.Issue, error) {
	members, err := e.store.TreeIssues(ctx, tx, member.Tree)
	if err != nil {
		return nil, err
	}
	return subtreeOf(member, members), nil
}

// subtreeOf is member and every record of members beneath it by each record's own parent
// (record.Issue.Parent), member first and each parent before its children. The tree's root stands
// beneath no member, and a record already taken is not taken again, so a cycle of parents ends.
func subtreeOf(member record.Issue, members []record.Issue) []record.Issue {
	children := make(map[string][]int, len(members))
	for i := range members {
		other := &members[i]
		if other.Parent != nil && !claim.IsTreeRoot(other.Key, other.Tree) {
			children[*other.Parent] = append(children[*other.Parent], i)
		}
	}
	moving := []record.Issue{member}
	taken := map[string]bool{member.Key: true}
	// Retained records can contain a cycle; taken bounds the walk to one visit per issue.
	for next := 0; next < len(moving); next++ {
		for _, index := range children[moving[next].Key] {
			child := &members[index]
			if !taken[child.Key] {
				taken[child.Key] = true
				moving = append(moving, *child)
			}
		}
	}
	return moving
}

// RanAsRoot returns why the issue must keep its own tree, or "" if it can join another.
// A lifecycle records a promotion or an operator's spawn even before the first phase starts.
// A carried run or a handover makes the issue independent even if it never took a root slot.
func (e *Engine) RanAsRoot(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	lifecycle, found, err := e.store.TreeLifecycle(ctx, tx, project, issue.Key)
	if err != nil {
		return "", err
	}
	if found {
		if lifecycle.HeldByOperator() {
			return "the operator runs a tree under its key", nil
		}
		return "it ran as a tree of its own", nil
	}
	if issue.CarriesRun() || issue.TakenBack {
		return "it carries a run handed over to it as a root of its own", nil
	}
	if issue.HandedOverFrom != "" {
		return "it was handed over as a root of its own", nil
	}
	return "", nil
}

// Ancestry keeps the observed Dispatch chain unless the record already owns an independent run.
// A live ancestor can hold a queued root even through an unrecorded parent. Holding an
// independent root that way would strand it: the ancestor's tree cannot adopt it.
func (e *Engine) Ancestry(ctx context.Context, tx pgx.Tx, issue record.Issue, chain []string) ([]string, error) {
	if len(chain) == 0 {
		return nil, nil
	}
	ran, err := e.RanAsRoot(ctx, tx, issue)
	if err != nil || ran != "" {
		return nil, err
	}
	return chain, nil
}

// A parent link cannot transfer an independent run. The person and the new tree's root
// architect need to hear that once per parent, not on every later edit to the issue.
// The outbox reads Dispatch before composing the notice: the parent's current approval
// may let the independent root use that approval as the basis of its design gate.
func (e *Engine) tellReparented(ctx context.Context, tx pgx.Tx, issue *record.Issue, fact intake.DispatchIssue) error {
	if fact.Parent == "" || fact.Parent == issue.ToldParent || !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil
	}
	ran, err := e.RanAsRoot(ctx, tx, *issue)
	if err != nil || ran == "" {
		return err
	}
	parent, err := e.store.Issue(ctx, tx, fact.Parent)
	if err != nil || parent == nil || parent.Tree == issue.Tree {
		return err
	}
	root, err := e.store.Issue(ctx, tx, parent.Tree)
	if err != nil || root == nil {
		return err
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil || !live {
		return err
	}
	issue.ToldParent = fact.Parent
	if err := e.WriteIssue(ctx, tx, *issue); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a root that ran was re-parented under a live tree and stays its own tree; the parent is read before it is told", "issue", issue.Key,
		"parent", fact.Parent, "tree", root.Key, "reason", ran)
	return e.enqueue(ctx, tx, issue.Key, record.ReparentSeed{Parent: fact.Parent, Tree: root.Key, Ran: ran})
}

// The parent's approval was read outside the fact lock. A newer parent move can
// make that read irrelevant, and an already accepted parent cannot offer the
// approval path to the independent root.
func (e *Engine) reparentRead(ctx context.Context, tx pgx.Tx, fact intake.ReparentRead) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.ToldParent != fact.Parent {
		return intake.Result{}, err
	}
	version := fact.BasisVersion
	parent, err := e.store.Issue(ctx, tx, fact.Parent)
	if err != nil {
		return intake.Result{}, err
	}
	if parent != nil && record.Accepted(*parent) {
		version = 0
	}
	told := reparentedWords(fact.Issue, fact.Parent, fact.Tree, fact.Ran, version)
	if err := e.enqueue(ctx, tx, fact.Issue, record.MessagePost{Body: told}); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: a re-parented root that ran is told it stays its own tree", "issue", fact.Issue,
		"parent", fact.Parent, "tree", fact.Tree, "basis_version", version)
	return intake.Result{}, e.notice(ctx, tx, fact.Tree, record.Notice{Kind: "child-status", Role: claim.RoleArchitect, Reason: told})
}

// A current approval on the new parent can supply the basis of the independent
// root's design gate without another approval. Without it, the root's work reaches
// the receiving tree through that tree's own issues.
func reparentedWords(issue, parent, tree, ran string, version int) string {
	stays := fmt.Sprintf("%s is now a child of %s in Dispatch, and it stays a tree of its own in Legion: %s, so the tree of %s cannot take it in and no architect of that tree can set it to todo.",
		issue, parent, ran, tree)
	if version == 0 {
		return stays + fmt.Sprintf(" It runs under its own architect, and its work reaches the tree of %s only through that tree's own issues.", tree)
	}
	return stays + fmt.Sprintf(" It runs under its own architect. %s carries the legion label and marks requirement blocks in its primary document. "+
		"A person's approval of that document stands for its version %d, which is its latest version. So the architect of %s can write it as a view on %s. "+
		"Then that architect can register the design gate of %s on that approval, with no approval of its own, "+
		"with register_gate's basis.", parent, version, issue, parent, issue)
}

// Adopt transfers a queued root that never ran independently, together with every member
// of its tree. It uses their recorded parent links and the blocker mirror; admission, not
// the transfer, gives a todo member a slot once its gate and blockers allow a start.
func (e *Engine) Adopt(ctx context.Context, tx pgx.Tx, issue, root record.Issue) error {
	members, err := e.store.TreeIssues(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for _, member := range members {
		if err := e.moveIntoTree(ctx, tx, member, root); err != nil {
			return err
		}
	}
	if err := e.catchUpOnWhatTheTreeIsOwed(ctx, tx, root); err != nil {
		return err
	}
	if err := e.notice(ctx, tx, issue.Key, joinedTheTree(issue.Key, root.Key, "the admission queue")); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a queued root joined a live tree", "issue", issue.Key, "tree", root.Tree, "generation", issue.Generation+1)
	return nil
}

// A new generation fences the old tree's queued work. Its suspend and close rows can
// still stop a claim that remains in the old tree; workspace removal uses the old tree
// and linger as its fence. Stop the old claims even if the new generation must wait.
func (e *Engine) moveIntoTree(ctx context.Context, tx pgx.Tx, member, root record.Issue) error {
	if member.Generation == ^uint64(0) {
		return fmt.Errorf("adopt %s into %s: generation overflows", member.Key, root.Tree)
	}
	next := member.Generation + 1
	if member.Tree != root.Tree {
		if err := e.StopLeftTree(ctx, tx, member); err != nil {
			return err
		}
	}
	// Each branch below writes the member's next generation with no hold, and moves no task of the
	// run it leaves, so a task held with the member runs again where it stands (ReleaseHeldTasks).
	if err := e.ReleaseHeldTasks(ctx, tx, member); err != nil {
		return err
	}
	if err := e.store.DeleteHandover(ctx, tx, member.Key); err != nil {
		return err
	}
	if err := e.ClearGeneration(ctx, tx, member, e.now()); err != nil {
		return err
	}
	if member.Status == "todo" {
		return e.enterChild(ctx, tx, root, RecordedFact(member), next, false, recordedResolution(member))
	}
	// The member is parked at done at its next run, and no task moves (moveTask): the write takes it
	// out of the workflow without ending a task, its own state done (record.IssueDone), which the
	// one function reads over the admitted of a generation with no task run (derivedStanding). The
	// run it leaves keeps its task where it stood, with that run's step ended above, and the run it
	// enters has started none. A todo runs it again at a run of its own (ReenterChild). A wait on its
	// open children goes with the generation it held a task's start in, owner and all
	// (record.Issue.SetChildrenWait), as a todo member's fresh record holds none (enterChild): no
	// task of the next run takes it.
	member.Tree, member.Project, member.Generation, member.OwnState = root.Tree, root.Project, next, record.IssueDone
	member.LingerUntil, member.Ancestry = nil, nil
	member.SetChildrenWait(nil)
	return e.WriteIssue(ctx, tx, member)
}

// StopLeftTree queues the old tree's suspend of every role left can hold. Every request names
// left's tree and generation, so a run of the tree it enters does not read it. The rows remain
// necessary because the new tree can be held before its first start while a prior old-tree stop
// already finished without acting. The outbox decides whether a claim still stands in the old tree
// when it executes the request.
func (e *Engine) StopLeftTree(ctx context.Context, tx pgx.Tx, left record.Issue) error {
	return e.everyClaim(ctx, tx, left, "suspend", fmt.Sprintf("%s left tree %s", left.Key, left.Tree))
}

// Start the owner walk at the new parent so the architect responsible for it hears
// where the child came from, not just the architect of the child that moved.
func joinedTheTree(issue, root, from string) record.Notice {
	return record.Notice{Kind: "child-status", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s joined the tree of %s from %s", issue, root, from)}
}

// Kept decisions follow the issue into its new tree. An architect already running
// there may not report ready again soon; an absent architect hears them on its next
// start or ready instead.
func (e *Engine) catchUpOnWhatTheTreeIsOwed(ctx context.Context, tx pgx.Tx, root record.Issue) error {
	decisions, approval, err := e.store.UnclaimedKept(ctx, tx, root.Tree)
	if err != nil {
		return err
	}
	if len(decisions) == 0 && approval.Approved == 0 {
		return nil
	}
	return e.CatchUpTheTreesOwed(ctx, tx, []string{root.Tree}, e.now())
}

// AdoptMember follows the committed Dispatch parent link without opening a run.
// A parked tree past its linger gives up the member and its subtree. A closed tree
// past its linger gives up only the member, if its first phase has not started and
// it has no next change. A tree still lingering can resume with its members in place.
//
// No moving issue may hold an admission slot: that work still belongs to the old
// tree. The moved issues keep their generations and plans, and the source tree's
// pause follows any member that was in the workflow, so the move does not resume it.
func (e *Engine) AdoptMember(ctx context.Context, tx pgx.Tx, member *record.Issue, fact intake.DispatchIssue) (bool, error) {
	if fact.Parent == "" || fact.Parent == member.Tree || claim.IsTreeRoot(member.Key, member.Tree) {
		return false, nil
	}
	source, err := e.store.Issue(ctx, tx, member.Tree)
	if err != nil || source == nil {
		return false, err
	}
	now := e.now()
	parked := record.ParkedPastLinger(*source, now)
	closed := source.Status == record.DoneStatus && !record.Lingering(*source, now) &&
		member.Phase == phase.Admitted && !record.OnNextChange(*member) && fact.Parent != intake.ParentKey(member.Parent)
	if !parked && !closed {
		return false, nil
	}
	parent, err := e.store.Issue(ctx, tx, fact.Parent)
	if err != nil || parent == nil || parent.Project != member.Project || parent.Tree == member.Tree {
		return false, err
	}
	root, err := e.store.Issue(ctx, tx, parent.Tree)
	if err != nil || root == nil || root.Project != member.Project {
		return false, err
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil || !live {
		return false, err
	}
	var moving []record.Issue
	if parked {
		moving, err = e.Moving(ctx, tx, *member)
		if err != nil {
			return false, err
		}
	} else {
		moving = []record.Issue{*member}
	}
	slots, err := e.store.Slots(ctx, tx)
	if err != nil {
		return false, err
	}
	if len(slots) > 0 {
		slotted := make(map[string]int, len(slots))
		for _, slot := range slots {
			slotted[slot.Issue] = slot.Index
		}
		for i := range moving {
			issue := &moving[i]
			if slot, ok := slotted[issue.Key]; ok {
				if fact.Parent == intake.ParentKey(member.Parent) {
					return false, nil
				}
				reason := fmt.Sprintf("%s stays in the tree of %s: %s in the moving subtree still holds admission slot %d.",
					member.Key, source.Key, issue.Key, slot)
				return false, e.enqueue(ctx, tx, member.Key, record.ControllerNotice{Kind: record.TreeMemberMovedNotice, Reason: reason})
			}
		}
	}

	keys := make([]string, 0, len(moving))
	for i := range moving {
		keys = append(keys, moving[i].Key)
	}
	if err := e.store.ResetDesignNewsPlacement(ctx, tx, keys); err != nil {
		return false, err
	}
	moving[0].Parent = record.ParentOf(fact.Parent)
	for i := range moving {
		issue := &moving[i]
		if err := e.StopLeftTree(ctx, tx, *issue); err != nil {
			return false, err
		}
		if err := e.store.DeleteHandover(ctx, tx, issue.Key); err != nil {
			return false, err
		}
		issue.Tree, issue.Ancestry = root.Tree, nil
		if parked && !record.OutOfWorkflow(issue.Status) {
			issue.Status = source.Status
		}
		if err := e.WriteIssue(ctx, tx, *issue); err != nil {
			return false, err
		}
	}
	*member = moving[0]
	if err := e.catchUpOnWhatTheTreeIsOwed(ctx, tx, *root); err != nil {
		return false, err
	}
	from := "the closed tree of " + source.Key
	if parked {
		from = "the parked tree of " + source.Key
	}
	notice := joinedTheTree(member.Key, root.Key, from)
	if err := e.notice(ctx, tx, member.Key, notice); err != nil {
		return false, err
	}
	if !parked {
		return true, nil
	}
	reason := notice.Reason + ". No paused work started."
	switch {
	case fact.ParentChanged && fact.DispatchUser() != "":
		reason += fmt.Sprintf(" %s moved it. Set paused issues to todo separately to resume them.", fact.DispatchUser())
	case fact.ParentChanged && fact.ActorSession != "":
		reason += fmt.Sprintf(" Session %s requested the move. Decide whether to resume paused work before setting any issue to todo.", fact.ActorSession)
	default:
		reason += " Dispatch did not identify the mover in this observation. Decide whether to resume paused work before setting any issue to todo."
	}
	return true, e.enqueue(ctx, tx, member.Key, record.ControllerNotice{Kind: record.TreeMemberMovedNotice, Reason: reason})
}
