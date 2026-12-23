package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The tester reports at headReadTested while the record holds the pull request at code, and k3, a
// CI check, has not ended at headReadTested. A per-issue read of the pull request was sent before
// the report, and GitHub answers it code only after the report: an answer to a request sent before
// the report can show the head before the tester's cleanup push, so it proves nothing of where the
// pull request stood after the report. The issue stays in testing and no implementer starts. The
// testing head read the report queued then reads GitHub with a request sent after the report, and
// its answer, code, sends the task back naming k3, headReadTested and code.
func TestAReadSentBeforeTheTestersCompletionProvesNoDeparture(t *testing.T) {
	t.Parallel()
	sent, release := make(chan struct{}), make(chan struct{})
	rig := newReadRig(t, seedTestingCapture("code"), func(read int32) pullAnswer {
		if read == 1 {
			close(sent)
			<-release
		}
		return cleanPull
	})
	var released sync.Once
	answer := func() { released.Do(func() { close(release) }) }
	t.Cleanup(answer)

	_, recorded := capturePhase(t, rig.pool)
	inFlight := make(chan error, 1)
	go func() {
		_, err := rig.w.readRecordedPullRequest(context.Background(), *recorded)
		inFlight <- err
	}()
	testwait.Receive(t, "GitHub to receive the read sent before the tester's report", sent)
	tester := testerCompletesAtTested(t, rig.w)
	if at, _ := capturePhase(t, rig.pool); at != phase.Testing {
		t.Fatalf("CAPTURE-1 stands in %s after the tester's report, want testing: the case's own premise", at)
	}
	answer()
	if err := testwait.Receive(t, "the read sent before the report to apply GitHub's answer", inFlight); err != nil {
		t.Fatalf("the read sent before the report: %v", err)
	}
	at, pr := capturePhase(t, rig.pool)
	if pr.HeadSHA != "code" || !pr.StateReadAt.After(tester.CompletedAt) {
		t.Fatalf("the record holds the pull request at %s answered at %s, want code answered after the report at %s: the case's own premise",
			pr.HeadSHA, pr.StateReadAt, tester.CompletedAt)
	}
	if at != phase.Testing {
		t.Fatalf("CAPTURE-1 stands in %s after a read sent before the tester's report answered code after it, want testing: "+
			"only a read sent after the report shows that the pull request left the tested head", at)
	}
	if task := captureImplementerStartTask(t, rig.pool); task != "" {
		t.Fatalf("the read sent before the report queued the implementer's start %q, want none", task)
	}

	if ran := runTestingHeadReads(t, rig.runner, tester.CompletedAt.Add(time.Minute)); ran != 1 {
		t.Fatalf("%d testing head reads ran, want the one the report queued", ran)
	}
	if got := rig.reads.Load(); got != 2 {
		t.Fatalf("GitHub was read %d times, want twice: the testing head read must read again, since the read before it was sent before the report", got)
	}
	movedBackNaming(t, rig.pool, "code")
}

// The workflow core times the tester's report and each read of the pull request to the millisecond
// (workflowcore.TimeOf), and the testing head read's row judges a recorded read by the same times:
// a read of the pull request sent and answered in the millisecond of the report, later than the
// report within it, is no read after the report for either. The core keeps the task in testing,
// and the row the report queued does not finish on that read: it reads GitHub itself, and its
// answer, sent a minute after the report, sends the task back.
func TestAReadInTheReportsMillisecondIsJudgedAlikeByTheCoreAndTheTestingHeadRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newReadRig(t, seedTestingCapture("code"), func(int32) pullAnswer { return cleanPull })
	tester := testerCompletesAtTested(t, rig.w)
	later := tester.CompletedAt.Add(time.Minute)
	queued, err := rig.runner.listDue(ctx, "CAPTURE-1", []record.OutboxKind{record.OutboxKindTestingHeadRead}, later)
	if err != nil || len(queued) != 1 {
		t.Fatalf("the report queued testing head reads %v (%v), want one: the case's own premise", queued, err)
	}
	decoded, err := record.DecodeOutboxPayload(queued[0])
	if err != nil {
		t.Fatalf("decode the report's testing head read: %v", err)
	}
	payload := decoded.(record.TestingHeadRead)
	reported := payload.CompletedAt
	inReportsMillisecond := reported.Add(time.Millisecond - time.Microsecond)
	if !reported.Equal(reported.Truncate(time.Millisecond)) || inReportsMillisecond.Before(tester.CompletedAt) {
		t.Fatalf("the core's time of the report is %s and the record's %s, want the record's within the millisecond the core names, before %s: the case's own premise",
			reported.Format(time.RFC3339Nano), tester.CompletedAt.Format(time.RFC3339Nano), inReportsMillisecond.Format(time.RFC3339Nano))
	}

	// A read of the pull request in the report's millisecond: the row's own read run at that
	// moment under another row's id, so the row the report queued stays queued for its own turn.
	rig.runner.now = func() time.Time { return inReportsMillisecond }
	early := queued[0]
	early.ID = 0
	if err := rig.runner.testingHeadRead(ctx, early, payload); err != nil {
		t.Fatalf("the read in the report's millisecond: %v", err)
	}
	at, pr := capturePhase(t, rig.pool)
	if rig.reads.Load() != 1 || pr.HeadSHA != "code" || !pr.StateReadAt.Equal(inReportsMillisecond) {
		t.Fatalf("after %d reads the record holds the pull request at %s answered at %s, want one read of code answered at %s: the case's own premise",
			rig.reads.Load(), pr.HeadSHA, pr.StateReadAt.Format(time.RFC3339Nano), inReportsMillisecond.Format(time.RFC3339Nano))
	}
	if at != phase.Testing {
		t.Fatalf("CAPTURE-1 stands in %s after a read in the report's millisecond, want testing: the core times both to the millisecond", at)
	}

	if ran := runTestingHeadReads(t, rig.runner, later); ran != 1 {
		t.Fatalf("%d testing head reads ran, want the one the report queued", ran)
	}
	if got := rig.reads.Load(); got != 2 {
		t.Fatalf("GitHub was read %d times, want twice: the row finished on the read in the report's millisecond, which the core does not take as a read after the report", got)
	}
	movedBackNaming(t, rig.pool, "code")
}
