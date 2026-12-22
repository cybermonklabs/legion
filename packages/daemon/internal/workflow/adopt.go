package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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

// AdoptMember follows member's committed Dispatch parent link, which fact, member's own event,
// shows: the member joins the parent tree with the records beneath it, keeping their generations
// and plans. A move after linger restores only work that would otherwise survive the close.
// Other work stays paused. Only a change to the member's own link starts a move of its subtree,
// immediately or after its hold ends (memberMoveOwed, followOwedMoves).
// The old tree's linger holds the move back, and a reopen ends that linger with its members in
// place. Other holds include a parent the daemon has not
// recorded; a parent whose tree is not live; an admission slot an issue of the move holds, since
// that work still belongs to the old tree; a run of an issue of the move that is open in its old
// tree (JoinTree); a pending workflow summary on either the moving subtree or the destination
// chain; and, in a closed tree, the open next change of an issue of the move. A member out of the
// workflow moves at its link if nothing holds it; a member at work must also have no open run or
// slot in the moving subtree.
// A link to a parent of another project, or to one in the member's own tree, moves and owes nothing.
func (e *Engine) AdoptMember(ctx context.Context, tx pgx.Tx, member *record.Issue, fact intake.DispatchIssue) (bool, error) {
	if claim.IsTreeRoot(member.Key, member.Tree) {
		return false, nil
	}
	if fact.Parent == intake.ParentKey(member.Parent) {
		// The event moved no link, so the member moves only where an earlier event of its own moved
		// this one and the move is owed.
		if fact.Parent == "" {
			return false, nil
		}
		owed, err := e.store.Processed(ctx, tx, memberMoveOwed, owedMoveID(*member, fact.Parent))
		if err != nil || !owed {
			return false, err
		}
		moved, err := e.adoptMember(ctx, tx, member, fact.Parent, fact.Seq, nil, nil)
		return len(moved) > 0, err
	}
	// A new viable link replaces the old obligation. Only a final drop restores hand-over.
	if err := e.forgetOwedMoves(ctx, tx, *member); err != nil {
		return false, err
	}
	if fact.Parent == "" || fact.Parent == member.Tree {
		return false, deferMoveHandOver(ctx, *member)
	}
	moved, err := e.adoptMember(ctx, tx, member, fact.Parent, fact.Seq, &fact, nil)
	return len(moved) > 0, err
}

// memberMoveClosedLinger records that the held next changes of this close can move. A hand-over
// still needs its own member's disposition; the root marker alone cannot authorize it.
const memberMoveClosedLinger = "member-move-closed-linger"

// moveLingerID identifies the close by its root and generation, not the member's generation.
func moveLingerID(root record.Issue) string {
	return fmt.Sprintf("%s:%d", root.Key, root.Generation)
}

// memberMoveOwed is the processed-event source of a member move held back: a parent link the
// member's own event moved that AdoptMember could not follow then. Its event id is owedMoveID's.
// The mark is what lets a later decision follow the link once nothing holds it: a member moves
// only where its own link moved, never where it stands beneath a member its tree handed over or gave
// up, and the record alone cannot tell the two apart. The member's next link of its own forgets the
// mark (AdoptMember), and so does the move it owed.
const memberMoveOwed = "member-move-owed"

// owedMoveID names member's owed move to parent at member's placement
// (record.Issue.DesignNewsPlacement), which each move of the member raises, so a move made since
// leaves the mark behind. A Dispatch key holds no colon, so the id's text before its first colon is
// the member's key (owedMember).
func owedMoveID(member record.Issue, parent string) string {
	return fmt.Sprintf("%s:%s:%d", member.Key, parent, member.DesignNewsPlacement)
}

// owedMember is the key of the member whose owed move id names (owedMoveID).
func owedMember(id string) string {
	key, _, _ := strings.Cut(id, ":")
	return key
}

// forgetOwedMoves clears this member's old move marks, not its close disposition.
func (e *Engine) forgetOwedMoves(ctx context.Context, tx pgx.Tx, member record.Issue) error {
	ids, err := record.ProcessedUnder(ctx, tx, memberMoveOwed, member.Key+":")
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := e.store.ForgetProcessed(ctx, tx, memberMoveOwed, id); err != nil {
			return err
		}
	}
	return nil
}

