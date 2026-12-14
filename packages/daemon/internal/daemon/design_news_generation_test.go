package daemon

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The cases here hold to one rule: what a prompt told counts, and folds, only in the run it was
// rendered in. A clear of a generation deletes what the holders of each issue it covers took
// (record.Postgres.clearGeneration), and the write beside it raises the issue's generation (a child
// set back to todo, an issue moved into another tree) or its tree root's (a root set back to todo).
// A delivery's copy of what its prompt carried outlives that clear: the claim is kept, and the turn
// of a prompt sent before the clear can start, or end, after it. Counted by issue, audience, step
// and version alone, that copy would tell the next run news nothing told it and write over the
// baseline the next run's own first phase took. Each case runs through the daemon's own parts, as
// the newsPathRig cases do.

// generationRig is a tree of a root in implementing and a child whose reviewer holds its phase
// between turns, every audience having taken version 4 of the spec, which stands approved.
func generationRig(t *testing.T) (*newsPathRig, *supervise.Machine, *fake.Conn, claim.Token) {
	t.Helper()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.told(pathChild, record.AudienceHolder, 4)
	reviewer, conn, token := r.reviewerBetweenTurns(pathChild)
	return r, reviewer, conn, token
}

// approve is a writer saving version of the root's spec and a person approving it: the draft
// replaces no approved version, and the approval raises the version the record holds, whose news
// the role messages either queued carry.
func (r *newsPathRig) approve(version int) {
	r.t.Helper()
	r.dispatchEvent(intake.DispatchArtifactVersion, version)
	r.dispatchEvent(intake.DispatchArtifactApproved, version)
	r.run(ofKind(record.OutboxKindRoleMessage))
}

// statusEvent is a Dispatch event of key carrying status and the label that hands the issue to
// Legion, as a person's move of it in Dispatch reaches the daemon, applied through the engine and
// then admission.
func (r *newsPathRig) statusEvent(key, status string) {
	r.t.Helper()
	issue := readIssue(r.t, r.pool, key)
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: issue.Repo, Seq: issue.LastDispatchSeq + 1, Type: "issue.updated",
		Status: status, Title: issue.Title, Rank: issue.Rank, HandedOver: true}
	if issue.Parent != nil {
		fact.Parent = *issue.Parent
	}
	applyFact(r.t, r.pool, "dispatch", fmt.Sprintf("status-%s-%s-%d", key, status, fact.Seq), fact, r.engine, r.admission)
}

// reenter is a person setting key, a child of the rig's live tree, back to todo: its run starts
// again as its next generation, and the clear of the last one empties what its holders took
// (workflow's ReenterChild).
func (r *newsPathRig) reenter(key string) {
	r.t.Helper()
	before := readIssue(r.t, r.pool, key)
	r.statusEvent(key, "todo")
	if after := readIssue(r.t, r.pool, key); after.Generation != before.Generation+1 || after.Tree != before.Tree {
		r.t.Fatalf("%s = %+v after its todo, want generation %d in the tree of %s: the re-entry this case is about never happened",
			key, after, before.Generation+1, before.Tree)
	}
}

