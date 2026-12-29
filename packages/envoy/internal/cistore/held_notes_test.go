package cistore

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestANotePastTheRecordBoundGivesWay(t *testing.T) {
	t.Parallel()
	const bigID = 1 << 40
	for _, tc := range []struct {
		name  string
		note  func(*Store, head) (Decision, error)
		noted func(State) bool
		label string
	}{
		{"a job's attempt", func(s *Store, h head) (Decision, error) {
			return s.NoteJobAttempt(t.Context(), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: bigID, Attempt: 2})
		}, func(st State) bool { _, ok := st.JobAttempts[bigID]; return ok }, "job 1099511627776 in attempt 2"},
		{"a dropped run of a pull request", func(s *Store, h head) (Decision, error) {
			return s.NoteDroppedRun(t.Context(), droppedRun(h, h.number, bigID))
		}, func(st State) bool { return len(st.DroppedRuns) > 0 }, "dropped run 1099511627776 of suite 9000"},
		{"a dropped run that names no pull request", func(s *Store, h head) (Decision, error) {
			return s.NoteDroppedRun(t.Context(), droppedRun(h, "", bigID))
		}, func(st State) bool { return len(st.DroppedRuns) > 0 }, "dropped run 1099511627776 of suite 9000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			var logs logtest.Buffer
			s.logger = logging.NewWithWriter("test", &logs)
			h := head{"acme", "widgets", "77", "b0a2d000000000000000000000000000000000b0"}
			if err := recordBigCheck(s, h, 0); err != nil {
				t.Fatalf("record check 0: %v", err)
			}
			fill := func(n int) func(*State) {
				return func(st *State) {
					st.JobAttempts = make(map[checkRunID]int, n)
					for i := 1; i <= n; i++ {
						st.JobAttempts[checkRunID(i)] = 1
					}
				}
			}
			n := sort.Search(1<<16, func(n int) bool { return sizeWith(t, s, h, fill(n+1)) > maxRecordBytes })
			if n == 1<<16 {
				t.Fatalf("%d job attempts fit the record's %d-byte bound; the test needs it past", n, maxRecordBytes)
			}
			if _, err := s.update(t.Context(), h.owner, h.repo, h.number, h.sha, "", func(st *State) bool {
				fill(n)(st)
				return true
			}); err != nil {
				t.Fatalf("fill the record with %d job attempts: %v", n, err)
			}
			awaitRowAtStored(t, s, h)
			before := getState(t, s, h.owner, h.repo, h.number, h.sha)
			if before.Overflowed || len(before.JobAttempts) != n {
				t.Fatalf("the filled record is overflowed %v with %d job attempts, want not overflowed with %d", before.Overflowed, len(before.JobAttempts), n)
			}
			if decision, err := tc.note(s, h); err != nil || decision != "" {
				t.Fatalf("a note past the bound answered %q, %v, want no contribution and no error", decision, err)
			}
			after := getState(t, s, h.owner, h.repo, h.number, h.sha)
			if after.Overflowed || tc.noted(after) || len(after.JobAttempts) != n || len(after.Checks) != 1 {
				t.Fatalf("after a note past the bound the record is overflowed %v with %d job attempts, %d checks and dropped runs %v; want it as it was",
					after.Overflowed, len(after.JobAttempts), len(after.Checks), after.DroppedRuns)
			}
			assertWarning(t, &logs, "ci record refused a note past its bound", h, map[string]any{"note": tc.label})
			other := head{h.owner, h.repo, "78", h.sha}
			putRecord(t, s, other, func(*State) {})
			if decision, err := tc.note(s, other); err != nil || decision != DecisionTransition {
				t.Fatalf("a writable head beside the bounded head answered %q, %v, want its completed change", decision, err)
			}
			if after := getState(t, s, other.owner, other.repo, other.number, other.sha); !tc.noted(after) {
				t.Fatalf("the bounded head stopped a later writable head's note: %+v", after)
			}
		})
	}
}

