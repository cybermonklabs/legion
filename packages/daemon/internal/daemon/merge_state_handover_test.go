package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestAFailedReadLosesNoHeadHandedToItsBase(t *testing.T) {
	t.Parallel()
	type logged struct {
		attempt, waits int
		answered       string
	}
	noAnswerThenDirty := []logged{{1, 2, "no answer"}, {2, 4, string(record.MergeStateDirty)}}
	dirty := []logged{{1, 2, string(record.MergeStateDirty)}}
	failReads := func(w *workflowRuntime, armed *armedFailure) {
		w.records = failingPullRecords{Store: w.records, armed: armed}
	}
	failMints := func(w *workflowRuntime, armed *armedFailure) {
		w.tokens = failingTokens{Tokens: w.tokens, armed: armed}
	}
	failWrites := func(w *workflowRuntime, armed *armedFailure) {
		w.engineOver(failingPullWrites{Store: record.NewStore(), armed: armed})
	}
	const (
		baseRecordRead = "github: read the record of a pull request owed a merge-state read"
		baseMint       = "github: mint the implement App token to read the merge state"
		climbRead      = "read GitHub's merge state for an issue whose read was asked for"
		climbWrite     = "github: the record did not take GitHub's merge state for an issue whose read was asked for"
		baseWrite      = "github: the record did not take GitHub's merge state for a pull request owed a merge-state read"
	)
	for _, tc := range []struct {
		name         string
		second       bool
		after        int32
		answer, then pullAnswer
		wrap         func(*workflowRuntime, *armedFailure)
		warning      string
		logs         []logged
		reads        int32
	}{
		{name: "the base's record read after a climb's handover", after: mergeStateLadderReads, answer: unknownPull, then: conflictingPull, wrap: failReads, warning: baseRecordRead, logs: noAnswerThenDirty, reads: mergeStateLadderReads + 1},
		{name: "the base's record read after a second read's handover", second: true, after: mergeStateLadderReads, answer: unknownPull, then: conflictingPull, wrap: failReads, warning: baseRecordRead, logs: noAnswerThenDirty, reads: mergeStateLadderReads + 1},
		{name: "the base's mint after a climb's handover", after: mergeStateLadderReads, answer: unknownPull, then: conflictingPull, wrap: failMints, warning: baseMint, logs: noAnswerThenDirty, reads: mergeStateLadderReads + 1},
		{name: "a climb's record read after an unknown answer", after: 1, answer: unknownPull, then: conflictingPull, wrap: failReads, warning: climbRead, logs: dirty, reads: 2},
		{name: "a climb's REST read refused 403 after an unknown answer", after: 1, answer: unknownPull, then: refusedPull, warning: climbRead, logs: dirty, reads: 3},
		{name: "the record's write of a climb's answer", after: 1, answer: conflictingPull, then: conflictingPull, wrap: failWrites, warning: climbWrite, logs: dirty, reads: 2},
		{name: "the record's write of the base's answer", after: mergeStateLadderReads + 1, answer: conflictingPull, then: conflictingPull, wrap: failWrites, warning: baseWrite, logs: noAnswerThenDirty, reads: mergeStateLadderReads + 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			armed := &armedFailure{}
			seed := approvedCapture
			if tc.second {
				seed = captureInTesting
			}
			rig := newReadRig(t, seed, func(read int32) pullAnswer {
				switch {
				case read < tc.after:
					return unknownPull
				case read == tc.after:
					armed.on.Store(true)
					return tc.answer
				case read == tc.after+1:
					return tc.then
				}
				return conflictingPull
			})
			if tc.wrap != nil {
				tc.wrap(rig.w, armed)
			}
			if tc.second {
				rig.runSecondReadOut(t)
			} else {
				rig.start(t)
			}

			testwait.Eventually(t, "the base's reads to record GitHub's CONFLICTING after the failure", func() bool {
				_, pr := capturePhase(t, rig.pool)
				return pr.ConflictRead != nil && len(rig.follows(t)) >= len(tc.logs)
			})
			if warned := loggedLines(t, rig.logs.String(), tc.warning); len(warned) != 1 {
				t.Fatalf("the daemon logged %v, want %q once", warned, tc.warning)
			}
			unit := rig.w.mergeStateWait()
			follows := rig.follows(t)
			matches := len(follows) == len(tc.logs)
			for i := 0; matches && i < len(follows); i++ {
				want := tc.logs[i]
				matches = follows[i]["attempt"] == float64(want.attempt) && follows[i]["wait"] == float64(time.Duration(want.waits)*unit) &&
					follows[i]["answered"] == want.answered && follows[i]["head"] == "code"
			}
			if !matches {
				t.Fatalf("the base's reads logged %v, want %+v in the ladder's waits of %s", follows, tc.logs, unit)
			}
			if got := rig.reads.Load(); got != tc.reads {
				t.Fatalf("GitHub was read %d times, want %d", got, tc.reads)
			}
			_, pr := capturePhase(t, rig.pool)
			if pr.Mergeability != record.MergeabilityConflicting || pr.ConflictRead.Head != "code" || pr.ConflictRead.Base != "main" {
				t.Fatalf("the record holds %s with first read %+v, want GitHub's CONFLICTING recorded as the first read of code on main", pr.Mergeability, pr.ConflictRead)
			}
		})
	}
}

