package daemon

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func countingPullStandIn(t *testing.T, state string, reads *atomic.Int32) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/pulls/86" {
			http.NotFound(w, r)
			return
		}
		reads.Add(1)
		w.Write([]byte(`{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":true,"mergeable_state":"` + state + `"}`))
	}))
	t.Cleanup(server.Close)
	return server
}

func clearCaptureMergeState(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "update pull_requests set merge_state = '' where issue = 'CAPTURE-1'"); err != nil {
		t.Fatalf("clear the recorded merge state: %v", err)
	}
}

func approvedCapture(t *testing.T, pool *store.Pool) {
	t.Helper()
	seedCapture(t, pool, phase.Reviewing, "needs_review",
		record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: "review-claim",
			Decision: &record.ReviewDecision{State: "approved", Head: "code"}})
	clearCaptureMergeState(t, pool)
}

func settledChecksOnCode() intake.PullRequestChecks {
	return intake.PullRequestChecks{Repo: "acme/widgets", Number: 86, HeadSHA: "code", Generation: 1, Snapshot: "settled-again",
		CheckRuns: []record.AttemptRun{{Name: "pr-checks-result", ID: 3}}, Failing: []string{}, Cancelled: []string{}}
}

func (rig *readRig) start(t *testing.T) {
	t.Helper()
	rig.reading(t)
	applyFact(t, rig.pool, "github", "checks-on-code", settledChecksOnCode(), rig.w.handlers...)
}

func (rig *readRig) runSecondReadOut(t *testing.T) time.Time {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go rig.w.readMergeStates(ctx)
	first := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	rig.firstRead(t, first)
	var last time.Time
	for attempt := 1; attempt <= mergeStateLadderReads; attempt++ {
		last = time.Now()
		if ran := runSecondReads(t, rig.runner, first.Add(time.Duration(attempt)*time.Minute)); ran != 1 {
			t.Fatalf("attempt %d ran %d second reads, want one", attempt, ran)
		}
	}
	return last
}

func (rig *readRig) follows(t *testing.T) []map[string]any {
	t.Helper()
	return loggedLines(t, rig.logs.String(), followReadLine)
}

func ladders(w *workflowRuntime) (running, waiting int) {
	w.mergeStateMu.Lock()
	defer w.mergeStateMu.Unlock()
	w.mergeStates.mu.Lock()
	queued := len(w.mergeStates.keys)
	for read := range w.mergeStateQueued {
		if !w.mergeStates.keys[read] {
			queued++
		}
	}
	w.mergeStates.mu.Unlock()
	return len(w.mergeStateRunning) + len(w.baseReads), queued + w.baseWake.waiting()
}

func ownLadders() []string {
	dump := make([]byte, 1<<20)
	n := runtime.Stack(dump, true)
	for n == len(dump) {
		dump = make([]byte, 2*len(dump))
		n = runtime.Stack(dump, true)
	}
	traces := strings.Split(string(dump[:n]), "\n\n")
	creators := make(map[string]string, len(traces))
	for _, trace := range traces {
		if id, creator := goroutineOf(trace); creator != "" {
			creators[id] = creator
		}
	}
	self, _ := goroutineOf(traces[0])
	var own []string
	for _, trace := range traces {
		if !slices.ContainsFunc(ladderFrames, func(frame string) bool { return strings.Contains(trace, frame) }) {
			continue
		}
		id, _ := goroutineOf(trace)
		for range traces {
			creator, created := creators[id]
			if !created {
				break
			}
			if creator == self {
				own = append(own, trace)
				break
			}
			id = creator
		}
	}
	return own
}

var ladderFrames = []string{frameOf((*workflowRuntime).mergeStateLadder), frameOf((*workflowRuntime).baseLadder)}

var (
	traceGoroutine = regexp.MustCompile(`^goroutine (\d+) `)
	traceCreator   = regexp.MustCompile(`(?m)^created by .* in goroutine (\d+)$`)
)

func goroutineOf(trace string) (id, creator string) {
	if header := traceGoroutine.FindStringSubmatch(trace); header != nil {
		id = header[1]
	}
	if created := traceCreator.FindStringSubmatch(trace); created != nil {
		creator = created[1]
	}
	return id, creator
}

func laddersReturned(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		running := len(ownLadders())
		return running, running == 0
	})
}

var waitsInGate = regexp.MustCompile(`^goroutine \d+ \[select[,\]].*\n(?:runtime\..*\n\t.*\n)*` + regexp.QuoteMeta(frameOf((*queryGate).run)))

func moveLadderTo(t *testing.T, ladder *clocktest.Fake, what string, at time.Time) {
	t.Helper()
	waitForLadderTimer(t, ladder, what+", the one wait armed on the ladders' clock", at)
	ladder.Set(at)
}

func waitForLadderTimer(t *testing.T, ladder *clocktest.Fake, what string, at time.Time) {
	t.Helper()
	testwait.Until(t, what, func() ([]time.Time, bool) {
		armed := ladder.Armed()
		return armed, len(armed) == 1 && armed[0].Equal(at)
	})
}

