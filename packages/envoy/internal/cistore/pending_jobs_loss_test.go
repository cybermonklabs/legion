//go:build testhooks

package cistore

import (
	"context"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASecondDeliveryOfACommitTakesItsPendingJobsWhileTheFirstWaitsForAHeldHandshake(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "66", "6666666666666666666666666666666666666666"}
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	client := bustest.HeldClient(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond))
	t.Cleanup(hold.Release)
	conn := client.Connection()
	testnats.OwnConnectTimeout(t, conn)
	s := openStore(t, bustest.Fixture(client.Conn))
	onStandingFake(s)
	opened, inMutex := s.kv, make(chan struct{}, 16)
	s.kv = func() bus.KeyValue {
		inMutex <- struct{}{}
		return opened()
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	t.Cleanup(cancel)
	note := func(id uint64) <-chan error {
		noted := make(chan error, 1)
		go func() {
			noted <- s.notePending(ctx, contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: id, Attempt: 2})
		}()
		return noted
	}

	testwait.Receive(t, "a reconnect's handshake to reach the hold", hold.Hold())
	first := note(6601)
	testwait.Receive(t, "the first delivery to take the mutex of the commit's pending jobs", inMutex)
	second := note(6602)
	testwait.Receive(t, "the second delivery for the same commit to take that mutex while the first one's handshake is held", inMutex)
	testnats.RequireLockHeld(t, conn)
	select {
	case err := <-first:
		t.Fatalf("the first delivery's note answered %v while the handshake was held, want it waiting for its connection", err)
	default:
	}

	hold.Release()
	for _, noted := range []<-chan error{first, second} {
		if err := testwait.Receive(t, "a delivery's note to land once the handshake was let go", noted); err != nil {
			t.Fatalf("a delivery's note = %v, want it landed once the connection was back", err)
		}
	}
	requirePending(t, s, h, map[checkRunID]int{6601: 2, 6602: 2})
}

func TestANoteOfAPendingJobThatTheDropLostLandsOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		held func(h head) string
	}{
		{"a lost read", func(head) string { return ciLeaderRead }},
		{"a lost create that landed", func(h head) string { return ciWrites + pendingJobsKey(h.owner, h.repo, h.sha) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := head{"example-org", "example-repo", "67", "6767676767676767676767676767676767676767"}
			r := newRecoveryRig(t, false)
			held := r.hold.Hold(row.held(h))
			noted := make(chan error, 1)
			go func() {
				noted <- r.store.notePending(testwait.Context(t), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 6701, Attempt: 2})
			}()
			testwait.Receive(t, "the hold to withhold the reply of the note, "+row.name, held.Withheld())
			r.hold.Cut()
			testwait.Until(t, "nats.go to read the connection down through the cut", func() (string, bool) {
				return r.conn.Status().String(), !r.conn.IsConnected()
			})
			r.hold.Restore()
			if err := testwait.Receive(t, "the note to land once the connection was back", noted); err != nil {
				t.Fatalf("the note whose reply the drop lost = %v, want it landed once the connection was back", err)
			}
			requirePending(t, r.store, h, map[checkRunID]int{6701: 2})
		})
	}
}

func TestARecordMadeUnderACallersLockBacksOffForNoPendingJobsWhileItsConnectionIsDown(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "68", "6868686868686868686868686868686868686868"}
	r := newCILossRig(t)
	w := dispatchWriter(t, r.conn)
	_, steps, _ := onBackoffFake(w.store)
	armed := holdAfterCreate(r, w.store, ciLeaderRead)
	recorded := make(chan error, 1)
	go func() {
		_, err := w.RecordHeadRuns(bus.WithLockHeld(r.ctx), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha},
			HeadListing{Runs: []contracts.CIObservation{h.check("check-0", 801, "completed", "success", "2026-09-24T01:00:00Z")}})
		recorded <- err
		steps <- writeStep{returned: true}
	}()
	held := testwait.Receive(t, "the new record's create", armed)
	testwait.Receive(t, "the hold to withhold the new record's read of its commit's pending jobs", held.Withheld())
	r.hold.Cut()
	if step := testwait.Receive(t, "the write under its caller's lock to answer, or to arm a backoff", steps); !step.returned {
		t.Fatalf("the read of the pending jobs that the drop lost armed a backoff to %s under its caller's lock, want no wait", step.backoff)
	}
	requireLost(t, "the listing whose record landed just before the drop", <-recorded)
	if st := getState(t, r.store, h.owner, h.repo, h.number, h.sha); st.Checks["check-0"].Conclusion != "success" {
		t.Fatalf("the head's record is %+v, want check-0, which landed before the drop", st)
	}
}

