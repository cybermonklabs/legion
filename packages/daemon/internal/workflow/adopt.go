package workflow

import (
	"context"
	"fmt"
	"slices"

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

// ReparentRoot records the parent that Dispatch shows for a root, and the chain above it while the
// root waits in the queue, and tells a root that ran, and the architect of that parent's live tree,
// that the root stays a tree of its own. It leaves the root's place in Dispatch's log, so an event the
// root has not taken is still owed.
func (e *Engine) ReparentRoot(ctx context.Context, tx pgx.Tx, shown intake.DispatchIssue) error {
	issue, err := e.store.Issue(ctx, tx, shown.Key)
	if err != nil || issue == nil || !claim.IsTreeRoot(issue.Key, issue.Tree) || issue.Outdates(record.ReadSeq, shown.Seq) {
		return err
	}
	ancestry, err := e.Ancestry(ctx, tx, *issue, shown.Ancestry)
	if err != nil {
		return err
	}
	if shown.Parent != intake.ParentKey(issue.Parent) || !slices.Equal(issue.Ancestry, ancestry) {
		issue.Parent, issue.Ancestry = record.ParentOf(shown.Parent), ancestry
		if err := e.WriteIssue(ctx, tx, *issue); err != nil {
			return err
		}
	}
	return e.tellReparented(ctx, tx, issue, shown)
}

func (e *Engine) tellReparented(ctx context.Context, tx pgx.Tx, issue *record.Issue, fact intake.DispatchIssue) error {
	if fact.Parent == issue.ToldParent || !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return nil
	}
	if issue.ToldParent != "" {
		issue.ToldParent = ""
		if err := e.WriteIssue(ctx, tx, *issue); err != nil {
			return err
		}
	}
	if fact.Parent == "" {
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
	stays := fmt.Sprintf("%s is now a child of %s in Dispatch, and it stays a tree of its own in Legion: %s, so the tree of %s cannot take it in and no architect of that tree can release it.",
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