func (rig *readRig) endedWithNoRead(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the reads after the ladder to end", func() bool {
		running, _ := ladders(rig.w)
		return running == 0 && len(loggedLines(t, rig.logs.String(), followEndLine)) == 1
	})
	mark := rig.reads.Load()
	laddersReturned(t, "the ladder of main's batch that followed the head to return")
	if got := rig.reads.Load(); got > mark {
		t.Fatalf("GitHub was read %d times, want no read after the %d before the reads after the ladder ended", got, mark)
	}
	if running, waiting := ladders(rig.w); running != 0 || waiting != 0 {
		t.Fatalf("%d issues are queued for a read and %d ladders are running, want none standing behind the end", waiting, running)
	}
	rig.w.mergeStateMu.Lock()
	queued := len(rig.w.mergeStateQueued)
	rig.w.mergeStateMu.Unlock()
	if queued != 0 {
		t.Fatalf("%d issues hold a request for a read, want none standing behind the end", queued)
	}
}

func TestTheMergeStateFollowsGitHubAfterTheLadderEndsOnUnknown(t *testing.T) {
	t.Parallel()
	const retry = readRigWait

	t.Run("unknown five times and then CONFLICTING is recorded and reaches R0's decision", func(t *testing.T) {
		wholeAnswer := int32(mergeStateLadderReads + 3)
		rig := newReadRig(t, captureInImplementing, func(read int32) pullAnswer {
			switch {
			case read <= mergeStateLadderReads:
				return unknownPull
			case read == wholeAnswer:
				return unavailablePull
			}
			return conflictingPull
		})
		rig.start(t)
		rig.w.queueMergeState(ownWork("CAPTURE-1"))
		testwait.Eventually(t, "the read after the ladder to record GitHub's CONFLICTING and log itself", func() bool {
			_, pr := capturePhase(t, rig.pool)
			return pr.ConflictRead != nil && len(rig.follows(t)) >= 1
		})
		follows := rig.follows(t)
		if len(follows) != 1 || follows[0]["attempt"] != float64(1) || follows[0]["wait"] != float64(2*retry) ||
			follows[0]["answered"] != string(record.MergeStateDirty) || follows[0]["head"] != "code" {
			t.Fatalf("the reads after the ladder logged %v, want one, after twice the ladder's wait, answering dirty", follows)
		}
		if got := rig.reads.Load(); got != mergeStateLadderReads+1 {
			t.Fatalf("GitHub was read %d times, want the ladder's %d and one after it", got, mergeStateLadderReads)
		}
		_, pr := capturePhase(t, rig.pool)
		if pr.Mergeability != record.MergeabilityConflicting || pr.MergeState != record.MergeStateDirty ||
			pr.ConflictRead.Head != "code" || pr.ConflictRead.Base != "main" || pr.ConflictingHead != "" {
			t.Fatalf("the record holds %s/%s, first read %+v and %q conflicting; want GitHub's CONFLICTING recorded as the first read of code",
				pr.Mergeability, pr.MergeState, pr.ConflictRead, pr.ConflictingHead)
		}

		if ran := runSecondReads(t, rig.runner, pr.ConflictRead.At.Add(time.Minute)); ran != 1 {
			t.Fatalf("%d second reads ran a minute after the first read, want one", ran)
		}
		_, pr = capturePhase(t, rig.pool)
		if pr.ConflictingHead != "code" || pr.ConflictRead != nil {
			t.Fatalf("the record holds %q conflicting with first read %+v, want the conflict of code confirmed", pr.ConflictingHead, pr.ConflictRead)
		}
		if asked := pr.MergeForward; asked == nil || asked.Head != "code" || asked.Why != record.ConflictCheckNotGreen {
			t.Fatalf("the record holds merge forward %+v, want one asked of code for %s: lint is required and green nowhere", asked, record.ConflictCheckNotGreen)
		}
		if asked := loggedLines(t, rig.logs.String(), "workflow: merge forward asked"); len(asked) != 1 {
			t.Fatalf("the workflow logged %v, want one merge forward asked", asked)
		}
		if got := rig.reads.Load(); got != wholeAnswer {
			t.Fatalf("GitHub was read %d times, want the ladder's, the one after it, and the second read with the whole answer it asked for", got)
		}
	})

	t.Run("the waits double up to twenty of the ladder's, and the reads end when the pull request closes", func(t *testing.T) {
		rig := newReadRig(t, approvedCapture, forever)
		rig.start(t)
		want := []time.Duration{2 * retry, 4 * retry, 8 * retry, 16 * retry, 20 * retry, 20 * retry}
		testwait.Eventually(t, "six reads after the ladder", func() bool { return len(rig.follows(t)) >= len(want) })
		for i, line := range rig.follows(t)[:len(want)] {
			if line["attempt"] != float64(i+1) || line["wait"] != float64(want[i]) || line["answered"] != string(record.MergeStateUnknown) {
				t.Fatalf("read %d after the ladder logged %v, want attempt %d after %s answering unknown", i+1, line, i+1, want[i])
			}
		}
		applyFact(t, rig.pool, "github", "closed-86", intake.PullRequestClosed{Repo: "acme/widgets", Number: 86, HeadSHA: "code",
			UpdatedAt: time.Now().UTC()}, rig.w.handlers...)
		if _, pr := capturePhase(t, rig.pool); pr.State != record.PullRequestClosed {
			t.Fatalf("the record holds the pull request %s, want it closed", pr.State)
		}
		rig.endedWithNoRead(t)
	})

	t.Run("the reads end when the record's head moves", func(t *testing.T) {
		rig := newReadRig(t, approvedCapture, forever)
		rig.start(t)
		testwait.Eventually(t, "three reads after the ladder", func() bool { return len(rig.follows(t)) >= 3 })
		recordCapture(t, rig.pool, func(pr *record.PullRequest) { pr.HeadSHA = "moved" })
		rig.endedWithNoRead(t)
	})

	t.Run("a request while a read after the ladder waits starts a climb at once", func(t *testing.T) {
		ladder := clocktest.New(time.Now().UTC())
		start := ladder.Now()
		after := func(waits int) time.Time { return start.Add(time.Duration(waits) * retry) }
		rig := newReadRig(t, approvedCapture, forever)
		rig.w.mergeStateClock = ladder
		rig.start(t)
		for _, due := range []int{1, 2, 3, 4, 6, 10} {
			moveLadderTo(t, ladder, fmt.Sprintf("the wait that ends %d of the ladder's waits after the climb's first read", due), after(due))
		}
		waitForLadderTimer(t, ladder, "the third read after the ladder to wait, eight of the ladder's waits after the second", after(18))
		if follows := rig.follows(t); len(follows) != 2 {
			t.Fatalf("the reads after the ladder logged %v before the third one's wait, want two", follows)
		}
		ladder.Set(after(14))
		mark := rig.reads.Load()
		later := settledChecksOnCode()
		later.Generation, later.Snapshot = 2, "settled-later"
		later.CheckRuns = []record.AttemptRun{{Name: "pr-checks-result", ID: 4}}
		applyFact(t, rig.pool, "github", "checks-on-code-again", later, rig.w.handlers...)
		for _, due := range []int{15, 16, 17, 18, 20} {
			moveLadderTo(t, ladder, fmt.Sprintf("the wait that ends %d of the ladder's waits after the first climb's first read", due), after(due))
		}
		testwait.Eventually(t, "the next read after the ladder", func() bool { return len(rig.follows(t)) >= 3 })
		if next := rig.follows(t)[2]; next["attempt"] != float64(1) || next["wait"] != float64(2*retry) {
			t.Fatalf("the read after the request logged %v, want the first read after a new climb", next)
		}
		if got := rig.reads.Load() - mark; got < mergeStateLadderReads+1 {
			t.Fatalf("GitHub was read %d times after the request, want the climb's %d and the read after it", got, mergeStateLadderReads)
		}
	})
}