// toldRows is how many rows the told table itself holds of issue, whatever a credit adds to the
// read of them.
func (r *newsPathRig) toldRows(issue string) int {
	r.t.Helper()
	var rows int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from design_news_told where issue = $1`, issue).Scan(&rows); err != nil {
		r.t.Fatalf("count the told rows of %s: %v", issue, err)
	}
	return rows
}

// wantUntold fails the test unless issue's holder took no version of the spec, as every reader
// reads it: the state a clear of its generation leaves until its next run takes its own baseline.
func (r *newsPathRig) wantUntold(when, issue string) {
	r.t.Helper()
	row := r.toldOf(issue, record.AudienceHolder)
	if took, known := row.Took(record.DesignStepSpec); known {
		r.t.Fatalf("%s: %s's holder took version %d (known %t), want no version: the clear emptied what its holders took",
			when, issue, took, known)
	}
}

// A credit confirmed before a child's re-entry is of the run the re-entry ends. The reviewer's
// turn started on the news of version 5, so its delivery holds that news as its credit, and its
// result has not come when a person approves version 6 and then sets the child back to todo. The
// child's next run starts at once — a member's first phase waits for no approval of its root — and
// takes version 6, the version the record holds approved, as its baseline: its work starts from
// that version. The turn's result then comes: the write that records it folds nothing into the
// next run's row. Folded by issue and step alone, the old credit would have written version 5 over
// the baseline the next run took.
func TestACreditConfirmedBeforeAChildsReentryNeitherCountsNorFoldsAfterIt(t *testing.T) {
	t.Parallel()
	r, reviewer, _, token := generationRig(t)
	r.approve(5)
	r.queueNewsTask(pathChild)
	r.delivered(reviewer)
	r.startTurn(reviewer)
	r.wantTold("after the reviewer's turn confirmed the news of version 5", pathChild, record.AudienceHolder, 5)

	r.approve(6)
	r.reenter(pathChild)
	if issue := readIssue(t, r.pool, pathChild); issue.Phase == phase.Admitted {
		t.Fatalf("%s still stands at admitted after its re-entry, want its first phase started: the case's own premise", pathChild)
	}
	r.wantTold("after the next run's first phase started", pathChild, record.AudienceHolder, 6)

	endTurn(r.ctx, t, reviewer, token)
	if rows := r.toldRows(pathChild); rows != 1 {
		t.Errorf("the told table holds %d rows of %s after the old run's turn ended, want the next run's own row alone", rows, pathChild)
	}
	r.wantTold("after the old run's turn ended", pathChild, record.AudienceHolder, 6)
}

// A prompt sent before a child's re-entry tells the run the re-entry ends, whenever its turn
// starts. The reviewer was sent the news of version 5 and Oh My Pi acknowledged it; its turn has
// not started when a person approves version 6 and sets the child back to todo. The claim is kept,
// so the turn then starts and the machine confirms the task, and the turn's result says it ran.
// Neither write gives the child's next run anything: its first phase, started at the re-entry,
// took version 6 as its baseline.
func TestAPromptSentBeforeAChildsReentryConfirmsNothingForItsNextRun(t *testing.T) {
	t.Parallel()
	r, reviewer, _, token := generationRig(t)
	r.approve(5)
	r.queueNewsTask(pathChild)
	r.delivered(reviewer)
	r.wantTold("after the news of version 5 was sent, before its turn", pathChild, record.AudienceHolder, 4)

	r.approve(6)
	r.reenter(pathChild)
	if issue := readIssue(t, r.pool, pathChild); issue.Phase == phase.Admitted {
		t.Fatalf("%s still stands at admitted after its re-entry, want its first phase started: the case's own premise", pathChild)
	}
	r.startTurn(reviewer)
	r.wantTold("after the turn of a prompt sent before the re-entry started", pathChild, record.AudienceHolder, 6)

	endTurn(r.ctx, t, reviewer, token)
	if rows := r.toldRows(pathChild); rows != 1 {
		t.Errorf("the told table holds %d rows of %s after the old run's turn ended, want the next run's own row alone", rows, pathChild)
	}
	r.wantTold("after the old run's turn ended", pathChild, record.AudienceHolder, 6)
}

// countedCredits is how many credits of the standing deliveries' copies the told read counts
// (design_news_credits over design_news_standing), whatever rows they would reach.
func (r *newsPathRig) countedCredits() int {
	r.t.Helper()
	var counted int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from design_news_standing() standing
		cross join design_news_credits(standing.carried)`).Scan(&counted); err != nil {
		r.t.Fatalf("count the credits the told read counts: %v", err)
	}
	return counted
}

// A root set back to todo starts a new generation of its whole tree: the clear empties what the
// holders of every issue of it took, and raises the tree's run with the root's generation. The
// reviewer of a child is in the turn that confirmed the news of version 5 when a person closes the
// root and sets it back to todo inside the linger, before the suspension the linger queued has
// stopped that turn. The approvals outlive the clear, so the child's next run starts at once, its
// reviewer's step resumed, and takes version 5, the approved version, as its baseline. The child
// keeps its own generation, so its tree's run is what says the old credit is of the run that
// ended: the told read counts none of it while it stands, and the old turn's result folds nothing
// into the next run's row. Counted by the child's own generation alone, the old credit would
// still count.
func TestAMembersCreditCountsNothingOnceItsTreesRootIsSetBackToTodo(t *testing.T) {
	t.Parallel()
	r, reviewer, _, token := generationRig(t)
	r.approve(5)
	r.queueNewsTask(pathChild)
	r.delivered(reviewer)
	r.startTurn(reviewer)
	r.wantTold("after the reviewer's turn confirmed the news of version 5", pathChild, record.AudienceHolder, 5)
	if counted := r.countedCredits(); counted != 1 {
		t.Fatalf("the told read counts %d credits after the reviewer's turn confirmed its news, want its delivery's one: the case's own premise", counted)
	}

	r.statusEvent(pathRoot, record.DoneStatus)
	if root := readIssue(t, r.pool, pathRoot); !root.Lingers() {
		t.Fatalf("%s = %+v after a person closed it, want its tree lingering: the case's own premise", pathRoot, root)
	}
	r.statusEvent(pathRoot, "todo")
	root, child := readIssue(t, r.pool, pathRoot), readIssue(t, r.pool, pathChild)
	if root.Generation != 2 || child.Generation != 1 || child.Tree != pathRoot {
		t.Fatalf("after the root's todo %s is on generation %d and %s on generation %d in the tree of %s, want 2 and 1 in the tree of %s: the case's own premise",
			pathRoot, root.Generation, pathChild, child.Generation, child.Tree, pathRoot)
	}
	if counted := r.countedCredits(); counted != 0 {
		t.Fatalf("the told read counts %d credits after the root's re-admission, want none: the old credit is of the run that ended", counted)
	}
	r.wantTold("after the root's re-admission, the next run's baseline", pathChild, record.AudienceHolder, 5)

	endTurn(r.ctx, t, reviewer, token)
	if rows := r.toldRows(pathChild); rows != 1 {
		t.Errorf("the told table holds %d rows of %s after the old run's turn ended, want the next run's own row alone", rows, pathChild)
	}
	r.wantTold("after the old run's turn ended", pathChild, record.AudienceHolder, 5)
}