func TestAClimbWhoseFirstReadFailsLeavesTheHeadWithItsBase(t *testing.T) {
	t.Parallel()
	const slower = 200 * time.Millisecond
	rig := newReadRig(t, approvedCapture, func(read int32) pullAnswer {
		if read <= mergeStateLadderReads {
			return unknownPull
		}
		return conflictingPull
	})
	rig.w.mergeStateRetry = slower
	rig.start(t)
	testwait.Eventually(t, "the climb to hand the head to its base", func() bool {
		rig.w.mergeStateMu.Lock()
		defer rig.w.mergeStateMu.Unlock()
		return rig.w.baseReadOf[ownWork("CAPTURE-1")] != ""
	})
	rig.refuseREST.Store(true)
	later := settledChecksOnCode()
	later.Generation, later.Snapshot = 2, "settled-later"
	later.CheckRuns = []record.AttemptRun{{Name: "pr-checks-result", ID: 4}}
	applyFact(t, rig.pool, "github", "checks-on-code-again", later, rig.w.handlers...)

	const climbRead = "read GitHub's merge state for an issue whose read was asked for"
	testwait.Eventually(t, "the base's reads to record GitHub's CONFLICTING, and the climb's read to be refused", func() bool {
		_, pr := capturePhase(t, rig.pool)
		return pr.ConflictRead != nil && len(loggedLines(t, rig.logs.String(), climbRead)) > 0 && len(rig.follows(t)) >= 1
	})
	refused := loggedLines(t, rig.logs.String(), climbRead)
	if len(refused) != 1 || refused[0]["read"] != float64(1) || refused[0]["handedToBase"] != false {
		t.Fatalf("the climbs logged %v failed reads, want the second climb's first read refused, with nothing to hand back", refused)
	}
	follows := rig.follows(t)
	if len(follows) != 1 || follows[0]["attempt"] != float64(1) || follows[0]["wait"] != float64(2*slower) ||
		follows[0]["answered"] != string(record.MergeStateDirty) {
		t.Fatalf("the base's reads logged %v, want its first read of the head handed over, after two of the ladder's waits, answering dirty", follows)
	}
	if got := rig.reads.Load(); got != mergeStateLadderReads+2 {
		t.Fatalf("GitHub was read %d times, want the first climb's %d, the second climb's refused read and the base's", got, mergeStateLadderReads)
	}
	_, pr := capturePhase(t, rig.pool)
	if pr.Mergeability != record.MergeabilityConflicting || pr.ConflictRead.Head != "code" || pr.ConflictRead.Base != "main" {
		t.Fatalf("the record holds %s with first read %+v, want GitHub's CONFLICTING recorded as the first read of code on main", pr.Mergeability, pr.ConflictRead)
	}
}