func TestTheMergeStateFollowsGitHubAfterASecondReadEndsOnUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer pullAnswer
	}{
		{name: "GitHub answers unknown at every attempt", answer: unknownPull},
		{name: "no attempt's read succeeds", answer: unavailablePull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := make(chan struct{})
			var once sync.Once
			release := func() { once.Do(func() { close(held) }) }
			var readAt atomic.Pointer[time.Time]
			rig := newReadRig(t, captureInTesting, func(read int32) pullAnswer {
				switch {
				case read <= mergeStateLadderReads:
					return tc.answer
				case read == mergeStateLadderReads+1:
					now := time.Now()
					readAt.Store(&now)
					<-held
				}
				return conflictingPull
			})
			t.Cleanup(release)
			lastAttempt := rig.runSecondReadOut(t)
			_, pr := capturePhase(t, rig.pool)
			if _, _, found := secondReadRow(t, rig.pool); found || pr.ConflictRead != nil || pr.ConflictingHead != "" || pr.MergeForward != nil {
				t.Fatalf("after the last attempt the row is queued %t, the first read is %+v, %q is held conflicting and the merge forward is %+v; want the first read released and nothing acted on",
					found, pr.ConflictRead, pr.ConflictingHead, pr.MergeForward)
			}

			testwait.Eventually(t, "a read of the head after the second read", func() bool { return readAt.Load() != nil })
			if waited := readAt.Load().Sub(lastAttempt); waited < 2*rig.w.mergeStateWait() {
				t.Fatalf("GitHub was read again %s after the last attempt began, want at least twice the ladder's wait, %s", waited, 2*rig.w.mergeStateWait())
			}
			release()
			testwait.Eventually(t, "the read after the second read to record GitHub's CONFLICTING and log itself", func() bool {
				_, pr := capturePhase(t, rig.pool)
				return pr.ConflictRead != nil && len(rig.follows(t)) >= 1
			})
			follows := rig.follows(t)
			if len(follows) != 1 || follows[0]["attempt"] != float64(1) || follows[0]["wait"] != float64(2*rig.w.mergeStateWait()) ||
				follows[0]["head"] != "code" || follows[0]["answered"] != string(record.MergeStateDirty) {
				t.Fatalf("the reads after the second read logged %v, want one of head code, after twice the ladder's wait, answering dirty", follows)
			}
			_, pr = capturePhase(t, rig.pool)
			due, attempts, found := secondReadRow(t, rig.pool)
			if pr.ConflictRead.Head != "code" || pr.ConflictRead.Base != "main" || pr.ConflictingHead != "" ||
				!found || attempts != 0 || due.Sub(pr.ConflictRead.At.Add(time.Minute)).Abs() >= time.Microsecond {
				t.Fatalf("the record holds first read %+v and %q conflicting, and a second read is queued %t, due %s after %d attempts; want a new first read of code with its second read due a minute on",
					pr.ConflictRead, pr.ConflictingHead, found, due, attempts)
			}

			if ran := runSecondReads(t, rig.runner, pr.ConflictRead.At.Add(time.Minute)); ran != 1 {
				t.Fatalf("%d second reads ran a minute after the new first read, want one", ran)
			}
			_, pr = capturePhase(t, rig.pool)
			if pr.ConflictingHead != "code" || pr.ConflictRead != nil {
				t.Fatalf("the record holds %q conflicting with first read %+v, want the conflict of code confirmed", pr.ConflictingHead, pr.ConflictRead)
			}
			if pr.MergeForward != nil {
				t.Fatalf("the record holds merge forward %+v, want none while testing: the only reason is a missing required check", pr.MergeForward)
			}
			testwait.Eventually(t, "the follow to end on GitHub's answer", func() bool {
				running, waiting := ladders(rig.w)
				return running == 0 && waiting == 0
			})
			if got := rig.reads.Load(); got != mergeStateLadderReads+2 {
				t.Fatalf("GitHub was read %d times, want the second read's %d attempts, the read after them and the new second read", got, mergeStateLadderReads)
			}
		})
	}
}