func TestAReRunHeadWhoseRecordLostItsPendingJobsWithTheConnectionIsReadyAfterItsNextRead(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "69", "6969696969696969696969696969696969696969"}
	ciHead := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	const suite, job = "69001", 6901
	r := newCILossRig(t)
	if err := r.store.notePending(r.ctx, contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: job, Attempt: 2}); err != nil {
		t.Fatalf("note the re-run job before its commit has a record: %v", err)
	}
	locked := bus.WithLockHeld(r.ctx)
	workflowRuns := func(w *Writer, ended string) error {
		_, err := w.RecordWorkflowRuns(locked, ciHead, []contracts.SuiteEventObservation{{
			Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, SuiteID: suite, Event: "pull_request",
			Path: ".github/workflows/ci.yaml", RunID: "4866812969001", Attempt: 2, RunStartedAt: "2026-11-19T16:00:00Z", RunEndedAt: ended,
		}}, []string{suite})
		return err
	}
	first := dispatchWriter(t, r.conn)
	requireLost(t, "the write that made the record, whose read of the pending jobs the drop lost",
		r.loseArmed(t, ciLeaderRead, holdAfterCreate(r, first.store, ciLeaderRead), func() error { return workflowRuns(first, "") }))
	if st := getState(t, r.store, h.owner, h.repo, h.number, h.sha); len(st.SuiteFacts[suite].Attempts) == 0 || len(st.JobAttempts) != 0 {
		t.Fatalf("the head's record is %+v, want attempt 2 of its suite, which landed before the drop, and no job placed", st)
	}

	restarted := dispatchWriter(t, r.conn)
	if err := workflowRuns(restarted, "2026-11-19T16:06:00Z"); err != nil {
		t.Fatalf("the next read's workflow runs: %v", err)
	}
	if _, err := restarted.RecordHeadRuns(locked, ciHead, HeadListing{
		Runs:   []contracts.CIObservation{actionsRun(h, "build", job, suite, "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")},
		Suites: []contracts.CIObservation{completedSuite(h, suite, 1, "2026-11-19T16:06:00Z")},
	}); err != nil {
		t.Fatalf("the next read's check runs and suite: %v", err)
	}
	if st := getState(t, r.store, h.owner, h.repo, h.number, h.sha); st.JobAttempts[job] != 2 || !SettlementReady(st) {
		t.Fatalf("after the next read of the head its record places the jobs %v and is ready to settle: %t; want job %d in attempt 2 and a head that can be announced", st.JobAttempts, SettlementReady(st), job)
	}
}

func holdAfterCreate(r *ciLossRig, s *Store, prefix string) <-chan *testnats.HeldReplies {
	armed := make(chan *testnats.HeldReplies, 1)
	var once sync.Once
	s.testHooks.casHook = func(string) { once.Do(func() { armed <- r.hold.Hold(prefix) }) }
	return armed
}

func requirePending(t *testing.T, s *Store, h head, want map[checkRunID]int) {
	t.Helper()
	pending, err := s.readPending(context.Background(), h.owner, h.repo, h.sha)
	if err != nil {
		t.Fatalf("read the commit's pending jobs: %v", err)
	}
	if !maps.Equal(pending.Jobs, want) {
		t.Fatalf("the commit's pending jobs are %v, want %v", pending.Jobs, want)
	}
}