func TestABasePushDuringAClimbsFirstReadKeepsItsRead(t *testing.T) {
	t.Parallel()
	acme := ghrepo.MustParse("acme/widgets")
	key := baseReadKey(acme, "main")
	climbing := func(w *workflowRuntime) bool {
		w.mergeStateMu.Lock()
		defer w.mergeStateMu.Unlock()
		_, running := w.mergeStateRunning[ownWork("CAPTURE-1")]
		return running
	}
	batched := func(w *workflowRuntime) bool {
		w.mergeStateMu.Lock()
		defer w.mergeStateMu.Unlock()
		return w.baseReads[key] != nil
	}
	for _, tc := range []struct {
		name          string
		handed, ended bool
		reads         int32
		readsAre      string
	}{
		{name: "no batch holds the issue", reads: 2, readsAre: "the climb's first read and the push's"},
		{name: "its base's batch holds the issue", handed: true, reads: 2, readsAre: "the climb's first read and the push's"},
		{name: "its base's batch holds the issue and ends during the first read", handed: true, ended: true, reads: 3,
			readsAre: "the climb's first read, the base's follow that ended the batch, and the push's"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			push := tc.reads
			var current atomic.Pointer[readRig]
			rig := newReadRig(t, captureInTesting, func(read int32) pullAnswer {
				w := current.Load().w
				switch {
				case read == 1:
					if tc.ended {
						w.mergeStateMu.Lock()
						if batch := w.baseReads[key]; batch == nil {
							t.Errorf("no batch of main holds CAPTURE-1 as the climb's first read runs, want the one the hand-over made")
						} else {
							place := batch.owed[ownWork("CAPTURE-1")]
							place.due = time.Now().UTC()
							batch.owed[ownWork("CAPTURE-1")] = place
							nudge(batch.wake)
						}
						w.mergeStateMu.Unlock()
						if !testwait.Holds(10*time.Second, time.Millisecond, func() bool { return !batched(w) }) {
							t.Errorf("the base's batch did not end after its follow read the issue")
						}
					}
					w.queueBaseMergeStates("acme/widgets", "main", []workflow.BaseRead{{PullRequestKey: workflow.PullRequestKey{Repo: "acme/widgets", Number: 86}}})
					return cleanPull
				case read < push:
					return cleanPull
				case read == push:
					if !testwait.Holds(10*time.Second, time.Millisecond, func() bool { return !climbing(w) }) {
						t.Errorf("the climb did not end before the push's read")
					}
				}
				return conflictingPull
			})
			current.Store(rig)
			rig.w.mergeStateRetry = time.Hour
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			go rig.w.readMergeStates(ctx)
			if tc.handed {
				rig.w.queueBaseReads(acme, "main", []baseRequest{{pull: ownWork("CAPTURE-1"), head: "code"}}, false)
				if held, asked := rig.w.heldUnder(ownWork("CAPTURE-1")); held != key || asked == 0 {
					t.Fatalf("the base's batch holds CAPTURE-1 as %q under request %d, want main's batch under a request of its own", held, asked)
				}
			}
			rig.w.queueMergeState(ownWork("CAPTURE-1"))

			testwait.Eventually(t, "the push's read to record GitHub's CONFLICTING after the climb's first read", func() bool {
				_, pr := capturePhase(t, rig.pool)
				return pr.ConflictRead != nil
			})
			if got := rig.reads.Load(); got != tc.reads {
				t.Fatalf("GitHub was read %d times, want %d: %s", got, tc.reads, tc.readsAre)
			}
			_, pr := capturePhase(t, rig.pool)
			if pr.Mergeability != record.MergeabilityConflicting || pr.ConflictRead.Head != "code" || pr.ConflictRead.Base != "main" {
				t.Fatalf("the record holds %s with first read %+v, want GitHub's CONFLICTING recorded as the first read of code on main", pr.Mergeability, pr.ConflictRead)
			}
		})
	}
}

func TestAClimbsFirstReadTakesTheIssueOutOfItsBase(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t, captureInTesting, func(int32) pullAnswer { return cleanPull })
	rig.w.mergeStateRetry = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go rig.w.readMergeStates(ctx)
	rig.w.queueBaseReads(ghrepo.MustParse("acme/widgets"), "main", []baseRequest{{pull: ownWork("CAPTURE-1"), head: "code"}}, false)
	rig.w.queueMergeState(ownWork("CAPTURE-1"))

	testwait.Eventually(t, "the climb's read, and the climb and the base's batch to end", func() bool {
		running, waiting := ladders(rig.w)
		return rig.reads.Load() == 1 && running == 0 && waiting == 0
	})
	if got := rig.reads.Load(); got != 1 {
		t.Fatalf("GitHub was read %d times, want the climb's one read", got)
	}
	if held, _ := rig.w.heldUnder(ownWork("CAPTURE-1")); held != "" {
		t.Fatalf("CAPTURE-1 is held by %q after the climb read it, want no batch", held)
	}
}

type armedFailure struct {
	on atomic.Bool
}

func (a *armedFailure) fire() bool {
	return a.on.CompareAndSwap(true, false)
}

type failingIssueRecords struct {
	record.Store
	armed *armedFailure
}

func (s failingIssueRecords) Issue(ctx context.Context, tx pgx.Tx, issue string) (*record.Issue, error) {
	if s.armed.fire() {
		return nil, errors.New("the database closed the connection")
	}
	return s.Store.Issue(ctx, tx, issue)
}

type failingPullRecords struct {
	record.Store
	armed *armedFailure
}

func (s failingPullRecords) PullRequestRowByNumber(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	if s.armed.fire() {
		return nil, errors.New("the database closed the connection")
	}
	return s.Store.PullRequestRowByNumber(ctx, tx, repo, number)
}

type failingPullWrites struct {
	record.Store
	armed *armedFailure
}

func (s failingPullWrites) PutPullRequest(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	if s.armed.fire() {
		return errors.New("the database closed the connection")
	}
	return s.Store.PutPullRequest(ctx, tx, pr)
}

type failingTokens struct {
	appauth.Tokens
	armed *armedFailure
}

func (s failingTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	if s.armed.fire() {
		return appauth.Lease{}, mintTimedOut(role, owner)
	}
	return s.Tokens.Token(ctx, role, owner)
}

func mintTimedOut(role appauth.AppRole, owner string) error {
	return &appauth.TransientError{Err: fmt.Errorf("mint the %s token for %s: %w", role, owner, context.DeadlineExceeded)}
}