func TestTheMergeStateFollowsGitHubAcrossARestart(t *testing.T) {
	t.Parallel()
	const pull = `{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},`
	for _, tc := range []struct {
		name   string
		answer pullAnswer
		ladder bool
	}{
		{name: "unknown queues a ladder", answer: unknownPull, ladder: true},
		{name: "mergeable null queues a ladder", answer: pullAnswer{body: pull + `"mergeable":null}`}, ladder: true},
		{name: "clean queues none", answer: cleanPull},
		{name: "dirty queues none", answer: conflictingPull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newReadRig(t, holdingUnknown(captureInTesting), func(read int32) pullAnswer {
				if read == 1 {
					return tc.answer
				}
				return cleanPull
			})
			rig.w.readIssuesAtStart(context.Background())
			if got := rig.reads.Load(); got != 1 {
				t.Fatalf("the start read read the pull request %d times, want once", got)
			}
			want := 0
			if tc.ladder {
				want = 1
			}
			if _, waiting := ladders(rig.w); waiting != want {
				t.Fatalf("the start read queued %d ladders, want a ladder %t", waiting, tc.ladder)
			}
			if !tc.ladder {
				return
			}
			if _, pr := capturePhase(t, rig.pool); pr.Mergeability != record.MergeabilityUnknown {
				t.Fatalf("after the start read the record reads %s, want GitHub's UNKNOWN", pr.Mergeability)
			}

			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			go rig.w.readMergeStates(ctx)
			testwait.Eventually(t, "the ladder to read GitHub again and end on its answer", func() bool {
				running, waiting := ladders(rig.w)
				return rig.reads.Load() == 2 && running == 0 && waiting == 0
			})
			if _, pr := capturePhase(t, rig.pool); pr.MergeState != record.MergeStateClean || pr.Mergeability != record.MergeabilityMergeable {
				t.Fatalf("after the ladder the record reads %s/%s, want GitHub's MERGEABLE/clean", pr.Mergeability, pr.MergeState)
			}
		})
	}
}

func TestAnIncompleteStartReadQueuesALadderWhenTheIssueRecordReadFails(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t, approvedCapture, func(read int32) pullAnswer {
		if read == 1 {
			return unknownPull
		}
		return cleanPull
	})
	armed := &armedFailure{}
	rig.w.records = failingIssueRecords{Store: rig.w.records, armed: armed}
	ctx := context.Background()
	if computing, err := rig.w.readIssuePullRequest(ctx, "CAPTURE-1", ""); !computing || err != nil {
		t.Fatalf("start read reports computing %t with error %v, want an incomplete merge state", computing, err)
	}
	armed.on.Store(true)
	rig.w.ladderAtStart(ctx, "CAPTURE-1", ownWork("CAPTURE-1"))
	if armed.on.Load() {
		t.Fatal("the issue record read did not encounter the injected error")
	}
	if _, waiting := ladders(rig.w); waiting != 1 {
		t.Fatalf("the start read left %d ladders queued after the record error, want one", waiting)
	}

	rig.reading(t)
	testwait.Eventually(t, "the queued read to record GitHub's clean merge state", func() bool {
		return recordedPull(t, rig.pool, "CAPTURE-1").MergeState == record.MergeStateClean
	})
}

func TestTheMergeStateReadMovesAnApprovedIssueToAccepting(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	approvedCapture(t, pool)
	var reads atomic.Int32
	w := readRuntime(pool, countingPullStandIn(t, "clean", &reads).URL, quietLogger())
	w.mergeStateRetry = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.readMergeStates(ctx)

	if _, err := intake.ApplyFact(ctx, pool, "github", "checks-on-code", settledChecksOnCode(), w.handlers...); err != nil {
		t.Fatalf("apply the CI settlement: %v", err)
	}
	testwait.Eventually(t, "the approval reached accepting", func() bool {
		got, _ := capturePhase(t, pool)
		return got == phase.Accepting
	})
	if got := reads.Load(); got != 1 {
		t.Fatalf("GitHub was read %d times, want one: its first answer was a state the issue may advance on", got)
	}
}

