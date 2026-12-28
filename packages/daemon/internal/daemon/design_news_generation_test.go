package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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

func (r *newsPathRig) approve(version int) {
	r.t.Helper()
	r.dispatchEvent(intake.DispatchArtifactVersion, version)
	r.dispatchEvent(intake.DispatchArtifactApproved, version)
	r.run(ofKind(record.OutboxKindRoleMessage))
}

func (r *newsPathRig) statusEvent(key, status string) {
	r.t.Helper()
	issue := readIssue(r.t, r.pool, key)
	kind := "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
	}
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: issue.Repo, Seq: issue.LastDispatchSeq + 1, Type: kind,
		Status: status, Title: issue.Title, Rank: issue.Rank, HandedOver: true, Labels: []string{"legion"},
		PersonActor: "alice", StatusChanged: status != issue.DispatchStatus}
	if issue.Parent != nil {
		fact.Parent = *issue.Parent
	}
	applyFact(r.t, r.pool, "dispatch", fmt.Sprintf("status-%s-%s-%d", key, status, fact.Seq), fact, r.engine, r.admission)
}

func (r *newsPathRig) reenter(key string) {
	r.t.Helper()
	before := readIssue(r.t, r.pool, key)
	r.statusEvent(key, "todo")
	if after := readIssue(r.t, r.pool, key); after.Generation != before.Generation+1 || after.Tree != before.Tree {
		r.t.Fatalf("%s = %+v after its todo, want generation %d in the tree of %s: the re-entry this case is about never happened",
			key, after, before.Generation+1, before.Tree)
	}
}

