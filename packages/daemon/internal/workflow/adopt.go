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

// AdoptionRefusal says why issue cannot join tree for what its own record says, nil when it can. A
// recorded root that never ran as a tree of its own (RanAsRoot), whose tree's live root is tree's,
// is a member of that tree: whether tree is live is the caller's to read, once for every issue it
// asks about, and a release of children refuses a tree that is not live by name
// (intake.ChildNotAdoptable). A child already recorded in tree needs nothing; one recorded in any
// other tree is that tree's, not tree's to adopt (intake.ChildInOtherTree), unless that tree runs
// nothing and will not run it again where it stands: a tree closed by the words of C4
// (closedTreesMember), or a parked tree (parkedTreesMember). The tree that takes such a member
// adopts it. Every refusal is a 409 whose message names the issue and why.
//
// Two routes take a member rather than a root, each into the tree whose architect releases it
// (AdoptMember). C4 of dispatch://INFRA-3107 takes a member of a closed tree that never started a
// phase, alone. A member of a parked tree is taken in any phase, with every record of its tree
// beneath it (Moving): Dispatch writes an issue's parent, and the daemon's tree is a copy of that
// parent, which must not keep in a parked tree the work a person moved under a live one. A member
// of a tree that is live is another architect's work and keeps its refusal, as do one of a tree
// still in its linger, which a reopen of its root resumes where it stands, and one of a closed
// tree in any phase past admitted.
//
// Admission's sweep of its queue (adoptQueuedRoots) leaves a refused root queueing as a root of
// its own; a release of children answers the refusal. That sweep asks only about issues that are
// their own tree's root, so no member reaches it and nothing moves because a pass ran: only an
// architect's release adopts a member. Callers check it before Adopt or AdoptMember.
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

// Moving is every record a release of member moves into the tree that takes it (AdoptMember),
// member first, and whether member's tree is parked. member is a member of another tree that
// AdoptionRefusal found adoptable. Out of a closed tree (closedTreesMember) it moves alone: the
// release takes the one issue the architect released. Out of a parked tree (parkedTreesMember) it
// moves with every record of that tree beneath it (subtreeOf), the work a person moved with it
// when they made it a child of the tree that takes it. Admission reads the records for the
// admission slots none of them may hold (admit's adoptChildren).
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

// RanAsRoot says how issue ran as a tree of its own, "" when it never did: it opened a tree
// lifecycle under its key (only its promotion opens one, or an operator's root spawn), or its
// record carries a run of its own (record.Issue.CarriesRun, or the run's mark
// record.Issue.TakenBack: the record blockers.Exempt reads for work already under way). The
// lifecycle is the fact that the root took a slot and an architect, which a run's record does not
// hold: promotion opens it while the root still stands at phase.Admitted, and the mark is written
// only when a phase begins. The run's record covers a root that carries a run handed over to it: a
// child carries its run only from a phase, whose start wrote the mark, and re-admission keeps the
// mark with that run; one handed over without its run has it cleared, having run nothing as a
// root. The members of a root that never ran cannot have started a phase either: a phase needs its
// gate, the gate needs the root's architect, and the architect needs a slot, whose promotion opens
// the lifecycle. A root that ran is never adopted (AdoptionRefusal) nor held under an unreleased
// child of another tree (Ancestry).
//
// A root that left another tree as a root of its own (record.Issue.HandedOverFrom: a child its
// finished tree handed over, or an orphan admitted, carrying a run or not) is the same: it stays
// its own tree, so neither re-admitting the root it left nor any other tree's release takes it
// back, though it never took a slot. Only a labelled root that never left a tree and never ran
// (one a person made a child of a live tree) is adopted.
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

// Ancestry is the Dispatch chain issue's record takes when an observation's preparation read chain
// (record.Issue.Ancestry): chain, or nil when issue ran as a tree of its own (RanAsRoot). The
// waiting line holds a root out while a live root is on its chain (the ancestry hold, under an
// unreleased child of that tree) until that root's release adopts it, and a release refuses a root
// that ran, so such a root keeps queueing as its own instead: held, nothing would ever bring it in.
// Every write of an observation's chain to a record goes through this, with the record as it will
// be written: RanAsRoot reads its run's mark.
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

// Adopt moves issue, a recorded root AdoptionRefusal found adoptable into root's live tree, into
// that tree with every record of its own tree; each member keeps its own parent but the issue
// itself, which is recorded under the Dispatch parent and held on the blockers child names
// (intake.AdoptedChild, the release's own read of Dispatch). Each record is written as every
// adopted record is (moveIntoTree): it takes its next generation, with no linger, hold or Dispatch
// chain (record.Issue.Ancestry: a member waits in no line), no hand-over fence and its generation's
// facts cleared. That generation fences each row of the old tree that compares the issue's
// generation, but for the old tree's suspend and tree-close rows, which still stop a claim standing
// in that tree (the daemon outbox's stopInLeftTree); the old tree's workspace removal is fenced by
// its tree and linger instead (record.WorkspaceRemove). A todo record enters the tree's run
// admitted, as an unrecorded todo child does
// (enterChild), so it starts its first phase at the
// slot the waiting line gives it, unless it waits on an unfinished Dispatch issue: it is held at
// phase.Admitted on the mirror's row, which the release's own read wrote before the adoption ran
// (the mirror's intake.ChildAdoption arm), and StartUnblockedChildren starts it once nothing
// holds it. Only the adopted root itself carries that read: a member of its tree was named by no
// release, and waits on what the mirror says. Any other status keeps it as a parked child at
// done, which a todo runs again (ReenterChild). The architect that owns its parent is told with a
// child-status notice. Everything is written in the caller's transaction.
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
		return e.enterChild(ctx, tx, root, fact, next, false, recordedResolution(member))
	}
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

// AdoptMember moves member, a member of a closed or a parked tree AdoptionRefusal found adoptable,
// into root's live tree under the Dispatch parent child names and held on the blockers it names
// (intake.AdoptedChild, the release's own read of Dispatch), as Adopt holds the root a release
// names. No record it moves holds an admission slot, which its caller read (admit's
// adoptChildren). It is Adopt's own write (moveIntoTree) for each record the release moves
// (Moving): out of a closed tree the one issue the release names, C4 of dispatch://INFRA-3107, the
// route a member of a tree nobody runs again takes, while each other member stands in
// admission.held with tree_closed until an architect releases it too; out of a parked tree that
// issue with every record of the tree beneath it, each keeping the parent its own record carries.
// The rest of a parked tree stays where it stands, held with tree_parked.
//
// Each record is written as moveIntoTree writes every adopted record, a todo one entering the
// tree admitted and any other standing as a parked child at done, which a todo runs again
// (ReenterChild). That branch is what a member a person took out of the workflow needs: a
// release may name a child Dispatch shows in triage, backlog or icebox (api's releasableChild),
// and a record at admitted carrying such a status would be an issue in the live tree that no
// list of the state names and nothing starts. It is also what a parked tree's member in a later
// phase needs: its park ended its run, and the release's todo starts its next run in the tree
// that takes it. The architect that owns its parent is told with a child-status notice
// (joinedTheTree), and the tree root's architect is written a catch-up where a person's decision
// on a moved record is kept for it (catchUpOnWhatTheTreeIsOwed). Everything is written in the
// caller's transaction.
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