func TestNoMergeStateIsReadWithoutAnApprovalStanding(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review",
		record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: "review-claim"})
	var reads atomic.Int32
	w := readRuntime(pool, countingPullStandIn(t, "clean", &reads).URL, quietLogger())
	w.mergeStateRetry = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.readMergeStates(ctx)

	if _, err := intake.ApplyFact(ctx, pool, "github", "checks-on-code", settledChecksOnCode(), w.handlers...); err != nil {
		t.Fatalf("apply the CI settlement: %v", err)
	}
	w.mergeStateMu.Lock()
	queued, running, batches := len(w.mergeStateQueued), len(w.mergeStateRunning), len(w.baseReads)
	w.mergeStateMu.Unlock()
	if queued != 0 || running != 0 || batches != 0 {
		t.Fatalf("after the settlement %d issues are queued for a read, %d ladders run and %d bases' batches stand, want none: no approval stands on the head", queued, running, batches)
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("GitHub was read %d times, want none: no approval stands on the head", got)
	}
}

func TestAMergeStateRequestArrivingWhileTheLadderReadsIsNotLost(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	approvedCapture(t, pool)
	var reads atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/pulls/86" {
			http.NotFound(w, r)
			return
		}
		state := "clean"
		if reads.Add(1) == 1 {
			state = "behind"
			<-release
		}
		w.Write([]byte(`{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":true,"mergeable_state":"` + state + `"}`))
	}))
	t.Cleanup(server.Close)
	w := readRuntime(pool, server.URL, quietLogger())
	w.mergeStateRetry = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer close(release)
	go w.readMergeStates(ctx)

	if _, err := intake.ApplyFact(ctx, pool, "github", "checks-on-code", settledChecksOnCode(), w.handlers...); err != nil {
		t.Fatalf("apply the CI settlement: %v", err)
	}
	testwait.Eventually(t, "the ladder is reading GitHub", func() bool { return reads.Load() == 1 })

	later := settledChecksOnCode()
	later.Generation, later.Snapshot = 2, "settled-later"
	later.CheckRuns = []record.AttemptRun{{Name: "pr-checks-result", ID: 4}}
	if _, err := intake.ApplyFact(ctx, pool, "github", "checks-on-code-again", later, w.handlers...); err != nil {
		t.Fatalf("apply the second CI settlement: %v", err)
	}
	testwait.Eventually(t, "the request reached the ladder that is running", func() bool {
		w.mergeStateMu.Lock()
		defer w.mergeStateMu.Unlock()
		run := w.mergeStateRunning[ownWork("CAPTURE-1")]
		return run != nil && run.asked
	})
	release <- struct{}{}

	testwait.Eventually(t, "the approval reached accepting", func() bool {
		got, _ := capturePhase(t, pool)
		return got == phase.Accepting
	})
	testwait.Eventually(t, "the ladder to take its mark off once the climbs are over", func() bool {
		running, _ := ladders(w)
		return running == 0
	})
	if got := reads.Load(); got != 2 {
		t.Fatalf("GitHub was read %d times, want two: the first answer ended one climb, and the request that arrived during it asked for another", got)
	}
	if running, _ := ladders(w); running != 0 {
		t.Fatalf("%d ladders are still marked as running, want none once the climbs are over", running)
	}
}

func captureOnMain(at phase.Phase, status string) func(*testing.T, *store.Pool) {
	return func(t *testing.T, pool *store.Pool) {
		t.Helper()
		seedCapture(t, pool, at, status)
		recordCapture(t, pool, func(pr *record.PullRequest) { pr.Base = "main" })
	}
}

func holdingUnknown(seed func(*testing.T, *store.Pool)) func(*testing.T, *store.Pool) {
	return func(t *testing.T, pool *store.Pool) {
		t.Helper()
		seed(t, pool)
		if _, err := pool.Exec(context.Background(), "update pull_requests set merge_state = 'unknown', mergeability = 'UNKNOWN' where issue = 'CAPTURE-1'"); err != nil {
			t.Fatalf("record CAPTURE-1's merge state unknown: %v", err)
		}
	}
}

func forever(int32) pullAnswer { return unknownPull }

func (rig *readRig) reading(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go rig.w.readMergeStates(ctx)
}

func (rig *readRig) climbedAndFollowed(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the climb's reads and a read after it", func() bool {
		return rig.reads.Load() > mergeStateLadderReads && len(rig.follows(t)) >= 1
	})
}

func (rig *readRig) readOnceMovingNothing(t *testing.T, why string) {
	t.Helper()
	rig.readsMovingNothing(t, 1, record.MergeabilityUnknown, record.MergeStateUnknown, why)
}