func (r *newsPathRig) toldRows(issue string) int {
	r.t.Helper()
	var rows int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from design_news_told where issue = $1`, issue).Scan(&rows); err != nil {
		r.t.Fatalf("count the told rows of %s: %v", issue, err)
	}
	return rows
}

func (r *newsPathRig) wantUntold(when, issue string) {
	r.t.Helper()
	row := r.toldOf(issue, record.AudienceHolder)
	if took, known := row.Took(record.DesignStepSpec); known || row.OpeningOwed {
		r.t.Fatalf("%s: %s's holder took version %d (known %t) owing the opening %t, want no version and no opening: the clear emptied what its holders took",
			when, issue, took, known, row.OpeningOwed)
	}
}

func TestACreditConfirmedBeforeAChildsReentryNeitherCountsNorFoldsAfterIt(t *testing.T) {
	t.Parallel()
	r, reviewer, _, token := generationRig(t)
	r.approve(5)
	r.queueNewsTask(pathChild)
	r.delivered(reviewer)
	r.startTurn(reviewer)
	r.wantTold("after the reviewer's turn confirmed the news of version 5", pathChild, record.AudienceHolder, 5, false)

	r.dispatchEvent(intake.DispatchArtifactVersion, 6)
	r.reenter(pathChild)
	r.wantUntold("after the re-entry, the old run's credit standing", pathChild)

	endTurn(r.ctx, t, reviewer, token)
	if rows := r.toldRows(pathChild); rows != 0 {
		t.Errorf("the told table holds %d rows of %s after the old run's turn ended, want none: its credit folds into no row of the next run", rows, pathChild)
	}
	r.wantUntold("after the old run's turn ended", pathChild)

	r.dispatchEvent(intake.DispatchArtifactApproved, 6)
	if issue := readIssue(t, r.pool, pathChild); issue.Phase == phase.Admitted {
		t.Fatalf("%s still stands at admitted after the gate opened, want its first phase started: the case's own premise", pathChild)
	}
	r.wantTold("after the next run's first phase started", pathChild, record.AudienceHolder, 6, false)
}

func TestAPromptSentBeforeAChildsReentryConfirmsNothingForItsNextRun(t *testing.T) {
	t.Parallel()
	r, reviewer, _, token := generationRig(t)
	r.approve(5)
	r.queueNewsTask(pathChild)
	r.delivered(reviewer)
	r.wantTold("after the news of version 5 was sent, before its turn", pathChild, record.AudienceHolder, 4, true)

	r.dispatchEvent(intake.DispatchArtifactVersion, 6)
	r.reenter(pathChild)
	r.startTurn(reviewer)
	r.wantUntold("after the turn of a prompt sent before the re-entry started", pathChild)

	endTurn(r.ctx, t, reviewer, token)
	if rows := r.toldRows(pathChild); rows != 0 {
		t.Errorf("the told table holds %d rows of %s after the old run's turn ended, want none: its credit folds into no row of the next run", rows, pathChild)
	}
	r.wantUntold("after the old run's turn ended", pathChild)

	r.dispatchEvent(intake.DispatchArtifactApproved, 6)
	if issue := readIssue(t, r.pool, pathChild); issue.Phase == phase.Admitted {
		t.Fatalf("%s still stands at admitted after the gate opened, want its first phase started: the case's own premise", pathChild)
	}
	r.wantTold("after the next run's first phase started", pathChild, record.AudienceHolder, 6, false)
}

func (r *newsPathRig) storedOpening(issue string) (bool, int) {
	r.t.Helper()
	var owed bool
	var number int
	if err := r.pool.QueryRow(r.ctx, `select opening_owed, opening_seq from design_news_told where issue = $1 and audience = 'holder'`,
		issue).Scan(&owed, &number); err != nil {
		r.t.Fatalf("read the opening the told table holds of %s's holder: %v", issue, err)
	}
	return owed, number
}

func TestAnOpeningTheLastRunCarriedClearsNoOpeningOfTheNextRunUnderTheSameNumber(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.told(pathChild, record.AudienceHolder, 3)
	reviewer, _, token := r.reviewerBetweenTurns(pathChild)
	r.closeAndReopen()
	r.wantTold("at the reopening", pathChild, record.AudienceHolder, 3, true)
	r.queueNewsTask(pathChild)
	r.delivered(reviewer)
	carried := pendingNewsOf(t, reviewer)
	if len(carried.Openings) != 1 || carried.Openings[0].Closed {
		t.Fatalf("the reviewer's news task carries %+v, want the opening its row owes: the case's own premise", carried)
	}
	number := carried.Openings[0].Seq
	r.startTurn(reviewer)
	r.wantTold("after the reviewer's turn confirmed the task", pathChild, record.AudienceHolder, 4, false)

	r.reenter(pathChild)
	if issue := readIssue(t, r.pool, pathChild); issue.Phase == phase.Admitted {
		t.Fatalf("%s still stands at admitted after its re-entry under an open gate, want its first phase started: the case's own premise", pathChild)
	}
	r.wantTold("after the next run's first phase started", pathChild, record.AudienceHolder, 4, false)
	r.approve(5)
	if owed, held := r.storedOpening(pathChild); !owed || held != number {
		t.Fatalf("the next run's row owes the opening %t under number %d, want it owed under %d, the number the old task carried: the case's own premise",
			owed, held, number)
	}
	r.wantTold("after the gate opened for the next run, the old run's credit standing", pathChild, record.AudienceHolder, 4, true)

	endTurn(r.ctx, t, reviewer, token)
	r.wantTold("after the old run's turn ended", pathChild, record.AudienceHolder, 4, true)
}

func TestAMembersCreditCountsNothingOnceItsTreesRootIsSetBackToTodo(t *testing.T) {
	t.Parallel()
	r, reviewer, conn, token := generationRig(t)
	r.approve(5)
	before := len(conn.Prompts())
	r.queueNewsTask(pathChild)
	sent := r.delivered(reviewer)
	wantNewsPrompt(t, promptsAfter(conn, before), sent, "r2")
	item := wantHolderSpecNews(t, sent, pathChild, 4, 5).Items[0]
	if item.Generation != 1 || item.TreeGeneration != 1 {
		t.Fatalf("the reviewer was sent news of member generation %d and tree generation %d, want generation 1 of each",
			item.Generation, item.TreeGeneration)
	}
	r.wantTold("after the old run's news was sent, before its turn", pathChild, record.AudienceHolder, 4, true)
	r.startTurn(reviewer)
	r.wantTold("after the reviewer's turn confirmed the news of version 5", pathChild, record.AudienceHolder, 5, false)

	r.statusEvent(pathRoot, record.DoneStatus)
	if root := readIssue(t, r.pool, pathRoot); !root.Lingers() {
		t.Fatalf("%s = %+v after a person closed it, want its tree lingering: the case's own premise", pathRoot, root)
	}
	confirmOutboxNeverMerged(t, r.pool, pathRoot)
	r.statusEvent(pathRoot, "todo")
	root, child := readIssue(t, r.pool, pathRoot), readIssue(t, r.pool, pathChild)
	if root.Generation != 2 || root.TreeGeneration != 2 || child.Generation != 1 || child.Tree != pathRoot {
		t.Fatalf("after the root's todo %s is on generation %d (tree generation %d) and %s on generation %d in the tree of %s, want 2 (tree 2) and 1 in the tree of %s: the case's own premise",
			pathRoot, root.Generation, root.TreeGeneration, pathChild, child.Generation, child.Tree, pathRoot)
	}
	r.wantUntold("after the root's re-admission, the old run's credit standing", pathChild)

	r.inTx(func(tx pgx.Tx) error {
		return r.records.FillTold(r.ctx, tx, pathChild, record.AudienceHolder, r.holderAgent(pathChild), map[record.DesignStep]int{record.DesignStepSpec: 4}, time.Now())
	})
	r.wantTold("after the next run read the version its holder stood on, the old run's credit standing", pathChild, record.AudienceHolder, 4, false)

	endTurn(r.ctx, t, reviewer, token)
	r.wantTold("after the old run's turn ended", pathChild, record.AudienceHolder, 4, false)
}

func TestACreditOfTheTreeAnIssueLeftCountsNothingInTheTreeThatTakesIt(t *testing.T) {
	t.Parallel()
	const closedRoot, member = "LEGION-900", "LEGION-901"
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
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
	copied := []byte(`{"task":"Read the design.","items":[{"issue":"` + member + `","audience":"holder","step":"spec",` +
		`"artifact":"artifact-900","from":null,"to":7,"generation":1,"tree_generation":3}]}`)
	at := time.Now().UTC()
	confirmed := supervise.Delivery{ID: "outbox:900", Task: "Read the design.\n\nThe approved design changed.", QueuedAt: at,
		News: copied, Carried: copied, ConfirmedAt: at}
	if _, err := st.PutClaimAndDelivery(r.ctx, holder, confirmed); err != nil {
		t.Fatalf("write the confirmed task of the tree the issue left: %v", err)
	}

	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update issues set tree = $1, parent = $1, generation = 2 where key = $2`, pathRoot, member)
		return err
	}); err != nil {
		t.Fatalf("record the new tree and generation of %s: %v", member, err)
	}
	if adopted := readIssue(t, r.pool, member); adopted.Tree != pathRoot || adopted.Generation != 2 {
		t.Fatalf("%s = %+v, want generation 2 in the tree of %s", member, adopted, pathRoot)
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