func droppedRun(h head, number string, id uint64) contracts.CIObservation {
	return contracts.CIObservation{Owner: h.owner, Repo: h.repo, Number: number, SHA: h.sha, AppID: contracts.GithubActionsAppID,
		CheckName: "tester", CheckRunID: id, SuiteID: "9000", Status: "completed", Conclusion: "success"}
}

func TestHeadNotesReportChangesRepeatsAndSkippedInputs(t *testing.T) {
	for _, tc := range []struct {
		name string
		note func(*Store, head) (Decision, error)
		held func(State) bool
	}{
		{"job attempt", func(s *Store, h head) (Decision, error) {
			return s.NoteJobAttempt(t.Context(), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 500, Attempt: 2})
		}, func(st State) bool { return st.JobAttempts[500] == 2 }},
		{"attributed dropped run", func(s *Store, h head) (Decision, error) {
			return s.NoteDroppedRun(t.Context(), droppedRun(h, h.number, 500))
		}, func(st State) bool { return len(st.DroppedRuns["9000"]) == 1 }},
		{"held dropped run", func(s *Store, h head) (Decision, error) {
			return s.NoteDroppedRun(t.Context(), droppedRun(h, "", 500))
		}, func(st State) bool { return len(st.DroppedRuns["9000"]) == 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			h := head{"acme", "widgets", "7", heldCommit}
			putRecord(t, s, h, func(*State) {})
			if decision, err := tc.note(s, h); err != nil || decision != DecisionTransition {
				t.Fatalf("new head note answered %q, %v, want transition", decision, err)
			}
			written := getRecord(t, s, h.key())
			if !tc.held(written.state) || written.state.Webhook {
				t.Fatalf("head note lost its facts or marked the head: %+v", written.state)
			}
			if decision, err := tc.note(s, h); err != nil || decision != DecisionRepeat {
				t.Fatalf("identical head note answered %q, %v, want repeat", decision, err)
			}
			if repeated := getRecord(t, s, h.key()); repeated.revision != written.revision {
				t.Fatalf("identical head note wrote revision %d after %d", repeated.revision, written.revision)
			}
		})
	}
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	for _, job := range []contracts.JobAttempt{
		{Owner: "acme", Repo: "widgets", SHA: heldCommit, JobID: 0, Attempt: 2},
		{Owner: "acme", Repo: "widgets", SHA: heldCommit, JobID: 500, Attempt: 1},
	} {
		if decision, err := s.NoteJobAttempt(t.Context(), job); err != nil || decision != "" {
			t.Fatalf("invalid job %+v answered %q, %v, want no contribution", job, decision, err)
		}
	}
	for _, run := range []contracts.CIObservation{
		{Owner: "acme", Repo: "widgets", SHA: heldCommit, SuiteID: "9000", AppID: contracts.GithubActionsAppID},
		{Owner: "acme", Repo: "widgets", SHA: heldCommit, CheckRunID: 500, AppID: contracts.GithubActionsAppID},
		{Owner: "acme", Repo: "widgets", SHA: heldCommit, CheckRunID: 500, SuiteID: "9000", AppID: "other"},
		droppedRun(head{"acme", "widgets", "7", heldCommit}, "", 500),
	} {
		if decision, err := s.NoteDroppedRun(t.Context(), run); err != nil || decision != "" {
			t.Fatalf("invalid or unheld dropped run %+v answered %q, %v, want no contribution", run, decision, err)
		}
	}
	if keys := bucketKeys(t, s); len(keys) != 0 {
		t.Fatalf("invalid or unheld notes made records: %v", keys)
	}
}