func (rig *readRig) readsMovingNothing(t *testing.T, reads int32, mergeability record.Mergeability, state record.MergeState, why string) {
	t.Helper()
	testwait.Eventually(t, "the reads of GitHub", func() bool { return rig.reads.Load() >= reads })
	laddersReturned(t, "the ladders that made the reads to return")
	if got := rig.reads.Load(); got != reads {
		t.Fatalf("GitHub was read %d times, want %d: %s, and GitHub's answer asks for no climb and no follow", got, reads, why)
	}
	if follows := rig.follows(t); len(follows) != 0 {
		t.Fatalf("the reads after the ladder logged %v, want none", follows)
	}
	if running, waiting := ladders(rig.w); running != 0 || waiting != 0 {
		t.Fatalf("%d issues are queued for a read and %d ladders are running, want none after the reads", waiting, running)
	}
	read, err := issueRecord(context.Background(), rig.pool, rig.w.records, "CAPTURE-1", "")
	if err != nil {
		t.Fatal(err)
	}
	recorded, pr := read.issue, read.pullRequest()
	if recorded == nil || recorded.Phase != phase.Merging || recorded.Status != "retro" {
		t.Fatalf("after the reads the issue is %+v, want it still in merging with retro", recorded)
	}
	if pr == nil {
		t.Fatal("after the reads CAPTURE-1 records no pull request")
	}
	if pr.Mergeability != mergeability || pr.MergeState != state || pr.BaseMoved != "" {
		t.Fatalf("the record holds %s/%s with the base moved to %q, want GitHub's %s/%s recorded as the read's answer",
			pr.Mergeability, pr.MergeState, pr.BaseMoved, mergeability, state)
	}
	if pr.ConflictRead != nil || pr.ConflictingHead != "" || pr.MergeForward != nil {
		t.Fatalf("the record holds first read %+v, %q conflicting and merge forward %+v, want nothing acted on",
			pr.ConflictRead, pr.ConflictingHead, pr.MergeForward)
	}
	if rows := outboxRowsOf(t, rig.pool, "CAPTURE-1"); rows != 0 {
		t.Fatalf("the outbox holds %d rows of CAPTURE-1, want none: the reads moved nothing", rows)
	}
}

// nowhere. The start reads the head because its record holds `unknown` (holdingUnknown), which
// owes the start a read. The same push or start over an issue in reviewing climbs and follows the
// head while GitHub answers `unknown`, so the one read is the merging phase's rule,
func TestABasePushOrAStartReadReadsAMergingHeadOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, why string
		start     bool
		trigger   func(t *testing.T, rig *readRig)
	}{
		{name: "a base push", why: "a base push reads a merging head once", trigger: func(t *testing.T, rig *readRig) {
			pushOntoMain(t, rig.pool, rig.w, "main-moved")
		}},
		{name: "the start read", why: "the start read of a merging head is its one read", start: true, trigger: func(_ *testing.T, rig *readRig) {
			rig.w.readIssuesAtStart(context.Background())
		}},
	} {
		seed := func(at phase.Phase, status string) func(*testing.T, *store.Pool) {
			if tc.start {
				return holdingUnknown(captureOnMain(at, status))
			}
			return captureOnMain(at, status)
		}
		t.Run(tc.name+": merging reads once and moves nothing", func(t *testing.T) {
			rig := newReadRig(t, seed(phase.Merging, "retro"), forever)
			rig.reading(t)
			tc.trigger(t, rig)
			rig.readOnceMovingNothing(t, tc.why)
		})
		t.Run(tc.name+": reviewing climbs and follows", func(t *testing.T) {
			rig := newReadRig(t, seed(phase.Reviewing, "needs_review"), forever)
			rig.reading(t)
			tc.trigger(t, rig)
			rig.climbedAndFollowed(t)
		})
	}
}

// issue more than that. The start reads the head because its record holds `unknown`
// (holdingUnknown), which owes the start a read.
func TestABasePushOrAStartReadOfAMergingHeadThatAnswersIncompleteBlockedReadsItOnce(t *testing.T) {
	t.Parallel()
	const head = `"base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"}`
	null := pullAnswer{body: `{"number":86,"state":"open",` + head + `,"mergeable":null,"mergeable_state":"blocked","requested_reviewers":[],"requested_teams":[]}`}
	mergeable := pullAnswer{body: `{"number":86,"state":"open",` + head + `,"mergeable":true,"mergeable_state":"blocked","requested_reviewers":[],"requested_teams":[]}`}
	for _, tc := range []struct {
		name, why    string
		start        bool
		reads        int32
		mergeability record.Mergeability
		answer       func(read int32) pullAnswer
		trigger      func(t *testing.T, rig *readRig)
	}{
		{name: "a base push", why: "a base push reads a merging head once", reads: 1, mergeability: record.MergeabilityUnknown,
			answer: func(int32) pullAnswer { return null },
			trigger: func(t *testing.T, rig *readRig) {
				pushOntoMain(t, rig.pool, rig.w, "main-moved")
			}},
		{name: "the start read", why: "the start read of a merging head is its one read, with the whole answer's", start: true, reads: 2, mergeability: record.MergeabilityMergeable,
			answer: func(read int32) pullAnswer {
				switch read {
				case 1:
					return mergeable
				case 2:
					return unavailablePull
				}
				return null
			},
			trigger: func(_ *testing.T, rig *readRig) { rig.w.readIssuesAtStart(context.Background()) }},
	} {
		seed := func(at phase.Phase, status string) func(*testing.T, *store.Pool) {
			if tc.start {
				return holdingUnknown(captureOnMain(at, status))
			}
			return captureOnMain(at, status)
		}
		t.Run(tc.name+": merging reads once and moves nothing", func(t *testing.T) {
			rig := newReadRig(t, seed(phase.Merging, "retro"), tc.answer)
			rig.reading(t)
			tc.trigger(t, rig)
			rig.readsMovingNothing(t, tc.reads, tc.mergeability, record.MergeStateBlocked, tc.why)
		})
		t.Run(tc.name+": reviewing climbs and follows", func(t *testing.T) {
			rig := newReadRig(t, seed(phase.Reviewing, "needs_review"), tc.answer)
			rig.reading(t)
			tc.trigger(t, rig)
			rig.climbedAndFollowed(t)
		})
	}
}

