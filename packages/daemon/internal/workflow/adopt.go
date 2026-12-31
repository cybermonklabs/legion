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

func (e *Engine) AdoptionRefusal(ctx context.Context, tx pgx.Tx, issue record.Issue, tree string) (*intake.Refusal, error) {
	if issue.Tree == tree {
		return nil, nil
	}
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		closed, err := e.closedTreesMember(ctx, tx, issue)
		if err != nil || closed {
			return nil, err
		}
		parked, err := e.parkedTreesMember(ctx, tx, issue)
		if err != nil || parked {
			return nil, err
		}
		return intake.ChildInOtherTree(issue.Key, issue.Tree, tree), nil
	}
	ran, err := e.RanAsRoot(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	if ran != "" {
		return intake.ChildNotAdoptable(issue.Key, tree, ran), nil
	}
	return nil, nil
}

func (e *Engine) releasedToFirstStep(ctx context.Context, tx pgx.Tx, issue record.Issue, tree string) (bool, error) {
	if tree == "" || issue.Tree == tree || record.OnNextChange(issue) {
		return false, nil
	}
	refusal, err := e.AdoptionRefusal(ctx, tx, issue, tree)
	if err != nil || refusal != nil {
		return false, err
	}
	if issue.Status == "todo" {
		return true, nil
	}
	return record.RequestRunsToday(ctx, e.store, tx, issue)
}

func (e *Engine) closedTreesMember(ctx context.Context, tx pgx.Tx, member record.Issue) (bool, error) {
	if member.Phase != phase.Admitted {
		return false, nil
	}
	if record.OnNextChange(member) {
		return false, nil
	}
	root, err := e.store.Issue(ctx, tx, member.Tree)
	if err != nil || root == nil {
		return false, err
	}
	return root.Status == record.DoneStatus && !record.Lingering(*root, e.now()), nil
}

func (e *Engine) parkedTreesMember(ctx context.Context, tx pgx.Tx, member record.Issue) (bool, error) {
	root, err := e.store.Issue(ctx, tx, member.Tree)
	if err != nil || root == nil {
		return false, err
	}
	return record.ParkedPastLinger(*root, e.now()), nil
}

func (e *Engine) Moving(ctx context.Context, tx pgx.Tx, member record.Issue) (moving []record.Issue, parked bool, err error) {
	if parked, err = e.parkedTreesMember(ctx, tx, member); err != nil || !parked {
		return []record.Issue{member}, false, err
	}
	members, err := e.store.TreeIssues(ctx, tx, member.Tree)
	if err != nil {
		return nil, false, err
	}
	return subtreeOf(member, members), true, nil
}

func subtreeOf(member record.Issue, members []record.Issue) []record.Issue {
	children := make(map[string][]record.Issue, len(members))
	for _, other := range members {
		if other.Parent != nil && !claim.IsTreeRoot(other.Key, other.Tree) {
			children[*other.Parent] = append(children[*other.Parent], other)
		}
	}
	moving := []record.Issue{member}
	taken := map[string]bool{member.Key: true}
	for next := 0; next < len(moving); next++ {
		for _, child := range children[moving[next].Key] {
			if !taken[child.Key] {
				taken[child.Key] = true
				moving = append(moving, child)
			}
		}
	}
	return moving
}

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

func (e *Engine) tellReparented(ctx context.Context, tx pgx.Tx, issue *record.Issue, fact intake.DispatchIssue, left string) error {
	if fact.Parent == issue.ToldParent || fact.Parent == "" && !fact.ParentKnown || !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil
	}
	tree, ran, err := e.liveTreeOfParent(ctx, tx, *issue, fact.Parent, left)
	if err != nil {
		return err
	}
	if tree == "" {
		if issue.ToldParent == "" {
			return nil
		}
		issue.ToldParent = ""
		return e.WriteIssue(ctx, tx, *issue)
	}
	issue.ToldParent = fact.Parent
	if err := e.WriteIssue(ctx, tx, *issue); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a root that ran was re-parented under a live tree and stays its own tree; the parent is read before it is told", "issue", issue.Key,
		"parent", fact.Parent, "tree", tree, "reason", ran)
	return e.enqueue(ctx, tx, issue.Key, record.ReparentSeed{Parent: fact.Parent, Tree: tree, Ran: ran})
}

