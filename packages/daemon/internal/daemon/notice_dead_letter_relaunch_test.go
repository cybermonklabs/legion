package daemon

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The newer launch's ready leaves the ask to the queued row. A dead letter only ends the
// earlier launch's copy. The newer launch must still be asked, without a second issue post.
func TestDeepProbeALaunchReadyBeforeADeadLetterStillGetsTheAsk(t *testing.T) {
	t.Parallel()
	runner, pool, publisher, machine := failedWithTheAsk(t, phase.Testing, implementersAsk(), owedAsk)
	outputs := captureNoticeOutputs(t, runner)
	if err := relaunched(t, machine); err != nil {
		t.Fatal(err)
	}
	first := machine.Claim()
	firstID := mergeForwardRowID(t, pool)
	var ended error
	runner.notices = &afterKeptStore{holderPublisher: publisher, then: func() {
		if ended = endedAndRetried(t, machine, true); ended == nil && mergeForwardRowID(t, pool) != firstID {
			ended = fmt.Errorf("ready replaced merge-forward row %d before its end", firstID)
		}
	}}
	drainAt(t, runner, 0, "store the ask before the ready of its successor")
	if ended != nil {
		t.Fatal(ended)
	}
	second := machine.Claim()
	attempts, sent := publisher.snapshot()
	if attempts != 1 || len(sent) != 1 || second.Generation != first.Generation+1 {
		t.Fatalf("stored %+v after %d attempts, launch %d then %d; want one ask stored for the first launch and a newer launch ready", sent, attempts, first.Generation, second.Generation)
	}
	deadLetterStoredNotice(t, runner, sent[0])
	drainAt(t, runner, time.Minute, "carry the dead letter's issue fallback")
	drainAt(t, runner, 2*time.Minute, "deliver anything still owed to the newer launch")
	posts := outputs.requireCount(t, "LEGION-208", 1)
	if !strings.HasSuffix(posts[0], record.MessageMarker(firstID)) || !strings.Contains(posts[0], sent[0].message) {
		t.Fatalf("the issue did not keep the original ask %d: %q", firstID, posts[0])
	}
	_, sent = publisher.snapshot()
	rows := outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward)
	t.Logf("stored_launch=%d ready_launch=%d issue_posts=%d stored_publishes=%d merge_forward_rows=%d record_sent_launch=%d",
		first.Generation, second.Generation, len(posts), len(sent), rows, recordedSentLaunch(t, pool))
	if len(sent) != 2 || sent[1].holder != second.Session || sent[1].key == sent[0].key || rows != 1 {
		t.Fatalf("after the dead letter, want one new ask for ready launch %d/%s and one waiting row, got %d publishes and %d rows", second.Generation, second.Session, len(sent), rows)
	}
}

func TestAConflictSuccessorReadyBeforeADeadLetterGetsTheNotice(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, nil)
	outputs := captureNoticeOutputs(t, runner)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: runner.records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	conflict := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		Rules: &record.BaseRules{Required: []string{"ci"}}, ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-before-dead-letter-first-read", conflict, engine)
	conflict.ReadAt = conflict.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-before-dead-letter-second-read", conflict, engine)
	rows := roleMessageRows(t, pool, issue)
	if len(rows) != 1 {
		t.Fatalf("the first conflict queued %+v, want one notice", rows)
	}
	original := rows[0].ID
	token := launchedClaim(t, sup, issue, issue, claim.RoleTester)
	machine, found := sup.Machine(token)
	if !found {
		t.Fatal("the tester has no claim machine")
	}
	first := machine.Claim()
	publisher.holdBy(func() string { return machine.Claim().Session })
	var ended error
	runner.notices = &afterKeptStore{holderPublisher: publisher, then: func() {
		if ended = endedAndRetried(t, machine, true); ended != nil {
			return
		}
		if queued := roleMessageRows(t, pool, issue); len(queued) != 1 || queued[0].ID != original {
			ended = fmt.Errorf("the newer ready replaced the pending conflict row %d: %+v", original, queued)
		}
	}}
	drainAt(t, runner, time.Minute, "store a conflict notice before the next launch comes ready")
	if ended != nil {
		t.Fatal(ended)
	}
	second := machine.Claim()
	attempts, sent := publisher.snapshot()
	if attempts != 1 || len(sent) != 1 || sent[0].holder != first.Session || second.Generation != first.Generation+1 {
		t.Fatalf("fixture stored %+v in %d attempts at launch %d then %d; want one copy for the first launch and a newer launch", sent, attempts, first.Generation, second.Generation)
	}
	deadLetterStoredNotice(t, runner, sent[0])
	drainAt(t, runner, 2*time.Minute, "keep the dead-lettered conflict on the issue")
	drainAt(t, runner, 3*time.Minute, "tell the newer tester who came ready before the original row ended")
	posts := outputs.requireCount(t, issue, 1)
	if !strings.HasSuffix(posts[0], record.MessageMarker(original)) || !strings.Contains(posts[0], sent[0].message) {
		t.Fatalf("the issue did not keep the original conflict %d: %q", original, posts[0])
	}
	attempts, sent = publisher.snapshot()
	rows = roleMessageRows(t, pool, issue)
	if attempts != 2 || len(sent) != 2 || sent[1].holder != second.Session || sent[1].key == sent[0].key || len(rows) != 1 || rows[0].ID == original {
		t.Fatalf("after the dead letter, want one new conflict notice for ready launch %d/%s and one waiting row, got %d attempts, %d publishes, %d rows", second.Generation, second.Session, attempts, len(sent), len(rows))
	}
}

func deadLetterStoredNotice(t *testing.T, runner *outbox, stored outboxPublish) {
	t.Helper()
	role, ok := strings.CutPrefix(stored.topic, notify.RoleTopicPrefix)
	if !ok {
		t.Fatalf("cannot dead-letter a publish to %s as a role notice", stored.topic)
	}
	fact := intake.NoticeReport{Kind: intake.NoticeReportExpired, Role: role, Key: stored.key, At: runner.now()}
	if _, err := intake.ApplyFact(t.Context(), runner.pool, "envoy", "expired/"+stored.key, fact, noticeReports{r: runner}); err != nil {
		t.Fatalf("apply Envoy's dead letter of %s: %v", stored.key, err)
	}
}
