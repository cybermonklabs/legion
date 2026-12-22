package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	core "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// AdoptionRefusal says why issue cannot join tree for what its own record says, nil when it can. A
// recorded root that never ran as a tree of its own (RanAsRoot), whose tree's live root is tree's,
// is a member of that tree: whether tree is live is the caller's to read, once for every issue it
// asks about, and a release of children refuses a tree that is not live by name
// (intake.ChildNotAdoptable). A child already governed by tree needs nothing. A child governed
// by another tree, including one whose environment has not joined after takeover, is not tree's
// to adopt (intake.ChildInOtherTree) unless its governing tree will not run it again where it
// stands: a tree closed by the words of C4 (closedTreesMember), or a parked tree (parkedTreesMember).
// A live manager from a takeover must still acknowledge a handover. Each refusal is a 409 that
// names the issue and why.
//
// Two routes take a member rather than a root, each into the tree whose architect releases it
// (AdoptMember). C4 of dispatch://INFRA-3107 takes a member of a closed tree that never started a
// phase, alone. A parked tree's member is taken in any phase with its descendants that the
// parked tree still governs (Moving). Members of a live or lingering tree stay where they
// stand, as do members of a closed tree in any phase past admitted.
//
// Admission's sweep of its queue (adoptQueuedRoots) leaves a refused root queueing as a root of
// its own; a release of children answers the refusal. That sweep asks only about issues that are
// their own tree's root, so no member reaches it and nothing moves because a pass ran: only an
// architect's release adopts a member. Callers check it before Adopt or AdoptMember.
func (e *Engine) AdoptionRefusal(ctx context.Context, tx pgx.Tx, issue record.Issue, tree string) (*intake.Refusal, error) {
	governing := issue.LifecycleTree()
	if governing == tree {
		return nil, nil
	}
	taking, err := treelifecycle.TakingIn(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	if taking != "" {
		return intake.TakeInRefused(issue.Key, tree, "TAKE_IN_PENDING", "a take-in by the tree of "+taking+" is pending"), nil
	}
	if !claim.IsTreeRoot(issue.Key, governing) {
		closed, err := e.closedTreesMember(ctx, tx, issue)
		if err != nil {
			return nil, err
		}
		if !closed {
			parked, err := e.parkedTreesMember(ctx, tx, issue)
			if err != nil {
				return nil, err
			}
			if !parked {
				return intake.ChildInOtherTree(issue.Key, governing, tree), nil
			}
		}
		return e.AdoptionManagerRefusal(ctx, tx, tree, issue)
	}
	ran, err := e.RanAsRoot(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	if ran != "" {
		return intake.ChildNotAdoptable(issue.Key, tree, ran), nil
	}
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	return e.AdoptionManagerRefusal(ctx, tx, tree, members...)
}

// AdoptionManagerRefusal protects each issue an ordinary release would move. A takeover may
// keep the parent, so its live manager can be elsewhere even after the lifecycle tree parked.
// Use the acquisition rule for that claim: a release carries no takeover acknowledgement.
func (e *Engine) AdoptionManagerRefusal(ctx context.Context, tx pgx.Tx, tree string, issues ...record.Issue) (*intake.Refusal, error) {
	var census takeInCensus
	for _, issue := range issues {
		if issue.Managing == "" || issue.Managing == tree {
			continue
		}
		project, err := claim.ProjectToken(issue.Project)
		if err != nil {
			return nil, err
		}
		request := core.AcquireRequest{Issue: issue.Key, Tree: tree}
		if err := e.takeInManager(ctx, tx, project, issue, &census, &request); err != nil {
			return nil, err
		}
		if core.Acquire(request).Outcome == core.AcquireUnacknowledged {
			return intake.ChildInOtherTree(issue.Key, issue.ManagingTree(), tree), nil
		}
	}
	return nil, nil
}

// releasedToFirstStep says whether a release by tree would take issue, which the record holds in
// another tree, into a run there that starts at a first step, the step that takes the newest plan
// an owner of the issue gave (planFirstStep, record.OwnersNewestPlan). An architect of tree gives
// such an issue its plan before that release (register_plan, at generation 0, intake.PlanGiven's
// Adopting), as it gives one to an issue the daemon has not recorded. Each adoption writes the
// issue at its next generation (moveIntoTree), so no plan of the generation the record holds now
// is the one that run keeps. It decides as the release does. The release adopts the issue
// (AdoptionRefusal), and the issue is no next change of its own. A record of status todo enters
// the tree admitted (enterChild), and its first step is the line's. Every other record is parked
// at done, and the release's todo is a request for new work on it, which RouteRequest routes: it
// runs it again at a first step (ReenterChild) only where that request runs as today
// (record.RequestRunsToday), and starts a next change, whose first step takes no earlier generation's
// plan (ownersPlanForFirstStep), or waits for the read of its merge otherwise. It is false for
// tree "" and for an issue that tree already governs.
func (e *Engine) releasedToFirstStep(ctx context.Context, tx pgx.Tx, issue record.Issue, tree string) (bool, error) {
	if tree == "" || issue.LifecycleTree() == tree || record.OnNextChange(issue) {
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

// closedTreesMember says whether member is the member C4 of dispatch://INFRA-3107 lets another
// tree take: it stands at phase.Admitted, so it never started a phase, and its own tree's root is
// recorded, finished (record.DoneStatus) and has no linger left to run (record.Lingering, read
// against the engine's clock). Those are the records the held list reads tree_closed over
// (record.HeldReasonOf), read in the same words, so a release is accepted for an issue the tick
// says is held for a closed tree and never for one it says anything else of. The two lists are
// not the same list: the word covers a root whose linger is still running as well, where no
// release is accepted yet, and a member past admitted, which no release takes. A member that
// holds a slot reads no word at all, since it stands in admission.active. So the members a
// release may take are the members reading tree_closed that stand at admitted, whose root's
// linger has ended and that hold no slot, which the caller reads (below).
//
// The linger is the one still running, never Issue.Lingers, which answers whether a deadline was
// ever armed: every close arms one (beginLinger) and nothing but a re-admission or a request on
// the root clears it (admit's readmit and continueChange), so the broader reading would refuse
// every member of every tree the daemon has ever closed, which is the whole of what C4 opens.
//
// Status is the daemon's own status field, never DispatchStatus: it is what record.OutOfWorkflow
// reads and what the linger's own hand-over of a closed tree's members reads, so the word, the
// hand-over and this agree about one root. The phase is read before the root, because a member in
// a later phase is refused whatever its root says and needs no read of its own.
//
// Whether the member holds an admission slot is the caller's to read, once for every issue it
// asks about, as the liveness of the tree that takes it is: C4 covers a member that holds none,
// and a release of children refuses one that does by name (admit's adoptChildren).
func (e *Engine) closedTreesMember(ctx context.Context, tx pgx.Tx, member record.Issue) (bool, error) {
	if member.Phase != phase.Admitted {
		return false, nil
	}
	// A member whose generation is a next change is work the daemon started after its own merge
	// (record.OnNextChange, D10): another tree's release would clear that change with the whole
	// new record it writes (moveIntoTree), so no release takes it, and it waits at admitted until
	// its own tree runs again.
	if record.OnNextChange(member) {
		return false, nil
	}
	root, err := e.store.Issue(ctx, tx, member.LifecycleTree())
	if err != nil || root == nil {
		return false, err
	}
	return root.Status == record.DoneStatus && !record.Lingering(*root, e.now()), nil
}

// parkedTreesMember says whether member stands in a parked tree, which a release takes it out of
// with its subtree: its own tree's root is recorded and parked (record.ParkedPastLinger: in
// backlog or icebox with no linger left to run, read against the engine's clock). Those are the
// records the held list reads tree_parked over (record.HeldReasonOf), read by the same rule, so a
// release takes a member the tick says is held for a parked tree, and never one of a tree still in
// its linger, whose root a reopen inside the linger brings back with every member where it stood.
//
// Neither its phase nor a next change of its own is read. The park ended every run of the tree, and
// only the root's re-admission would resume one where it stands. The adoption parks a member that is
// not todo at done (moveIntoTree), and the todo of the release that takes it runs it again in the
// tree that takes it, a run that carries every open request of the issue (ReenterChild).
func (e *Engine) parkedTreesMember(ctx context.Context, tx pgx.Tx, member record.Issue) (bool, error) {
	root, err := e.store.Issue(ctx, tx, member.LifecycleTree())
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
	members, err := e.treeMembers(ctx, tx, member)
	if err != nil {
		return nil, false, err
	}
	return subtreeOf(member, members), true, nil
}

// subtreeOf is member and every record of members beneath it by each record's own parent
// (record.Issue.Parent), member first and each parent before its children. The tree's root stands
// beneath no member, and a record already taken is not taken again, so a cycle of parents ends.
func subtreeOf(member record.Issue, members []record.Issue) []record.Issue {
	children := make(map[string][]record.Issue, len(members))
	for _, other := range members {
		if other.Parent != nil && !claim.IsTreeRoot(other.Key, other.LifecycleTree()) {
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
	if fact.Parent == "" || fact.Parent == issue.ToldParent || !issue.IsManagingRoot() {
		return nil
	}
	ran, err := e.RanAsRoot(ctx, tx, *issue)
	if err != nil || ran == "" {
		return err
	}
	parent, err := e.store.Issue(ctx, tx, fact.Parent)
	if err != nil || parent == nil {
		return err
	}
	parentTree := parent.ManagingTree()
	if parentTree == issue.ManagingTree() {
		return nil
	}
	if fact.DaemonActor {
		taking, err := treelifecycle.TakingIn(ctx, tx, []string{issue.Key})
		if err != nil || taking == parentTree {
			return err
		}
	}
	root, err := e.store.Issue(ctx, tx, parentTree)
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
// parent's tree, as a child-status notice. The issue must still manage itself and still be told
// under that parent. The words name R1's path where the
// read found it open on the parent and the record does not show the parent accepted
// (record.Accepted), and are today's words otherwise (reparentedWords).
func (e *Engine) reparentRead(ctx context.Context, tx pgx.Tx, fact intake.ReparentRead) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.ToldParent != fact.Parent || !issue.IsManagingRoot() {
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
	members, err := e.treeMembers(ctx, tx, issue)
	if err != nil {
		return err
	}
	return e.adoptRoot(ctx, tx, issue, root, child, members, nil)
}

func (e *Engine) adoptRoot(ctx context.Context, tx pgx.Tx, issue, root record.Issue, child intake.AdoptedChild, members []record.Issue, moved map[string]uint64) error {
	generation, err := e.moveMembersIntoTree(ctx, tx, issue.Key, root, child, members, moved)
	if err != nil {
		return err
	}
	if err := e.catchUpOnWhatTheTreeIsOwed(ctx, tx, root); err != nil {
		return err
	}
	if err := e.notice(ctx, tx, issue.Key, joinedTheTree(issue.Key, root.Key, "the admission queue")); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a queued root joined a live tree", "issue", issue.Key, "tree", root.Tree, "generation", generation)
	return nil
}

func (e *Engine) moveMembersIntoTree(ctx context.Context, tx pgx.Tx, key string, root record.Issue, child intake.AdoptedChild, members []record.Issue, moved map[string]uint64) (uint64, error) {
	var generation uint64
	for i := range members {
		written, err := e.moveIntoTree(ctx, tx, members[i], root, child)
		if err != nil {
			return 0, err
		}
		if members[i].Key == key {
			generation = written
		}
		if moved != nil {
			moved[members[i].Key] = written
		}
	}
	return generation, nil
}

// moveIntoTree writes one member into root's tree, which is the whole of what either adoption
// route does to a record: the queued root's, for each member of the tree it brings with it
// (Adopt), and a released member's, for each record its release moves (AdoptMember). It is
// written once here, so that the two routes cannot come to record one issue differently.
//
// The record takes its next generation, with its hand-over fence deleted and its generation's facts
// cleared. That generation fences each row of the old tree that compares the issue's generation,
// but for the old tree's suspend and tree-close rows, which still stop a claim standing in that tree
// (the daemon outbox's stopInLeftTree); the old tree's workspace removal is fenced by its tree and
// linger instead (record.WorkspaceRemove). Before
// that generation is written, StopLeftTree queues the old tree's suspend for every role. A prior
// old-tree stop can finish without acting, and the new generation can fence an old issue close.
// A todo record enters the tree admitted on the repository it was first recorded with (enterChild,
// RecordedFact, recordedResolution), as an unrecorded todo child does. It starts its first phase at
// the slot the waiting line gives it, or is held at admitted while an unfinished Dispatch issue
// holds it. Any other status is written as a parked
// child at done, which a todo runs again (ReenterChild), with no linger, hold or Dispatch chain
// (record.Issue.Ancestry: a member waits in no line).
//
// child is the release's own read of the issue it names (intake.AdoptedChild). The member it
// names takes that Dispatch parent. The blockers that read found hold it through the mirror,
// which the release's intake.ChildAdoption fact wrote before this ran (blockers' Mirror), and
// not through enterChild, which reads no blocker. Every other member keeps the parent its own
// record carries and the mirror's row alone. Everything is written in the caller's transaction;
// the notice, the catch-up and the log line are each route's own.
func (e *Engine) moveIntoTree(ctx context.Context, tx pgx.Tx, member, root record.Issue, child intake.AdoptedChild) (uint64, error) {
	if member.Generation == ^uint64(0) {
		return 0, fmt.Errorf("adopt %s into %s: generation overflows", member.Key, root.Tree)
	}
	if child.Issue == member.Key {
		member.Parent = record.ParentOf(child.Parent)
		if child.TakenIn && child.Status != "" && child.Seq >= member.LastDispatchSeq {
			member.LastDispatchSeq, member.Status, member.DispatchStatus = child.Seq, child.Status, child.Status
		}
	}
	fact := RecordedFact(member)
	if child.Issue == member.Key {
		fact.Blockers = child.BlockedBy
	}
	next := member.Generation + 1
	if member.Tree != root.Tree {
		if err := e.StopLeftTree(ctx, tx, member); err != nil {
			return 0, err
		}
	}
	// Each branch below writes the member's next generation with no hold, and moves no task of the
	// run it leaves, so a task held with the member runs again where it stands (ReleaseHeldTasks).
	if err := e.ReleaseHeldTasks(ctx, tx, member); err != nil {
		return 0, err
	}
	if err := e.store.DeleteHandover(ctx, tx, member.Key); err != nil {
		return 0, err
	}
	if err := e.ClearGeneration(ctx, tx, member, e.now()); err != nil {
		return 0, err
	}
	// A release starts a new generation only after the eligibility and live-manager checks.
	// The superseded manager must not own the new generation. A take-in clears its managers
	// when it settles the full move.
	if member.Managing != "" && !child.TakenIn {
		if err := e.store.DeleteIssueManagers(ctx, tx, []string{member.Key}); err != nil {
			return 0, err
		}
		member.Managing, member.ManagedAway = "", false
	}
	if member.Status == "todo" || child.TakenIn && !record.OutOfWorkflow(member.Status) {
		if err := e.enterChild(ctx, tx, root.Tree, root.Project, fact, next, false, recordedResolution(member)); err != nil {
			return 0, err
		}
		return next, nil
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
	if err := e.WriteIssue(ctx, tx, member); err != nil {
		return 0, err
	}
	return member.Generation, nil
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
// joined and where it came from. Both routes send it, each naming its own from: a queued root with
// its own tree's members (Adopt) comes from the admission queue, and a member of a closed or a
// parked tree that a release takes (AdoptMember) comes from that tree of its old root.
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
// Both adoption routes call it, the queued root's (Adopt) and a released member's (AdoptMember):
// the issue each takes can carry a decision a person made on it while its own tree ran nothing,
// and a tree that hears it only at its architect's next launch hears it hours later or not at
// all.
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
	return e.adoptMember(ctx, tx, member, root, child, moving, parked, nil)
}

func (e *Engine) adoptMember(ctx context.Context, tx pgx.Tx, member, root record.Issue, child intake.AdoptedChild, moving []record.Issue, parked bool, moved map[string]uint64) error {
	generation, err := e.moveMembersIntoTree(ctx, tx, member.Key, root, child, moving, moved)
	if err != nil {
		return err
	}
	if err := e.catchUpOnWhatTheTreeIsOwed(ctx, tx, root); err != nil {
		return err
	}
	source := member.LifecycleTree()
	from, logged := "the closed tree of "+source, "workflow: a closed tree's member joined a live tree"
	if parked {
		from, logged = "the parked tree of "+source, "workflow: a parked tree's member joined a live tree with the records beneath it"
	}
	if err := e.notice(ctx, tx, member.Key, joinedTheTree(member.Key, root.Key, from)); err != nil {
		return err
	}
	e.logOnCommit(ctx, logged, "issue", member.Key, "tree", root.Tree, "from", source, "moved", len(moving),
		"generation", generation)
	return nil
}
