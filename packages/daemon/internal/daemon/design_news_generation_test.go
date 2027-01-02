package daemon

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func generationRig(t *testing.T) (*newsPathRig, *supervise.Machine, claim.Token) {
	t.Helper()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.told(pathChild, record.AudienceHolder, 4)
	reviewer, token := r.reviewerBetweenTurns(pathChild)
	return r, reviewer, token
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
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: issue.Repo, Seq: issue.LastDispatchSeq + 1, Type: "issue.updated",
		Status: status, Title: issue.Title, Rank: issue.Rank, HandedOver: true}
	if issue.Parent != nil {
		fact.Parent = *issue.Parent
	}
	applyFact(r.t, r.pool, "dispatch", fmt.Sprintf("status-%s-%s-%d", key, status, fact.Seq), asTheIssueWorkerReads(r.t, r.pool, fact), r.engine, r.admission)
}

func (r *newsPathRig) reenter(key string) {
	r.t.Helper()
	before := readIssue(r.t, r.pool, key)
	r.statusEvent(key, "todo")
	if after := readIssue(r.t, r.pool, key); after.Generation != before.Generation+1 || after.Tree != before.Tree {
		r.t.Fatalf("%s = %+v after its todo, want generation %d in the tree of %s: the re-entry this case is about never happened",
			key, after, before.Generation+1, before.Tree)
	}
	r.readTasks(key)
}

func (r *newsPathRig) readTasks(key string) {
	r.t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	r.inTx(func(tx pgx.Tx) error {
		var err error
		gates, err = r.records.GatesOf(r.ctx, tx, r.root)
		return err
	})
	if issue := readIssue(r.t, r.pool, key); issue.Phase == phase.Admitted && record.GateOpen(gates[record.DesignStepSpec]) {
		startFirstPhaseOf(r.t, r.pool, r.engine, key)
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

func TestAChildsReentryForgetsWhatItsLastRunWasTold(t *testing.T) {
	t.Parallel()
	r, reviewer, token := generationRig(t)
	r.approve(5)
	r.queueNews(pathChild)
	r.hearsOnce(pathChild, claim.RoleReviewer)
	r.startTurn(reviewer)
	r.wantTold("once the reviewer was told of version 5", pathChild, record.AudienceHolder, 5, false)

	r.dispatchEvent(intake.DispatchArtifactVersion, 6)
	r.reenter(pathChild)
	r.wantUntold("after the re-entry, in the turn of the old run", pathChild)

	endTurn(r.ctx, t, reviewer, token)
	if rows := r.toldRows(pathChild); rows != 0 {
		t.Errorf("the told table holds %d rows of %s after the old run's turn ended, want none: what it was told is in no row of the next run", rows, pathChild)
	}
	r.wantUntold("after the old run's turn ended", pathChild)

	r.dispatchEvent(intake.DispatchArtifactApproved, 6)
	r.readTasks(pathChild)
	if issue := readIssue(t, r.pool, pathChild); issue.Phase == phase.Admitted {
		t.Fatalf("%s still stands at admitted after the gate opened, want its first phase started: the case's own premise", pathChild)
	}
	r.wantTold("after the next run's first phase started", pathChild, record.AudienceHolder, 6, false)
}

func TestNewsThatWaitsAtAChildsReentryTellsNothingForItsNextRun(t *testing.T) {
	t.Parallel()
	r, _, _ := generationRig(t)
	r.approve(5)
	r.queueNews(pathChild)
	r.wantTold("while the news of version 5 waits", pathChild, record.AudienceHolder, 4, true)

	r.dispatchEvent(intake.DispatchArtifactVersion, 6)
	r.reenter(pathChild)
	if heard := r.hears(pathChild, claim.RoleReviewer); len(heard) != 0 {
		t.Fatalf("the reviewer of the old run hears %+v after the re-entry, want nothing", heard)
	}
	if rows := r.toldRows(pathChild); rows != 0 {
		t.Errorf("the told table holds %d rows of %s after the news of the old run ended, want none for the next run", rows, pathChild)
	}
	r.wantUntold("after the news of the old run ended", pathChild)

	r.dispatchEvent(intake.DispatchArtifactApproved, 6)
	r.readTasks(pathChild)
	if issue := readIssue(t, r.pool, pathChild); issue.Phase == phase.Admitted {
		t.Fatalf("%s still stands at admitted after the gate opened, want its first phase started: the case's own premise", pathChild)
	}
	r.wantTold("after the next run's first phase started", pathChild, record.AudienceHolder, 6, false)
}

func TestWhatAMemberWasToldIsForgottenOnceItsTreesRootIsSetBackToTodo(t *testing.T) {
	t.Parallel()
	r, _, _ := generationRig(t)
	r.approve(5)
	r.queueNews(pathChild)
	r.hearsOnce(pathChild, claim.RoleReviewer)
	r.wantTold("once the reviewer was told of version 5", pathChild, record.AudienceHolder, 5, false)

	r.statusEvent(pathRoot, record.DoneStatus)
	if root := readIssue(t, r.pool, pathRoot); !root.Lingers() {
		t.Fatalf("%s = %+v after a person closed it, want its tree lingering: the case's own premise", pathRoot, root)
	}
	confirmOutboxNeverMerged(t, r.pool, pathRoot)
	r.statusEvent(pathRoot, "todo")
	root, child := readIssue(t, r.pool, pathRoot), readIssue(t, r.pool, pathChild)
	if root.Generation != 2 || child.Generation != 1 || child.Tree != pathRoot {
		t.Fatalf("after the root's todo %s is on generation %d and %s on generation %d in the tree of %s, want 2 and 1 in the tree of %s: the case's own premise",
			pathRoot, root.Generation, pathChild, child.Generation, child.Tree, pathRoot)
	}
	r.wantUntold("after the root's re-admission", pathChild)
}