// StageDispatchSummaries records which summaries will reach the workflow, before the listing
// reconciles them. A summary may have to wait for the Dispatch consumer. The mirror also stores
// reads that never reach the workflow, so its sequence alone cannot show that a move must wait.
func (e *Engine) StageDispatchSummaries(ctx context.Context, tx pgx.Tx, summaries []intake.DispatchIssue) error {
	if len(summaries) == 0 {
		return nil
	}
	keys, sequences := make([]string, len(summaries)), make([]int64, len(summaries))
	for i, summary := range summaries {
		keys[i], sequences[i] = summary.Key, summary.Seq
	}
	return e.store.StageDispatchSummaries(ctx, tx, keys, sequences)
}

// FollowOwedMoves decides again every member move owed (followOwedMoves), and answers whether any
// member moved. Admission's pass calls it after releasing slots and before promoting the line.
// Settlement uses the same pending-summary fence on both ends of the move.
func (e *Engine) FollowOwedMoves(ctx context.Context, tx pgx.Tx) (bool, error) {
	moved, err := e.followOwedMoves(ctx, tx)
	return len(moved) > 0, err
}

// followOwedMoves decides again each member move owed (memberMoveOwed) of a member of the engine's
// project, and answers the key of each issue a move moved: the daemon of another project that
// shares the store decides that project's own. It reads the marks, then the record of each member
// they name, so a member that owes no move costs no read. A mark whose member is gone, is a tree
// root, or moved since (owedMoveID's placement) is forgotten; one whose member's record does not show
// the link yet waits for the record. A fact can lift a hold without writing the member, for
// example by releasing a descendant's run or recording its parent. The scan is bounded by the
// owed marks, not by the project's issues. Missing parents and lingering sources stop before a
// subtree read, and the remaining candidates share one read of the slots in this sweep.
func (e *Engine) followOwedMoves(ctx context.Context, tx pgx.Tx) ([]string, error) {
	marked, err := record.ProcessedUnder(ctx, tx, memberMoveOwed, "")
	if err != nil {
		return nil, err
	}
	if len(marked) == 0 {
		return nil, nil
	}
	var ids, keys []string
	seen := make(map[string]bool, len(marked))
	for _, id := range marked {
		key := owedMember(id)
		if e.ofAnotherProject(key) {
			continue
		}
		ids = append(ids, id)
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	members, err := e.store.IssuesByKey(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]record.Issue, len(members))
	for _, member := range members {
		byKey[member.Key] = member
	}
	var moved []string
	var slots moveSlots
	for _, id := range ids {
		key := owedMember(id)
		member, ok := byKey[key]
		// A member an earlier move of this loop carried has moved since its record was read.
		if !ok || claim.IsTreeRoot(member.Key, member.Tree) || slices.Contains(moved, key) ||
			!strings.HasSuffix(id, fmt.Sprintf(":%d", member.DesignNewsPlacement)) {
			if err := e.store.ForgetProcessed(ctx, tx, memberMoveOwed, id); err != nil {
				return moved, err
			}
			continue
		}
		if member.Parent == nil || owedMoveID(member, *member.Parent) != id {
			continue
		}
		took, err := e.adoptMember(ctx, tx, &member, *member.Parent, 0, nil, &slots)
		if err != nil {
			return moved, err
		}
		moved = append(moved, took...)
		if len(took) > 0 {
			slots.loaded = false
		}
	}
	return moved, nil
}

// moveSlots caches one read for a retry sweep. JoinTree does not change admission slots.
type moveSlots struct {
	rows   []record.Slot
	loaded bool
}

// read makes the first slot read of a sweep or reuses its snapshot until a move invalidates it.
func (s *moveSlots) read(ctx context.Context, tx pgx.Tx, store record.Store) ([]record.Slot, error) {
	if s == nil {
		return store.Slots(ctx, tx)
	}
	if !s.loaded {
		rows, err := store.Slots(ctx, tx)
		if err != nil {
			return nil, err
		}
		s.rows, s.loaded = rows, true
	}
	return s.rows, nil
}