func TestHeadNotesKeepOnlyCompletedContributionsBeforeAnError(t *testing.T) {
	for _, kind := range []string{"job attempt", "dropped run"} {
		for _, repeated := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/repeated=%t", kind, repeated), func(t *testing.T) {
				conn, cleanup := connectNATS(t)
				defer cleanup()
				s, kv := wrapStore(t, conn, 0)
				first := head{"acme", "widgets", "7", heldCommit}
				second := head{"acme", "widgets", "8", heldCommit}
				for _, h := range []head{first, second} {
					putRecord(t, s, h, func(st *State) {
						if h != first || !repeated {
							return
						}
						if kind == "job attempt" {
							st.JobAttempts = map[checkRunID]int{500: 2}
						} else {
							st.DroppedRuns = map[string][]checkRunID{"9000": {500}}
						}
					})
				}
				beforeSecond := getRecord(t, s, second.key())
				injected := natsgo.ErrAuthorization
				failAt := 2
				if repeated {
					failAt = 1
				}
				kv.onWrite(func(call int) error {
					if call == failAt {
						return injected
					}
					return nil
				})
				var decision Decision
				var err error
				if kind == "job attempt" {
					decision, err = s.NoteJobAttempt(t.Context(), contracts.JobAttempt{Owner: first.owner, Repo: first.repo, SHA: first.sha, JobID: 500, Attempt: 2})
				} else {
					decision, err = s.NoteDroppedRun(t.Context(), droppedRun(first, "", 500))
				}
				want := DecisionTransition
				if repeated {
					want = DecisionRepeat
				}
				if !errors.Is(err, injected) || decision != want {
					t.Fatalf("partial note answered %q, %v, want completed %q beside %v", decision, err, want, injected)
				}
				st := getRecord(t, s, first.key()).state
				if kind == "job attempt" && st.JobAttempts[500] != 2 || kind == "dropped run" && len(st.DroppedRuns["9000"]) != 1 {
					t.Fatalf("the completed head lost its note: %+v", st)
				}
				if after := getRecord(t, s, second.key()); after.revision != beforeSecond.revision {
					t.Fatalf("the failed head was written: revision %d -> %d", beforeSecond.revision, after.revision)
				}
			})
		}
	}
}

func TestAnOverflowedBatchClearsRepeatedStatusAndNoteDecisions(t *testing.T) {
	for _, kind := range []string{"status", "job attempt", "dropped run"} {
		t.Run(kind, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s, kv := wrapStore(t, conn, 0)
			h := head{"acme", "widgets", "7", heldCommit}
			status := heldStatus(h.owner, h.repo, h.sha, "success", "2026-12-17T03:10:00Z")
			putRecord(t, s, h, func(st *State) {
				st.Webhook = true
				switch kind {
				case "status":
					st.Statuses = map[string]Status{status.Context: {ID: status.ID, Context: status.Context, State: status.State, CreatedAt: status.CreatedAt, URL: status.URL, Description: status.Description}}
				case "job attempt":
					st.JobAttempts = map[checkRunID]int{500: 2}
				case "dropped run":
					st.DroppedRuns = map[string][]checkRunID{"9000": {500}}
				}
			})
			entered, release := kv.holdNextWrite()
			var releaseOnce sync.Once
			releaseWrite := func() { releaseOnce.Do(release) }
			t.Cleanup(releaseWrite)
			lead := make(chan error, 1)
			go func() {
				_, err := s.Record(t.Context(), h.check("deploy", 9101, "completed", "success", "2026-12-17T03:00:00Z"))
				lead <- err
			}()
			testwait.Receive(t, "the leading write to be held", entered)
			type answer struct {
				decision Decision
				err      error
			}
			noted := make(chan answer, 1)
			go func() {
				var decision Decision
				var err error
				switch kind {
				case "status":
					var records []HeldRecord
					records, err = s.RecordStatusHeld(t.Context(), status)
					if len(records) != 0 {
						decision = records[0].Decision
					}
				case "job attempt":
					decision, err = s.NoteJobAttempt(t.Context(), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 500, Attempt: 2})
				case "dropped run":
					decision, err = s.NoteDroppedRun(t.Context(), droppedRun(h, "", 500))
				}
				noted <- answer{decision, err}
			}()
			waitQueued(t, s, kv, h.key(), 1)
			overflow := make(chan answer, 1)
			go func() {
				decision, err := s.RecordSuiteEvent(t.Context(), contracts.SuiteEventObservation{
					Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
					SuiteID: "oversize", Event: strings.Repeat("x", maxRecordBytes),
				})
				overflow <- answer{decision, err}
			}()
			waitQueued(t, s, kv, h.key(), 2)
			releaseWrite()
			if err := testwait.Receive(t, "the leading write to return", lead); err != nil {
				t.Fatal(err)
			}
			if got := testwait.Receive(t, "the repeated operation to return", noted); got.err != nil || got.decision != "" {
				t.Fatalf("operation skipped by the refused batch answered %q, %v, want no contribution", got.decision, got.err)
			}
			if got := testwait.Receive(t, "the oversized suite operation to return", overflow); !errors.Is(got.err, bus.ErrTooLarge) || got.decision != "" {
				t.Fatalf("oversized suite answered %q, %v, want no contribution and ErrTooLarge", got.decision, got.err)
			}
			st := getRecord(t, s, h.key()).state
			if !st.Overflowed || len(st.SuiteFacts) != 0 {
				t.Fatalf("refused batch changed its prior overflow behavior: %+v", st)
			}
		})
	}
}