func (e *Engine) liveTreeOfParent(ctx context.Context, tx pgx.Tx, issue record.Issue, parentKey, left string) (tree, ran string, err error) {
	if parentKey == "" {
		return "", "", nil
	}
	if ran, err = e.RanAsRoot(ctx, tx, issue); err != nil || ran == "" {
		return "", "", err
	}
	if left != "" {
		ran = leftTreeWords(issue, left)
	}
	parent, err := e.store.Issue(ctx, tx, parentKey)
	if err != nil || parent == nil || parent.Tree == issue.Tree {
		return "", "", err
	}
	root, err := e.store.Issue(ctx, tx, parent.Tree)
	if err != nil || root == nil {
		return "", "", err
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil || !live {
		return "", "", err
	}
	return root.Key, ran, nil
}

// ParentOutsideTree reports whether parent, the Dispatch parent of member, is outside the tree of member: no parent, or
// an issue the daemon records in another tree. An issue the daemon does not record proves nothing, so it answers false,
// as it does for a root.
func (e *Engine) ParentOutsideTree(ctx context.Context, tx pgx.Tx, member record.Issue, parent string) (bool, error) {
	if claim.IsTreeRoot(member.Key, member.Tree) {
		return false, nil
	}
	if parent == "" {
		return true, nil
	}
	recorded, err := e.store.Issue(ctx, tx, parent)
	if err != nil {
		return false, fmt.Errorf("read %s, the Dispatch parent of %s: %w", parent, member.Key, err)
	}
	return recorded != nil && recorded.Tree != member.Tree, nil
}

// LeftTree reports whether an event puts member outside its tree: none of the event's ancestors is
// the tree's root or an issue the daemon records in that tree, and its parent is outside the tree
// (ParentOutsideTree). Dispatch shows a parent the daemon cannot see as null, and removes from the
// ancestors only the keys of projects the daemon cannot see, so a hidden parent beneath the tree
// keeps member in it. The tree's own issues are of the daemon's project, which Dispatch never hides
// from it, and the ancestors are the whole parent chain, so a null parent with none of them among
// the ancestors is outside the tree, whether it is no parent or one the daemon cannot see.
func (e *Engine) LeftTree(ctx context.Context, tx pgx.Tx, member record.Issue, parent string, ancestors []string) (bool, error) {
	outside, err := e.ParentOutsideTree(ctx, tx, member, parent)
	if err != nil || !outside {
		return false, err
	}
	for _, ancestor := range ancestors {
		if ancestor == member.Tree {
			return false, nil
		}
		recorded, err := e.store.Issue(ctx, tx, ancestor)
		if err != nil {
			return false, fmt.Errorf("read %s, a Dispatch ancestor of %s: %w", ancestor, member.Key, err)
		}
		if recorded != nil && recorded.Tree == member.Tree {
			return false, nil
		}
	}
	return true, nil
}

// TellLeftTree tells the architect of left, the tree member left, and the architect of a live tree that holds its new
// Dispatch parent, that member is a tree of its own. Admission calls it once it has re-admitted member as that tree.
func (e *Engine) TellLeftTree(ctx context.Context, tx pgx.Tx, member *record.Issue, fact intake.DispatchIssue, left string) error {
	if err := e.notice(ctx, tx, left, leftTheTree(*member, left, fact.Parent)); err != nil {
		return err
	}
	return e.tellReparented(ctx, tx, member, fact, left)
}

func leftTheTree(member record.Issue, tree, parent string) record.Notice {
	where := "no issue of this tree is above it in Dispatch, which shows no parent of it that Legion can see"
	if parent != "" {
		where = fmt.Sprintf("its parent in Dispatch is %s, which is outside this tree", parent)
	}
	reason := fmt.Sprintf("%s left the tree of %s: %s. It is a tree of its own in Legion now, under its own architect.", member.Key, tree, where)
	if member.CarriesRun() {
		reason += " Its run goes with it."
	}
	reason += " This tree does not wait on it, stop it or hand it over."
	return record.Notice{Kind: "child-status", Role: claim.RoleArchitect, Reason: reason}
}

func leftTreeWords(issue record.Issue, left string) string {
	if issue.CarriesRun() {
		return fmt.Sprintf("it left the tree of %s with the run it carries", left)
	}
	return "it left the tree of " + left
}

func (e *Engine) handOverAtDone(ctx context.Context, tx pgx.Tx, root, member record.Issue) (bool, error) {
	if member.Key == root.Key || record.OutOfWorkflow(member.Status) || member.StoppedBy != "" {
		return false, nil
	}
	parent := intake.ParentKey(member.Parent)
	if parent == "" {
		return false, nil
	}
	outside, err := e.ParentOutsideTree(ctx, tx, member, parent)
	if err != nil || !outside {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: a finished root hands over at its close a member whose Dispatch parent is outside its tree, not at the end of its linger",
		"issue", member.Key, "tree", root.Key, "parent", parent)
	return true, e.queueHandOver(ctx, tx, root, member, true)
}

// HandOverAtLingerEnd queues for key the hand-over that the end of the linger of tree at generation
// owes it, where the lane that held the hand-over the root's done queued for key
// (StatusWrite.HandOverLeft) dropped it before it asked Dispatch, and that linger has passed. The
// linger's end counts a row a lane holds as the member's hand-over, so nothing else replaces it. The
// member must still be in tree and meet the hand-over rules of the linger's end.
func (e *Engine) HandOverAtLingerEnd(ctx context.Context, tx pgx.Tx, key, tree string, generation uint64) error {
	root, err := e.store.Issue(ctx, tx, tree)
	if err != nil || root == nil || !root.LingersAt(generation) || record.Lingering(*root, e.now()) {
		return err
	}
	member, err := e.store.Issue(ctx, tx, key)
	if err != nil || member == nil || member.Tree != root.Tree {
		return err
	}
	spared, err := e.store.SparedThroughLinger(ctx, tx, *root)
	if err != nil || leftRunning(spared, *member) {
		return err
	}
	handed, err := e.unfinishedHandOvers(ctx, tx, *root, []record.Issue{*member})
	if err != nil || len(handed) == 0 {
		return err
	}
	e.logOnCommit(ctx, "workflow: a lane dropped the close-time hand-over of a member before it asked Dispatch, after the linger passed; the linger's hand-over is queued in its place",
		"issue", key, "tree", root.Key, "linger", generation)
	return e.handOver(ctx, tx, *root, handed[0])
}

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

func reparentedWords(issue, parent, tree, ran string, version int) string {
	stays := fmt.Sprintf("%s is now a child of %s in Dispatch, and it is a tree of its own in Legion: %s, so the tree of %s cannot take it in and no architect of that tree can release it.",
		issue, parent, ran, tree)
	if version == 0 {
		return stays + fmt.Sprintf(" It runs under its own architect, and its work reaches the tree of %s only through that tree's own issues.", tree)
	}
	return stays + fmt.Sprintf(" It runs under its own architect. %s carries the legion label and marks requirement blocks in its primary document. "+
		"A person's approval of that document stands for its version %d, which is its latest version. So the architect of %s can write it as a view on %s. "+
		"Then that architect can register the design gate of %s on that approval, with no approval of its own, "+
		"with register_gate's basis.", parent, version, issue, parent, issue)
}

func (e *Engine) Adopt(ctx context.Context, tx pgx.Tx, issue, root record.Issue, child intake.AdoptedChild) error {
	members, err := e.store.TreeIssues(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for _, member := range members {
		if err := e.moveIntoTree(ctx, tx, member, root, child); err != nil {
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

func (e *Engine) moveIntoTree(ctx context.Context, tx pgx.Tx, member, root record.Issue, child intake.AdoptedChild) error {
	if member.Generation == ^uint64(0) {
		return fmt.Errorf("adopt %s into %s: generation overflows", member.Key, root.Tree)
	}
	fact := RecordedFact(member)
	if child.Issue == member.Key {
		member.Parent = record.ParentOf(child.Parent)
		fact.Parent, fact.Blockers = child.Parent, child.BlockedBy
	}
	next := member.Generation + 1
	if member.Tree != root.Tree {
		if err := e.StopLeftTree(ctx, tx, member); err != nil {
			return err
		}
	}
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
		return e.enterChild(ctx, tx, root, fact, &member, next, false, recordedResolution(member))
	}
	if err := e.store.EndFlowRun(ctx, tx, member, e.now(), "parked"); err != nil {
		return err
	}
	member.Tree, member.Project, member.Generation, member.OwnState = root.Tree, root.Project, next, record.IssueDone
	member.LingerUntil, member.Ancestry = nil, nil
	member.SetChildrenWait(nil)
	return e.WriteIssue(ctx, tx, member)
}

func (e *Engine) StopLeftTree(ctx context.Context, tx pgx.Tx, left record.Issue) error {
	return e.everyClaim(ctx, tx, left, "end_session", false, fmt.Sprintf("%s left tree %s", left.Key, left.Tree))
}

func joinedTheTree(issue, root, from string) record.Notice {
	return record.Notice{Kind: "child-status", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s joined the tree of %s from %s", issue, root, from)}
}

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

func (e *Engine) AdoptMember(ctx context.Context, tx pgx.Tx, member record.Issue, root record.Issue, child intake.AdoptedChild) error {
	moving, parked, err := e.Moving(ctx, tx, member)
	if err != nil {
		return err
	}
	for _, issue := range moving {
		if err := e.moveIntoTree(ctx, tx, issue, root, child); err != nil {
			return err
		}
	}
	if err := e.catchUpOnWhatTheTreeIsOwed(ctx, tx, root); err != nil {
		return err
	}
	from, logged := "the closed tree of "+member.Tree, "workflow: a closed tree's member joined a live tree"
	if parked {
		from, logged = "the parked tree of "+member.Tree, "workflow: a parked tree's member joined a live tree with the records beneath it"
	}
	if err := e.notice(ctx, tx, member.Key, joinedTheTree(member.Key, root.Key, from)); err != nil {
		return err
	}
	e.logOnCommit(ctx, logged, "issue", member.Key, "tree", root.Tree, "from", member.Tree, "moved", len(moving),
		"generation", member.Generation+1)
	return nil
}