// adoptMember decides member's move under parentKey, the parent its own link names: the link fact,
// member's own event, moved now, or, where fact is nil, one an earlier event of its own moved, whose
// move is owed. It returns the keys moved, member's first. through is the sequence being applied
// for member, or zero during settlement. A blocked move remains owed, and a link that cannot
// take the member into another tree owes nothing. At linger close, owing keeps the member for
// that move instead of handing it over as a root.
func (e *Engine) adoptMember(ctx context.Context, tx pgx.Tx, member *record.Issue, parentKey string, through int64, fact *intake.DispatchIssue, slotRead *moveSlots) ([]string, error) {
	hold := func() ([]string, error) {
		if fact == nil {
			return nil, nil
		}
		_, err := e.store.MarkProcessed(ctx, tx, memberMoveOwed, owedMoveID(*member, parentKey))
		return nil, err
	}
	drop := func() ([]string, error) {
		if fact == nil {
			if err := e.forgetOwedMoves(ctx, tx, *member); err != nil {
				return nil, err
			}
		}
		return nil, deferMoveHandOver(ctx, *member)
	}
	if e.ofAnotherProject(parentKey) {
		return drop()
	}
	parent, err := e.store.Issue(ctx, tx, parentKey)
	if err != nil {
		return nil, err
	}
	if parent == nil {
		return hold()
	}
	if parent.Project != member.Project || parent.Tree == member.Tree {
		return drop()
	}
	root := parent
	if !claim.IsTreeRoot(parent.Key, parent.Tree) {
		if root, err = e.store.Issue(ctx, tx, parent.Tree); err != nil {
			return nil, err
		}
	}
	if root == nil {
		return hold()
	}
	if root.Project != member.Project {
		return drop()
	}
	source, err := e.store.Issue(ctx, tx, member.Tree)
	if err != nil {
		return nil, err
	}
	now := e.now()
	if source == nil || record.Lingering(*source, now) {
		return hold()
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil {
		return nil, err
	}
	if !live {
		return hold()
	}
	members, err := e.store.TreeIssues(ctx, tx, member.Tree)
	if err != nil {
		return nil, err
	}
	moving := subtreeOf(*member, members)
	closedTree := source.Status == record.DoneStatus
	var afterClose bool
	if source.Lingers() {
		afterClose, err = e.store.Processed(ctx, tx, memberMoveClosedLinger, moveLingerID(*source))
		if err != nil {
			return nil, err
		}
	}
	if closedTree && !afterClose && slices.ContainsFunc(moving, record.OnNextChange) {
		return hold()
	}
	slots, err := slotRead.read(ctx, tx, e.store)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(moving, func(issue record.Issue) bool {
		return slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == issue.Key })
	}) {
		return hold()
	}
	keys := make([]string, len(moving))
	for i := range moving {
		keys[i] = moving[i].Key
	}
	// A staged summary may change a link on either end of the move. Wait for it, not for a
	// mirror-only read that carries no pending workflow fact.
	ahead, err := e.store.DispatchSummaryAhead(ctx, tx, keys, parent.Key, root.Key, member.Key, through)
	if err != nil {
		return nil, err
	}
	if ahead {
		return hold()
	}
	var deadlinePause string
	if source.Lingers() || record.ParkedPastLinger(*source, now) {
		deadlinePause = lingerPauseStatus(source.Status)
	}
	moving[0].Parent = record.ParentOf(parentKey)
	starts, marks, parked, err := e.carriedLingerWork(ctx, tx, moving, *source, afterClose, deadlinePause)
	if err != nil {
		return nil, err
	}
	if len(starts) > 0 {
		running, err := record.TreeRunning(ctx, e.store, tx, *root, e.cfg.Steps)
		if err != nil {
			return nil, err
		}
		if !running {
			return hold()
		}
	}
	joined, err := e.JoinTree(ctx, tx, moving, *root)
	if err != nil {
		return nil, err
	}
	if !joined {
		return hold()
	}
	if fact == nil {
		if err := e.forgetOwedMoves(ctx, tx, *member); err != nil {
			return nil, err
		}
	}
	for _, mark := range marks {
		if err := e.store.ForgetProcessed(ctx, tx, mark.source, mark.event); err != nil {
			return nil, err
		}
	}
	closedTree = closedTree || afterClose
	*member = moving[0]
	var queued []bool
	if parked && len(starts) > 0 {
		queued = make([]bool, len(starts))
	}
	for i, start := range starts {
		var receipt *bool
		if queued != nil && !start.keepClaims {
			receipt = &queued[i]
		}
		if err := e.resumeMovedMember(ctx, tx, moving[start.index], *root, start.keepClaims, receipt); err != nil {
			return nil, err
		}
	}
	if err := e.catchUpOnWhatTheTreeIsOwed(ctx, tx, *root); err != nil {
		return nil, err
	}
	from := "the tree of " + source.Key
	switch {
	case parked:
		from = "the parked tree of " + source.Key
	case closedTree:
		from = "the closed tree of " + source.Key
	}
	notice := joinedTheTree(member.Key, root.Key, from)
	if err := e.notice(ctx, tx, member.Key, notice); err != nil {
		return nil, err
	}
	if !parked {
		return keys, nil
	}
	mover, byPerson := moverOf(fact)
	key, reason := member.Key, notice.Reason+"."+mover
	send := func(ctx context.Context, tx pgx.Tx) error {
		var restarted []string
		for i, started := range queued {
			if started {
				restarted = append(restarted, moving[starts[i].index].Key)
			}
		}
		if len(restarted) == 0 {
			reason += " No merger restart was queued."
		} else {
			reason += " Restarted merger work for " + strings.Join(restarted, ", ") + " (start queued)."
		}
		if byPerson {
			reason += " Set paused issues to todo separately if they should resume."
		} else {
			reason += " Decide whether to resume paused issues. Set each issue you resume to todo separately."
		}
		return e.enqueue(ctx, tx, key, record.ControllerNotice{Kind: record.TreeMemberMovedNotice, Reason: reason})
	}
	pending := 0
	after := func(ctx context.Context, tx pgx.Tx) error {
		pending--
		if pending == 0 {
			return send(ctx, tx)
		}
		return nil
	}
	for _, start := range starts {
		if !start.keepClaims && afterStarts(ctx, moving[start.index].Key, after) {
			pending++
		}
	}
	if pending > 0 {
		return keys, nil
	}
	return keys, send(ctx, tx)
}