// the base's one, which answers `unknown`. The start reads the head because its record holds
// `unknown` (holdingUnknown), which owes the start a read. The negative control is a
// startReadFailed that gives every issue to followOnBase. The merging issue is then read again on
// the follow's waits, as the reviewing case expects.
func TestAFailedStartReadOfAMergingHeadLeavesItsOneReadToItsBase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answer  func(read int32) pullAnswer
		prepare func(rig *readRig)
	}{
		{name: "GitHub's 502", answer: func(read int32) pullAnswer {
			if read == 1 {
				return unavailablePull
			}
			return unknownPull
		}, prepare: func(*readRig) {}},
		{name: "GitHub's rate limit", answer: forever, prepare: func(rig *readRig) { rig.refuseREST.Store(true) }},
	} {
		t.Run(tc.name+": merging reads once on its base and moves nothing", func(t *testing.T) {
			rig := newReadRig(t, holdingUnknown(captureOnMain(phase.Merging, "retro")), tc.answer)
			tc.prepare(rig)
			rig.reading(t)
			rig.w.readIssuesAtStart(context.Background())
			rig.readsMovingNothing(t, 2, record.MergeabilityUnknown, record.MergeStateUnknown,
				"the start read failed, and its base's batch made the one read of a merging head")
		})
		t.Run(tc.name+": reviewing follows on its base", func(t *testing.T) {
			rig := newReadRig(t, holdingUnknown(captureOnMain(phase.Reviewing, "needs_review")), tc.answer)
			tc.prepare(rig)
			rig.reading(t)
			rig.w.readIssuesAtStart(context.Background())
			testwait.Eventually(t, "the reads after the ladder that follow the head the failed start read handed over", func() bool {
				return len(rig.follows(t)) >= 2
			})
		})
	}
}

func TestAClimbOrAFollowOutranksOneReadOfTheSameIssue(t *testing.T) {
	t.Parallel()
	acme := ghrepo.MustParse("acme/widgets")
	once := func(rig *readRig) {
		rig.w.queueBaseMergeStates("acme/widgets", "main", []workflow.BaseRead{{PullRequestKey: workflow.PullRequestKey{Repo: "acme/widgets", Number: 86}, Once: true}})
	}
	climb := func(rig *readRig) {
		rig.w.queueBaseMergeStates("acme/widgets", "main", []workflow.BaseRead{{PullRequestKey: workflow.PullRequestKey{Repo: "acme/widgets", Number: 86}}})
	}
	follow := func(rig *readRig) {
		rig.w.queueBaseReads(acme, "main", []baseRequest{{pull: ownWork("CAPTURE-1"), head: "code"}}, false)
	}
	placed := func(t *testing.T, rig *readRig, what string, holds func(baseOwed) bool) {
		t.Helper()
		testwait.Eventually(t, what, func() bool {
			rig.w.mergeStateMu.Lock()
			defer rig.w.mergeStateMu.Unlock()
			read := rig.w.baseReads[rig.w.baseReadOf[ownWork("CAPTURE-1")]]
			if read == nil {
				return false
			}
			place, owed := read.owed[ownWork("CAPTURE-1")]
			return owed && holds(place)
		})
	}
	askedNow := func(rig *readRig) uint64 {
		_, asked := rig.w.heldUnder(ownWork("CAPTURE-1"))
		return asked
	}
	heldFirst := func(answer func(read int32) pullAnswer) (func(int32) pullAnswer, func()) {
		held := make(chan struct{})
		return func(read int32) pullAnswer {
			if read == 1 {
				<-held
			}
			return answer(read)
		}, sync.OnceFunc(func() { close(held) })
	}

	for _, onceFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("a climb queued beside one read climbs, one read first %t", onceFirst), func(t *testing.T) {
			rig := newReadRig(t, captureOnMain(phase.Merging, "retro"), forever)
			if onceFirst {
				once(rig)
				climb(rig)
			} else {
				climb(rig)
				once(rig)
			}
			rig.reading(t)
			rig.climbedAndFollowed(t)
		})
		t.Run(fmt.Sprintf("a follow queued beside one read follows, one read first %t", onceFirst), func(t *testing.T) {
			rig := newReadRig(t, captureOnMain(phase.Merging, "retro"), forever)
			if onceFirst {
				once(rig)
			}
			follow(rig)
			if !onceFirst {
				once(rig)
			}
			rig.reading(t)
			testwait.Eventually(t, "a read after the ladder", func() bool { return len(rig.follows(t)) >= 1 })
		})
	}

	t.Run("a climb asked while one read runs climbs after it", func(t *testing.T) {
		answer, release := heldFirst(forever)
		rig := newReadRig(t, captureOnMain(phase.Merging, "retro"), answer)
		t.Cleanup(release)
		rig.reading(t)
		once(rig)
		testwait.Eventually(t, "the one read to reach GitHub", func() bool { return rig.reads.Load() == 1 })
		climb(rig)
		placed(t, rig, "the climb asked of the issue its one read is running for", func(place baseOwed) bool {
			return place.climb && !place.once
		})
		release()
		rig.climbedAndFollowed(t)
	})

	t.Run("one read asked while a climb runs is answered by the climb's next read", func(t *testing.T) {
		answer, release := heldFirst(func(read int32) pullAnswer {
			if read == 2 {
				return cleanPull
			}
			return unknownPull
		})
		rig := newReadRig(t, captureOnMain(phase.Merging, "retro"), answer)
		t.Cleanup(release)
		rig.reading(t)
		climb(rig)
		testwait.Eventually(t, "the climb's first read to reach GitHub", func() bool { return rig.reads.Load() == 1 })
		before := askedNow(rig)
		once(rig)
		placed(t, rig, "the one read asked of the issue its climb is running for", func(place baseOwed) bool {
			return place.climb && !place.once && place.asked > before
		})
		release()
		testwait.Eventually(t, "the climb to end on the state its second read answers", func() bool {
			running, waiting := ladders(rig.w)
			return rig.reads.Load() >= 2 && running == 0 && waiting == 0
		})
		laddersReturned(t, "the ladder of main's batch that climbed to return")
		if got := rig.reads.Load(); got != 2 {
			t.Fatalf("GitHub was read %d times, want two: the climb's, the second made after the one read was asked, which answers it", got)
		}
		if follows := rig.follows(t); len(follows) != 0 {
			t.Fatalf("the reads after the ladder logged %v, want none", follows)
		}
	})
}