// An issue moved into another tree takes that tree's documents, and its next generation. Here a
// delivery of the tree it left still holds, confirmed and its turn's result not come, a copy that
// told the issue's holder version 7 of that tree's spec with no earlier version. The tree that
// takes the issue stands approved at version 4 of a spec of its own. After the adoption the issue's
// holder has taken nothing of it, while that credit stands and after its turn's result: the issue's
// first phase in its new tree takes that tree's baseline, and every version approved after it is
// news to it. Counted by the step and the version numbers alone, the copy would have said the
// holder took version 7 of a document the new tree has approved only to version 4, and the news of
// versions 5, 6 and 7 of it would never be owed.
//
// No flow of this daemon leaves such a copy standing where an adoption can take the issue: the two
// routes take a member that never started a phase, or the tree of a root that never ran (workflow's
// AdoptionRefusal). So the copy is written through the claim store, as a confirmed prompt's is, and
// the adoption is the real one, an architect's release applied through admission. The rule is held
// at the read all the same, since nothing else stands between a copy and the row of an issue
// another tree took.
func TestACreditOfTheTreeAnIssueLeftCountsNothingInTheTreeThatTakesIt(t *testing.T) {
	t.Parallel()
	const closedRoot, member = "LEGION-900", "LEGION-901"
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	// The closed tree: its root finished, on its third generation, with no linger left to run, and
	// a member that never started a phase.
	ended := time.Now().Add(-time.Hour)
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: closedRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Title: closedRoot, Tree: closedRoot, Phase: phase.Done, Generation: 3, LingerUntil: &ended,
		Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "C", HandedOver: true, LastDispatchSeq: 1})
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Title: member, Tree: closedRoot, Parent: record.ParentOf(closedRoot), Phase: phase.Admitted, Generation: 1,
		Status: "todo", DispatchStatus: "todo", Rank: "D", HandedOver: true, LastDispatchSeq: 1})
	st, ok := r.sup.deps.Store.(*store.Store)
	if !ok {
		t.Fatalf("the rig's claim store is %T, want the daemon's", r.sup.deps.Store)
	}
	holder := supervise.Claim{Token: mustClaimToken(t, closedRoot, claim.RoleArchitect), Project: "legion", Tree: closedRoot,
		Issue: closedRoot, Role: claim.RoleArchitect, Generation: 1, State: supervise.StateWorking}
	// The copy as the render wrote it in the tree the issue left: the member on generation 1, its
	// tree's root on generation 3.
	copied := []byte(`{"task":"Read the design.","items":[{"issue":"` + member + `","audience":"holder","step":"spec",` +
		`"artifact":"artifact-900","from":null,"to":7,"generation":1,"tree_generation":3}]}`)
	at := time.Now().UTC()
	confirmed := supervise.Delivery{ID: "outbox:900", Task: "Read the design.\n\nThe approved design changed.", QueuedAt: at,
		News: copied, Carried: copied, ConfirmedAt: at}
	if err := st.PutClaimAndDelivery(r.ctx, holder, confirmed); err != nil {
		t.Fatalf("write the confirmed task of the tree the issue left: %v", err)
	}

	applyFact(t, r.pool, "api", "release-"+member, intake.ChildAdoption{Tree: pathRoot,
		Children: []intake.AdoptedChild{{Issue: member, Parent: pathRoot}}}, r.engine, r.admission)
	if adopted := readIssue(t, r.pool, member); adopted.Tree != pathRoot || adopted.Generation != 2 {
		t.Fatalf("%s = %+v after the release, want generation 2 in the tree of %s: the adoption this case is about never happened", member, adopted, pathRoot)
	}
	r.wantUntold("after the adoption, the credit of the tree the issue left standing", member)

	final := confirmed
	final.Ran = true
	if err := st.PutDelivery(r.ctx, holder.Token, final); err != nil {
		t.Fatalf("record that the old tree's turn ran: %v", err)
	}
	if rows := r.toldRows(member); rows != 0 {
		t.Errorf("the told table holds %d rows of %s after the old tree's turn ended, want none: its credit folds into no row of the tree that took the issue", rows, member)
	}
	r.wantUntold("after the old tree's turn ended", member)
}