type moveHandOver struct {
	key, tree  string
	generation uint64
	placement  int64
}

// deferMoveHandOver lets link and status observations settle before a final drop is resolved.
// A descendant may have been withheld by the close without owing a link of its own.
func deferMoveHandOver(ctx context.Context, member record.Issue) error {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	runs.moveHandOvers = append(runs.moveHandOvers, moveHandOver{member.Key, member.Tree, member.Generation, member.DesignNewsPlacement})
	return nil
}

// restoreMoveHandOvers resolves only work the actual close kept for a move that is now cancelled.
// A descendant or ancestor with its own surviving move still owns that part of the subtree.
func (e *Engine) restoreMoveHandOvers(ctx context.Context, tx pgx.Tx, dropped []moveHandOver) ([]string, error) {
	var restored []string
	for _, move := range dropped {
		member, err := e.store.Issue(ctx, tx, move.key)
		if err != nil {
			return nil, err
		}
		if member == nil || member.Tree != move.tree || member.Generation != move.generation || member.DesignNewsPlacement != move.placement {
			continue
		}
		root, err := e.store.Issue(ctx, tx, move.tree)
		if err != nil {
			return nil, err
		}
		if root == nil || !root.Lingers() {
			continue
		}
		closed, err := e.store.Processed(ctx, tx, memberMoveClosedLinger, moveLingerID(*root))
		if err != nil {
			return nil, err
		}
		if !closed {
			continue
		}
		members, err := e.store.TreeIssues(ctx, tx, root.Tree)
		if err != nil {
			return nil, err
		}
		owing, err := e.owing(ctx, tx, members)
		if err != nil {
			return nil, err
		}
		for _, child := range subtreeOf(*member, members) {
			if owing[child.Key] {
				continue
			}
			disposition, mark, err := readLingerMoveDisposition(ctx, tx, *root, child)
			if err != nil {
				return nil, err
			}
			if mark.source == "" {
				continue
			}
			if err := e.store.ForgetProcessed(ctx, tx, mark.source, mark.event); err != nil {
				return nil, err
			}
			if disposition.work == lingerMoveNone || record.OutOfWorkflow(child.Status) {
				continue
			}
			current, err := e.store.Handover(ctx, tx, child.Key)
			if err != nil {
				return nil, err
			}
			if current != nil && current.Tree == root.Tree && current.Generation == root.Generation {
				continue
			}
			if err := e.handOver(ctx, tx, *root, child); err != nil {
				return nil, err
			}
			restored = append(restored, child.Key)
		}
	}
	return restored, nil
}