func TestAConditionalReadAnswered304LeavesTheRecordAsItWas(t *testing.T) {
	t.Parallel()
	const blocked = `{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":true,"mergeable_state":"blocked"}`
	var mu sync.Mutex
	asked := map[string][]string{}
	served := map[string][]int{}
	bodies := map[string]string{
		"/repos/acme/widgets/pulls/86":            blocked,
		"/repos/acme/widgets/rules/branches/main": `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"lint"}]}}]`,
		"/repos/acme/widgets/branches/main":       `{"name":"main","protected":false}`,
	}
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		etag := `W/"` + strings.ReplaceAll(r.URL.Path, "/", "-") + `"`
		status := http.StatusOK
		if r.Header.Get("If-None-Match") == etag {
			status = http.StatusNotModified
		}
		mu.Lock()
		asked[r.URL.Path] = append(asked[r.URL.Path], r.Header.Get("If-None-Match"))
		served[r.URL.Path] = append(served[r.URL.Path], status)
		mu.Unlock()
		w.Header().Set("ETag", etag)
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = io.WriteString(w, body)
		}
	}})

	t.Run("a pull request read again unchanged", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		captureInTesting(t, pool)
		w := readRuntime(pool, api, quietLogger())
		state, _, _, err := w.readMergeState(context.Background(), ownWork("CAPTURE-1"))
		if err != nil || state != record.MergeStateBlocked {
			t.Fatalf("the first read answered %s, %v; want blocked", state, err)
		}
		first := recordedPull(t, pool, "CAPTURE-1")
		state, _, pr, err := w.readMergeState(context.Background(), ownWork("CAPTURE-1"))
		if err != nil || state != record.MergeStateBlocked || pr == nil || pr.HeadSHA != "code" {
			t.Fatalf("the read answered 304 answered %s of %+v, %v; want the blocked of the answer it kept, at code", state, pr, err)
		}
		mu.Lock()
		path := "/repos/acme/widgets/pulls/86"
		gotAsked, gotServed := slices.Clone(asked[path]), slices.Clone(served[path])
		mu.Unlock()
		if len(gotServed) < 2 || gotServed[len(gotServed)-1] != http.StatusNotModified || gotAsked[len(gotAsked)-1] != `W/"-repos-acme-widgets-pulls-86"` {
			t.Fatalf("GitHub was asked with %q and answered %v, want the second read to carry the first answer's ETag and be answered 304", gotAsked, gotServed)
		}
		after := recordedPull(t, pool, "CAPTURE-1")
		if after.MergeState != first.MergeState || after.Mergeability != first.Mergeability || after.HeadSHA != first.HeadSHA ||
			after.Base != first.Base || after.ConflictRead != nil || after.StateReadAt.Before(first.StateReadAt) {
			t.Fatalf("after the 304 the record holds %s/%s at %s on %q, read %s; want the %s/%s at %s on %q of the read before it, read no earlier than %s",
				after.Mergeability, after.MergeState, after.HeadSHA, after.Base, after.StateReadAt,
				first.Mergeability, first.MergeState, first.HeadSHA, first.Base, first.StateReadAt)
		}
	})

	t.Run("a base's rules read again unchanged", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		w := readRuntime(pool, api, quietLogger())
		acme := ghrepo.MustParse("acme/widgets")
		github := githubrest.Client{Token: "outbox-token", API: githubrest.RepositoryAPI(api, acme), Scope: implementScope(acme)}
		pr := record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "code"}
		first := w.readBaseRules(context.Background(), github, pr, "main")
		again := w.readBaseRules(context.Background(), github, pr, "main")
		if !slices.Equal(first.Required, []string{"lint"}) || !slices.Equal(again.Required, first.Required) || again.Strict != first.Strict || again.Unread != "" {
			t.Fatalf("the rules read %+v and then %+v, want lint required both times", first, again)
		}
		mu.Lock()
		defer mu.Unlock()
		for _, path := range []string{"/repos/acme/widgets/rules/branches/main", "/repos/acme/widgets/branches/main"} {
			if got := served[path]; len(got) < 2 || got[len(got)-1] != http.StatusNotModified {
				t.Fatalf("GitHub answered %s with %v, want the second read answered 304", path, got)
			}
		}
	})
}