func TestHeadNoteAggregationKeepsAChangeInEitherHeadOrder(t *testing.T) {
	for _, kind := range []string{"job attempt", "dropped run"} {
		for _, changedNumber := range []string{"7", "8"} {
			t.Run(kind+"/changed="+changedNumber, func(t *testing.T) {
				conn, cleanup := connectNATS(t)
				defer cleanup()
				s := openStore(t, conn)
				for _, number := range []string{"7", "8"} {
					h := head{"acme", "widgets", number, heldCommit}
					putRecord(t, s, h, func(st *State) {
						if number == changedNumber {
							return
						}
						if kind == "job attempt" {
							st.JobAttempts = map[checkRunID]int{500: 2}
						} else {
							st.DroppedRuns = map[string][]checkRunID{"9000": {500}}
						}
					})
				}
				var decision Decision
				var err error
				if kind == "job attempt" {
					decision, err = s.NoteJobAttempt(t.Context(), contracts.JobAttempt{Owner: "acme", Repo: "widgets", SHA: heldCommit, JobID: 500, Attempt: 2})
				} else {
					decision, err = s.NoteDroppedRun(t.Context(), droppedRun(head{"acme", "widgets", "7", heldCommit}, "", 500))
				}
				if err != nil || decision != DecisionTransition {
					t.Fatalf("mixed changed/repeated heads answered %q, %v, want the completed change", decision, err)
				}
			})
		}
	}
}

func TestAttributedDroppedNoteDecisionComesFromTheAcceptedRetry(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	other := openStore(t, conn)
	h := head{"acme", "widgets", "7", heldCommit}
	putRecord(t, s, h, func(*State) {})
	observation := droppedRun(h, h.number, 500)
	calls := 0
	s.casHook = func(key string) {
		if key != h.key() {
			return
		}
		calls++
		if calls == 1 {
			if decision, err := other.NoteDroppedRun(t.Context(), observation); err != nil || decision != DecisionTransition {
				t.Fatalf("concurrent dropped-run note answered %q, %v, want a head change", decision, err)
			}
		}
	}
	decision, err := s.NoteDroppedRun(t.Context(), observation)
	if err != nil || decision != DecisionRepeat || calls != 1 {
		t.Fatalf("retried dropped-run note answered %q, %v after %d CAS attempts, want the accepted repeat", decision, err, calls)
	}
	if st := getRecord(t, s, h.key()).state; len(st.DroppedRuns["9000"]) != 1 || st.Webhook {
		t.Fatalf("retried dropped-run note changed its persistence or webhook mark: %+v", st)
	}
}