// owing is the key of each of members whose own move out of its tree is owed under the link its
// record shows (memberMoveOwed), and of each record beneath such a member, which that move takes
// with it (subtreeOf).
func (e *Engine) owing(ctx context.Context, tx pgx.Tx, members []record.Issue) (map[string]bool, error) {
	ids, err := record.ProcessedUnder(ctx, tx, memberMoveOwed, "")
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	owing := map[string]bool{}
	for _, member := range members {
		if member.Parent == nil || claim.IsTreeRoot(member.Key, member.Tree) || !slices.Contains(ids, owedMoveID(member, *member.Parent)) {
			continue
		}
		for _, moving := range subtreeOf(member, members) {
			owing[moving.Key] = true
		}
	}
	return owing, nil
}

// JoinTree moves issues into root's tree, each at its own generation with its plan, claims and pods,
// once no run of any of them is open but one a start of this fact opened, and answers whether it
// moved them. A claim runs in one tree, and a start in another stops it there first, so a run open
// in the old tree would lose its agent; a start of this fact has reached no lane, and its queued row
// moves with the issue (record.Store.RetreeQueuedStarts). Each issue stops what its old tree runs of
// it (StopLeftTree), loses that tree's hand-over fence and its design news placement, and is written
// as its caller set it with root's tree and project, no ancestry and no linger; issues is left as
// written. An issue's admission slot and slot binding stay as they are. An issue already in root's
// tree stays as it is.
func (e *Engine) JoinTree(ctx context.Context, tx pgx.Tx, issues []record.Issue, root record.Issue) (bool, error) {
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		if issue.Tree != root.Tree {
			keys = append(keys, issue.Key)
		}
	}
	if len(keys) == 0 {
		return true, nil
	}
	open, err := e.store.OpenRuns(ctx, tx, keys)
	if err != nil {
		return false, err
	}
	started := startedInFact(ctx)
	if slices.ContainsFunc(open, func(run record.Run) bool { return !slices.Contains(started, run.Ref) }) {
		return false, nil
	}
	if err := e.store.ResetDesignNewsPlacement(ctx, tx, keys); err != nil {
		return false, err
	}
	for i := range issues {
		issue := &issues[i]
		if issue.Tree == root.Tree {
			continue
		}
		left := *issue
		if err := e.StopLeftTree(ctx, tx, left); err != nil {
			return false, err
		}
		if err := e.store.DeleteHandover(ctx, tx, issue.Key); err != nil {
			return false, err
		}
		issue.Tree, issue.Project, issue.Ancestry, issue.LingerUntil = root.Tree, root.Project, nil, nil
		if err := e.WriteIssue(ctx, tx, *issue); err != nil {
			return false, err
		}
		if err := e.store.RetreeQueuedStarts(ctx, tx, left, *issue); err != nil {
			return false, err
		}
	}
	return true, nil
}

// moverOf identifies the mover for the controller's notice. It also distinguishes
// a person's move from a request the controller still needs to judge for itself.
func moverOf(fact *intake.DispatchIssue) (string, bool) {
	switch {
	case fact == nil:
		return " The move waited for the old linger to end and the destination parent to be recorded in a live tree." +
			" It also waited for pending Dispatch summaries on either side of the move, open runs, and slots." +
			" A restart needs the destination tree running.", false
	case fact.ParentChanged && fact.DispatchUser() != "":
		return fmt.Sprintf(" %s moved it.", fact.DispatchUser()), true
	case fact.ParentChanged && fact.PersonsOwnStatus() && fact.ActorSession != "":
		return fmt.Sprintf(" A person moved it through session %s.", fact.ActorSession), true
	case fact.ParentChanged && fact.StatusSession() != "":
		return fmt.Sprintf(" Session %s requested the move.", fact.StatusSession()), false
	default:
		return " Dispatch did not identify the mover in this observation.", false
	}
}
