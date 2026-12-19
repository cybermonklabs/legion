package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// AdoptionRefusal says why issue cannot join tree for what its own record says, nil when it can. A
// recorded root that never ran as a tree of its own (RanAsRoot), whose tree's live root is tree's,
// is a member of that tree: whether tree is live is the caller's to read, once for every issue it
// asks about. A child already recorded in tree needs nothing; one recorded in any other tree is
// that tree's, not tree's to adopt (intake.ChildInOtherTree). Every refusal is a 409 whose message
// names the issue and why.
//
// Admission's sweep of its queue (adoptQueuedRoots), its one caller, leaves a refused root
// queueing as a root of its own. That sweep asks only about issues that are their own tree's root,
// so no member moves because a pass ran. Callers check it before Adopt.
func (e *Engine) AdoptionRefusal(ctx context.Context, tx pgx.Tx, issue record.Issue, tree string) (*intake.Refusal, error) {
	if issue.Tree == tree {
		return nil, nil
	}
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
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

// RanAsRoot says how issue ran as a tree of its own, "" when it never did: it opened a tree
// lifecycle under its key (only its promotion opens one, or an operator's root spawn), or its
// record carries a run of its own (record.Issue.CarriesRun, or the run's mark
// record.Issue.TakenBack: the record blockers.Exempt reads for work already under way). The
// lifecycle is the fact that the root took a slot and an architect, which a run's record does not
// hold: promotion opens it while the root still stands at phase.Admitted, and the mark is written
// only when a phase begins. The run's record covers an orphan admitted as a root of its own with
// its run (an orphan's carry): a child carries its run only from a phase, whose start wrote the
// mark, and re-admission keeps the mark with that run; an orphan admitted without its run has it
// cleared, having run nothing as a root. The members of a root that never ran cannot have
// started a phase either: a phase needs its gate, the gate needs the root's architect, and the
// architect needs a slot, whose promotion opens the lifecycle. A root that ran is never adopted
// (AdoptionRefusal) nor held under an unreleased child of another tree (Ancestry).
//
// A root that left another tree as a root of its own (record.Issue.HandedOverFrom: an orphan
// admitted, carrying its run or not) is the same: it stays its own tree, so neither re-admitting
// the root it left nor any other tree's release takes it back, though it never took a slot. Only
// a labelled root that never left a tree and never ran (one a person made a child of a live tree)
// is adopted.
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
		return "it carries a run into a tree of its own", nil
	}
	if issue.HandedOverFrom != "" {
		return "it was admitted as a root of its own", nil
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

// tellReparented tells a root that ran as a tree of its own, and that a person has since made a
// child of a live tree, that it stays its own tree: one message on the issue and one notice to the
// architect of that tree's root. Neither a release of children nor the admission sweep can take
// such a root in (AdoptionRefusal), so without this the person who moved it is told nothing at
// all. The architect of a child that owns the new parent is not told: it learns of the refusal
// only when its release is refused by name.
//
// It is told once per parent value: the parent it was told under is kept on the record
// (record.Issue.ToldParent), so every later event of the issue under that same parent repeats
// nothing — an issue's events are many, and a message per rank or title edit would be noise — and
// a move under another live tree is told anew. Nothing else is told: a root that never ran is
// adopted rather than refused, a parent inside the root's own tree is no move out of it, and a
// parent whose tree is not live has no architect to tell.
//
// The words depend on the parent's Dispatch state: where R1's path is open on the parent
// (dispatch://INFRA-3320, R1 and R2), they name that path. The engine does no I/O, so this queues
// the re-parent seed (record.ReparentSeed), whose read of the parent comes back as a fact
// (intake.ReparentRead) that posts the message and the notice (reparentRead).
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

// reparentRead tells what the re-parent seed read of a re-parented root's new parent
// (intake.ReparentRead): one message on the root and the same words to the architect of the
// parent's tree, as a child-status notice. Only a root still told under that parent is told: a
// move under another parent since queued a seed of its own. The words name R1's path where the
// read found it open on the parent and the record does not show the parent accepted
// (record.Accepted), and are today's words otherwise (reparentedWords).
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

// reparentedWords is what a root that ran is told when a person makes it a child of parent, in
// the live tree of tree, and what that tree's architect is told: it stays a tree of its own, for
// the reason ran. Where version is set, R1's path is open on parent at that version of its
// primary document, its latest, which a person's approval stands for (dispatch.Approval.Stands,
// whatever version the person approved, dispatch://INFRA-6065 R5), and the words name that path:
// the root can be written as a view on parent and register its design gate on that approval.
// Otherwise the root's work reaches the tree only through that tree's own issues.
func reparentedWords(issue, parent, tree, ran string, version int) string {
	stays := fmt.Sprintf("%s is now a child of %s in Dispatch, and it stays a tree of its own in Legion: %s, so the tree of %s cannot take it in and no architect of that tree can set it todo.",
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
// itself, which is recorded under the Dispatch parent child names (intake.AdoptedChild). Each
// record is written as every adopted record is (moveIntoTree): it takes its next generation, with
// no hold or Dispatch chain (record.Issue.Ancestry: a member waits in no line) and its
// generation's facts cleared. That generation fences each row of the old tree that compares the
// issue's generation, but for the old tree's suspend and tree-close rows, which still stop a claim
// standing in that tree (the daemon outbox's stopInLeftTree); the old tree's workspace removal is
// fenced by its tree and close instead (record.WorkspaceRemove). A todo record enters the tree's
// run admitted, as an unrecorded todo child does (enterChild), so it starts its first phase at the
// slot the waiting line gives it, unless it waits on an unfinished Dispatch issue the mirror
// shows, and StartUnblockedChildren starts it once nothing holds it. Any other status keeps it as
// a parked child at done, which a todo runs again (ReenterChild). The architect that owns its
// parent is told with a child-status notice. Everything is written in the caller's transaction.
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

// takeParkedMember moves member, a member of a parked tree, into the live tree of the parent
// Dispatch now shows it under, with every record of the parked tree beneath it, and says whether
// it moved them (dispatch://INFRA-7180). Dispatch writes an issue's parent and the daemon's tree is
// a copy of it, so the record must not keep in a parked tree the work Dispatch shows under a live
// one, whoever moved it there: a person, or an agent session whose re-parent Dispatch took, an
// architect taking work in under its own tree among them. A parked tree is one whose root left
// the workflow at phase done and stands in an out-of-workflow status other than done
// (record.ParkedTree): nothing of it runs, and only the root's re-admission would resume a member
// where it stands. A member of a live tree, of a closed tree (its root done) and a root are no
// such member, and nothing moves for them.
//
// Each record moves as moveIntoTree writes every adopted record: a todo one enters the live tree
// admitted, and any other stands parked at done, which a todo runs again (ReenterChild). The
// member takes the parent Dispatch shows; every other record keeps its own. No record that holds
// an admission slot moves: the slot is work the daemon started, so nothing moves and both are
// told which record holds it. The daemon writes nothing to Dispatch. The architect that owns the
// member's new parent is told with a child-status notice (joinedTheTree), and the project's
// controller with a tree-member-moved notice of the same words, which name the mover (moverOf)
// and each moved record that had started. The architect writes a child's todo only from triage,
// so the restart of a started record is the controller's: after a person's move the notice tells
// it to write that todo with set_status, and a person may as well; after an agent's move, or a
// move by a writer the event does not name, the notice calls the move a request to move a child,
// which the controller decides, as it decides an architect's escalation.
func (e *Engine) takeParkedMember(ctx context.Context, tx pgx.Tx, member record.Issue, fact intake.DispatchIssue) (bool, error) {
	if fact.Parent == "" || claim.IsTreeRoot(member.Key, member.Tree) {
		return false, nil
	}
	parent, err := e.store.Issue(ctx, tx, fact.Parent)
	if err != nil || parent == nil || parent.Tree == member.Tree {
		return false, err
	}
	own, err := e.store.Issue(ctx, tx, member.Tree)
	if err != nil || own == nil || own.Status == record.DoneStatus || !record.ParkedTree(*own) {
		return false, err
	}
	root, err := e.store.Issue(ctx, tx, parent.Tree)
	if err != nil || root == nil {
		return false, err
	}
	if live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps); err != nil || !live {
		return false, err
	}
	members, err := e.store.TreeIssues(ctx, tx, member.Tree)
	if err != nil {
		return false, err
	}
	moving := subtreeOf(member, members)
	slots, err := e.store.Slots(ctx, tx)
	if err != nil {
		return false, err
	}
	for _, slot := range slots {
		for _, issue := range moving {
			if slot.Issue != issue.Key {
				continue
			}
			held := fmt.Sprintf("%s stays in the parked tree of %s, though Dispatch shows it under %s: %s, beneath it, holds admission slot %d.",
				member.Key, own.Key, fact.Parent, issue.Key, slot.Index)
			if err := e.notice(ctx, tx, member.Key, record.Notice{Kind: "child-status", Role: claim.RoleArchitect, Reason: held}); err != nil {
				return false, err
			}
			return false, e.enqueue(ctx, tx, member.Key, record.ControllerNotice{Kind: record.TreeMemberMovedNotice, Reason: held})
		}
	}
	child := intake.AdoptedChild{Issue: member.Key, Parent: fact.Parent}
	var started []string
	for _, issue := range moving {
		if issue.Status != "todo" && treeStarted(issue.DispatchStatus) {
			started = append(started, issue.Key)
		}
		if err := e.moveIntoTree(ctx, tx, issue, *root, child); err != nil {
			return false, err
		}
	}
	if err := e.catchUpOnWhatTheTreeIsOwed(ctx, tx, *root); err != nil {
		return false, err
	}
	mover, person := moverOf(fact)
	notice := joinedTheTree(member.Key, root.Key, "the parked tree of "+own.Key)
	notice.Reason += ", moved there by " + mover
	if len(started) > 0 {
		named := strings.Join(started, ", ")
		notice.Reason += fmt.Sprintf(". %s already started, so it stands parked at done", named)
		if person {
			notice.Reason += fmt.Sprintf(": the controller writes %s todo with set_status to run it again, since its architect writes a child's todo only from triage", named)
		} else {
			notice.Reason += fmt.Sprintf(". A move no person made is a request to move a child, which the controller decides: it writes %s todo with set_status "+
				"to run it again only if it takes the request, since its architect writes a child's todo only from triage", named)
		}
	}
	if err := e.notice(ctx, tx, member.Key, notice); err != nil {
		return false, err
	}
	if err := e.enqueue(ctx, tx, member.Key, record.ControllerNotice{Kind: record.TreeMemberMovedNotice, Reason: notice.Reason}); err != nil {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: a parked tree's member Dispatch shows under a live tree joined it with the records beneath it", "issue", member.Key,
		"tree", root.Tree, "from", own.Key, "mover", mover, "person", person, "moved", len(moving), "started", started, "generation", member.Generation+1)
	return true, nil
}

// moverOf names the writer of fact's re-parent and says whether it is a person: the person Dispatch
// names (intake.DispatchIssue.PersonActor, a person's own credential or a session acting as one),
// else the agent session that wrote it (ActorSession), else no named writer, which is no person.
func moverOf(fact intake.DispatchIssue) (string, bool) {
	switch {
	case fact.PersonActor != "":
		return fact.PersonActor + ", a person", true
	case fact.ActorSession != "":
		return "the session " + fact.ActorSession + ", not a person", false
	default:
		return "a writer Dispatch's event does not name, so no person", false
	}
}

// treeStarted says whether a Dispatch status is one a child reaches only once it started: any
// status that is not triage, backlog, icebox, todo or done.
func treeStarted(status string) bool {
	return status != "todo" && !record.OutOfWorkflow(status)
}

// subtreeOf is member and every record of members beneath it by each record's own parent
// (record.Issue.Parent), member first and each parent before its children. The tree's root stands
// beneath no member, and a record already taken is not taken again, so a cycle of parents ends.
func subtreeOf(member record.Issue, members []record.Issue) []record.Issue {
	children := make(map[string][]record.Issue, len(members))
	for _, other := range members {
		if other.Parent != nil && !claim.IsTreeRoot(other.Key, other.Tree) {
			children[*other.Parent] = append(children[*other.Parent], other)
		}
	}
	moving := []record.Issue{member}
	taken := map[string]bool{member.Key: true}
	// The list grows as the walk reads it, so its length is read on every turn.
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

// moveIntoTree writes one member into root's tree: the queued root's adoption (Adopt) writes each
// member of the tree it brings with it this way.
//
// The record takes its next generation, with its generation's facts cleared. That generation
// fences each row of the old tree that compares the issue's generation,
// but for the old tree's suspend and tree-close rows, which still stop a claim standing in that tree
// (the daemon outbox's stopInLeftTree); the old tree's workspace removal is fenced by its tree and
// close instead (record.WorkspaceRemove). Before
// that generation is written, StopLeftTree queues the old tree's suspend for every role. A prior
// old-tree stop can finish without acting, and the new generation can fence an old issue close.
// A todo record enters the tree admitted on the repository it was first recorded with (enterChild,
// RecordedFact, recordedResolution), as an unrecorded todo child does. It starts its first phase at
// the slot the waiting line gives it, or is held at admitted while an unfinished Dispatch issue
// holds it. Any other status is written as a parked
// child at done, which a todo runs again (ReenterChild), with no hold or Dispatch chain
// (record.Issue.Ancestry: a member waits in no line).
//
// The member child names takes child's Dispatch parent; every other member keeps the parent its
// own record carries. What any member waits on is the mirror's row. Everything is written in the
// caller's transaction; the notice, the catch-up and the log line are the caller's.
func (e *Engine) moveIntoTree(ctx context.Context, tx pgx.Tx, member, root record.Issue, child intake.AdoptedChild) error {
	if member.Generation == ^uint64(0) {
		return fmt.Errorf("adopt %s into %s: generation overflows", member.Key, root.Tree)
	}
	fact := RecordedFact(member)
	if child.Issue == member.Key {
		member.Parent = record.ParentOf(child.Parent)
		fact.Parent = child.Parent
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
	if err := e.ClearGeneration(ctx, tx, member, e.now()); err != nil {
		return err
	}
	if member.Status == "todo" {
		return e.enterChild(ctx, tx, root, fact, next, false, recordedResolution(member))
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
	member.Ancestry = nil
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

// joinedTheTree is the child-status notice an adoption sends about an issue a tree takes: the owner
// walk starts at that issue's parent, so the architect that owns the parent reads that the issue
// joined and where it came from (from).
func joinedTheTree(issue, root, from string) record.Notice {
	return record.Notice{Kind: "child-status", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("%s joined the tree of %s from %s", issue, root, from)}
}

// catchUpOnWhatTheTreeIsOwed writes root's architect a catch-up when a person's decision is kept
// for the tree and nobody in it has heard it. What a person decided on an adopted issue while it
// waited is kept under that issue, so the tree it now stands in owes it (Store.UnclaimedKept
// reads by the issue's tree now). The tree's architect already runs and no ready is coming, so
// it is written a catch-up now, as a release's hand-over does (CatchUpTheTreesOwed); an
// architect that does not hear yet is written nothing, and its next start or ready names them.
//
// The queued root's adoption (Adopt) calls it: the issue it takes can carry a decision a person
// made on it while its own tree ran nothing, and a tree that hears it only at its architect's next
// launch hears it hours later or not at all.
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
