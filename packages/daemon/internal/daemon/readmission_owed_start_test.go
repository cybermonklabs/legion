package daemon

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// Once the root was closed and re-admitted, the reviewer's undelivered start is gone, so no older start
// starts the work again. The re-admission asks for one new read of the child's tasks, from which the
// reviewer starts: it queues no start by the child's phase, and so records nothing that the reviewer took.
func TestAReadmissionWhileTheReviewersOwedStartIsUndeliveredReadsTheChildsTasksAndQueuesNoStart(t *testing.T) {
	t.Parallel()
	r := newNewsPathRigOn(t, newsModelStepsBefore, 4, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: phase.Testing})
	r.complete(pathChild)
	if child := readIssue(t, r.pool, pathChild); child.Phase != phase.Reviewing {
		t.Fatalf("%s stands in %s after its tester's pass, want reviewing", pathChild, child.Phase)
	}
	if owed := reviewerStartRows(t, r); len(owed) == 0 {
		t.Fatalf("the tester's pass queued no start of %s's reviewer", pathChild)
	}
	before := readIssue(t, r.pool, pathRoot)
	r.statusEvent(pathRoot, record.DoneStatus)
	confirmOutboxNeverMerged(t, r.pool, pathRoot)
	closed := readIssue(t, r.pool, pathRoot)
	var mu sync.Mutex
	reads := map[string]int{}
	r.admission.UseTaskReader(func(key string) {
		mu.Lock()
		defer mu.Unlock()
		reads[key]++
	})
	applyFact(t, r.pool, "dispatch", "root-back-to-todo", asTheIssueWorkerReads(t, r.pool, intake.DispatchIssue{Key: pathRoot, ResolvedRepo: closed.Repo,
		Seq: closed.LastDispatchSeq + 1, Type: "issue.updated", Status: "todo", Title: closed.Title, Rank: closed.Rank, HandedOver: true}), r.engine, r.admission)
	if root := readIssue(t, r.pool, pathRoot); root.Generation != before.Generation+1 || root.Lingers() {
		t.Fatalf("%s = %+v after it was closed and set back to todo, want generation %d and no linger", pathRoot, root, before.Generation+1)
	}
	if child := readIssue(t, r.pool, pathChild); child.Phase != phase.Reviewing {
		t.Fatalf("%s stands in %s after the re-admission of %s, want it still reviewing", pathChild, child.Phase, pathRoot)
	}
	mu.Lock()
	asked := reads[pathChild]
	mu.Unlock()
	starts := reviewerStartRows(t, r)
	var records int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from design_news_told where issue = $1 and audience = 'holder' and agent = 'reviewer'`,
		pathChild).Scan(&records); err != nil {
		t.Fatalf("read the record of %s's reviewer: %v", pathChild, err)
	}
	if asked != 1 || len(starts) != 0 || records != 0 {
		t.Fatalf("the re-admission of %s asked for %d reads of %s's tasks (want 1) and left its reviewer %d starts (want 0) and %d records of what it took (want 0); its starts: %+v",
			pathRoot, asked, pathChild, len(starts), records, starts)
	}
}

func TestAReviewerRunningThroughItsTreesReadmissionIsToldTheVersionApprovedAfterIt(t *testing.T) {
	t.Parallel()
	r := newNewsPathRigOn(t, newsModelStepsBefore, 4, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: phase.Testing})
	r.client.before = func(_ string, version int) (int, error) { return version - 1, nil }
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.told(pathChild, record.AudienceHolder, 4)
	reviewer, conn, token := r.reviewerBetweenTurns(pathChild)

	before := readIssue(t, r.pool, pathRoot)
	r.statusEvent(pathRoot, record.DoneStatus)
	confirmOutboxNeverMerged(t, r.pool, pathRoot)
	r.statusEvent(pathRoot, "todo")
	if root := readIssue(t, r.pool, pathRoot); root.Generation != before.Generation+1 || root.Lingers() {
		t.Fatalf("%s = %+v after it was closed and set back to todo, want generation %d and no linger", pathRoot, root, before.Generation+1)
	}
	if child := readIssue(t, r.pool, pathChild); child.Phase != phase.Reviewing || len(child.Running) == 0 {
		t.Fatalf("%s = %+v after the re-admission of %s, want it still reviewing with its step running", pathChild, child, pathRoot)
	}
	var open int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from step_starts where issue = $1 and claim = $2 and run = 'open'`,
		pathChild, string(token)).Scan(&open); err != nil {
		t.Fatalf("read the open runs of %s's reviewer: %v", pathChild, err)
	}
	if open != 0 {
		t.Fatalf("%s's reviewer has %d open runs after the re-admission of %s, want none: the close ended its run, and nothing opens it again", pathChild, open, pathRoot)
	}
	r.marks++
	applyFact(t, r.pool, "api", fmt.Sprintf("register-%s-%d", pathDoc, r.marks), intake.GateRegistered{Issue: pathRoot,
		ArtifactID: pathDoc, Version: 4, ApprovedVersion: 4, ApprovedMark: record.EventMark{Seq: r.marks},
		ReviewedBy: dispatch.Actor{Kind: "user", ID: "alice"}}, r.engine, r.admission)
	r.run(ofKind(record.OutboxKindRoleMessage))

	r.approve(5)
	r.later(time.Hour)
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) == 0 {
		t.Fatal("no design_changes row ran after version 5 was approved, want the one that settles the tree's news")
	}
	prompts := len(conn.Prompts())
	if got := r.run(startOf(pathChild, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts after version 5 was approved = %d, want 1", len(got))
	}
	testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewer.Wait)
	if held := reviewer.Claim().Pending; held == nil {
		t.Fatalf("the reviewer of %s holds no task after its news-only start ran, want a task telling version 5", pathChild)
	}
	if news := pendingNewsOf(t, reviewer); len(news.Items) != 1 || news.Items[0].To != 5 {
		t.Fatalf("the reviewer's task carries %+v, want spec 5", news)
	}
	sent := r.delivered(reviewer)
	if prompted := promptsAfter(conn, prompts); len(prompted) != 1 || prompted[0].DeliveryID != sent.ID {
		t.Fatalf("the reviewer's prompts after its news-only start = %+v, want one under %s", prompted, sent.ID)
	}
	r.startTurn(reviewer)
	endTurn(r.ctx, t, reviewer, token)
	if took, _ := r.toldOf(pathChild, record.AudienceHolder).Took(record.DesignStepSpec); took != 5 {
		t.Fatalf("the reviewer of %s took spec %d after its news task's confirmation, want 5", pathChild, took)
	}
}

type reviewerStartRow struct {
	id           int64
	readmittedBy string
}

func reviewerStartRows(t *testing.T, r *newsPathRig) []reviewerStartRow {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'reviewer' order by id`, pathChild)
	if err != nil {
		t.Fatalf("read the reviewer starts of %s: %v", pathChild, err)
	}
	defer rows.Close()
	var starts []reviewerStartRow
	for rows.Next() {
		var id int64
		var payload []byte
		if err := rows.Scan(&id, &payload); err != nil {
			t.Fatalf("read a reviewer start of %s: %v", pathChild, err)
		}
		var start struct {
			Readmission *struct {
				Issue string `json:"issue"`
			} `json:"readmission"`
		}
		if err := json.Unmarshal(payload, &start); err != nil {
			t.Fatalf("decode reviewer start row %d of %s: %v", id, pathChild, err)
		}
		row := reviewerStartRow{id: id}
		if start.Readmission != nil {
			row.readmittedBy = start.Readmission.Issue
		}
		starts = append(starts, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the reviewer starts of %s: %v", pathChild, err)
	}
	return starts
}
