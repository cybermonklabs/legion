//go:build testhooks

package cistore

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestRecordHeldOmitsARecordDeletedBeforeItsRetry(t *testing.T) {
	for _, kind := range []string{"check run", "suite facts", "status", "job attempt", "dropped run"} {
		for _, recreate := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/recreate=%t", kind, recreate), func(t *testing.T) {
				conn, cleanup := connectNATS(t)
				defer cleanup()
				s := openStore(t, conn)
				h := head{"acme", "widgets", "7", heldCommit}
				run := heldRun(h.owner, h.repo, h.sha)
				run.SuiteID = "9021"
				status := heldStatus(h.owner, h.repo, h.sha, "success", "2026-12-17T03:10:00Z")
				facts := contracts.SuiteEventObservation{Owner: h.owner, Repo: h.repo, SHA: h.sha, SuiteID: "9021", Event: "pull_request", Attempt: 2}
				putRecord(t, s, h, func(st *State) {
					if kind == "check run" {
						st.Checks[run.CheckName] = Check{
							Name: run.CheckName, CheckRunID: checkRunID(run.CheckRunID), URL: run.URL,
							Status: run.Status, Conclusion: run.Conclusion, ObservedAt: run.ObservedAt,
						}
					}
					if !recreate {
						return
					}
					switch kind {
					case "suite facts":
						st.SuiteFacts = map[string]SuiteFacts{"9021": {Event: "pull_request", Attempts: []Attempt{{Number: 2}}}}
					case "status":
						st.Statuses = map[string]Status{status.Context: {
							ID: status.ID, Context: status.Context, State: status.State, CreatedAt: status.CreatedAt,
							URL: status.URL, Description: status.Description,
						}}
					case "job attempt":
						st.JobAttempts = map[checkRunID]int{500: 2}
					case "dropped run":
						st.DroppedRuns = map[string][]checkRunID{"9000": {500}}
					}
				})
				record := func() ([]HeldRecord, error) {
					switch kind {
					case "check run":
						return s.RecordHeld(t.Context(), run)
					case "suite facts":
						return s.RecordSuiteEventHeld(t.Context(), facts)
					case "status":
						return s.RecordStatusHeld(t.Context(), status)
					}
					var decision Decision
					var err error
					if kind == "job attempt" {
						decision, err = s.NoteJobAttempt(t.Context(), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: 500, Attempt: 2})
					} else {
						decision, err = s.NoteDroppedRun(t.Context(), droppedRun(h, "", 500))
					}
					if decision == "" {
						return nil, err
					}
					return []HeldRecord{{Decision: decision}}, err
				}
				ctx := testnats.Context(t)
				entered, release := make(chan struct{}), make(chan struct{})
				var releaseOnce sync.Once
				releaseLead := func() { releaseOnce.Do(func() { close(release) }) }
				t.Cleanup(releaseLead)
				calls, deleteAt := 0, 1
				if recreate {
					deleteAt = 2
				}
				var deleteErr error
				s.testHooks.casHook = func(key string) {
					if key != h.key() {
						return
					}
					calls++
					if recreate && calls == 1 {
						close(entered)
						<-release
					}
					if calls == deleteAt {
						deleteErr = s.watcher.KV().WatchHandle().Delete(ctx, key)
					}
				}
				lead, other := make(chan error, 1), make(chan error, 1)
				if recreate {
					go func() {
						_, err := s.Record(t.Context(), h.check("deploy", 9101, "completed", "success", "2026-12-17T03:00:00Z"))
						lead <- err
					}()
					testwait.Receive(t, "the leading write to reach its compare-and-swap", entered)
				}
				type answer struct {
					records []HeldRecord
					err     error
				}
				held := make(chan answer, 1)
				go func() {
					records, err := record()
					held <- answer{records, err}
				}()
				if recreate {
					testwait.Eventually(t, "the held write to queue behind the leading write", func() bool { return queued(s, h.key()) == 1 })
					go func() {
						_, err := s.Record(t.Context(), h.check("e2e", 9102, "completed", "success", "2026-12-17T03:00:00Z"))
						other <- err
					}()
					testwait.Eventually(t, "the other mutation to join the held write's batch", func() bool { return queued(s, h.key()) == 2 })
					releaseLead()
					if err := testwait.Receive(t, "the leading write to return", lead); err != nil {
						t.Fatalf("the leading write failed: %v", err)
					}
					if err := testwait.Receive(t, "the recreating mutation to return", other); err != nil {
						t.Fatalf("the recreating mutation failed: %v", err)
					}
				}
				got := testwait.Receive(t, "the held write to return", held)
				if calls < deleteAt || deleteErr != nil {
					t.Fatalf("deleting the record before compare-and-swap %d: %d attempts, %v", deleteAt, calls, deleteErr)
				}
				if got.err != nil || len(got.records) != 0 {
					t.Fatalf("held operation after deletion answered %+v, %v, want no contribution", got.records, got.err)
				}
				if !recreate {
					if entry, err := s.watcher.KV().WatchHandle().Get(ctx, h.key()); !errors.Is(err, jetstream.ErrKeyNotFound) {
						t.Fatalf("the deleted record is %+v, %v, want it still missing", entry, err)
					}
					return
				}
				st := getRecord(t, s, h.key()).state
				if check := st.Checks["e2e"]; len(st.Checks) != 1 || check.CheckRunID != 9102 {
					t.Fatalf("the recreated record holds %+v, want only unrelated e2e run 9102", st.Checks)
				}
				if len(st.Runs) != 0 || len(st.SuiteFacts) != 0 || len(st.Statuses) != 0 || len(st.JobAttempts) != 0 || len(st.DroppedRuns) != 0 {
					t.Fatalf("the recreated record holds skipped facts: %+v", st)
				}
			})
		}
	}
}

func TestHeldSuiteAndStatusKeepOnlyCompletedRecordsBeforeAnError(t *testing.T) {
	for _, kind := range []string{"suite facts", "status"} {
		t.Run(kind, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s, kv := wrapStore(t, conn, 0)
			first := head{"acme", "widgets", "7", heldCommit}
			second := head{"acme", "widgets", "8", heldCommit}
			for _, h := range []head{first, second} {
				putRecord(t, s, h, func(*State) {})
			}
			before := getRecord(t, s, second.key())
			kv.onWrite(func(call int) error {
				if call == 2 {
					return natsgo.ErrAuthorization
				}
				return nil
			})
			var records []HeldRecord
			var err error
			if kind == "status" {
				records, err = s.RecordStatusHeld(t.Context(), heldStatus(first.owner, first.repo, first.sha, "success", "2026-12-17T03:10:00Z"))
			} else {
				records, err = s.RecordSuiteEventHeld(t.Context(), contracts.SuiteEventObservation{Owner: first.owner, Repo: first.repo, SHA: first.sha, SuiteID: "9021", Event: "pull_request", Attempt: 2})
			}
			want := []HeldRecord{{CIHead: contracts.CIHead{Owner: first.owner, Repo: first.repo, Number: first.number, SHA: first.sha}, Decision: DecisionNew, Changed: true}}
			if !errors.Is(err, natsgo.ErrAuthorization) || !slices.Equal(records, want) {
				t.Fatalf("%s answered %+v, %v, want completed first record %+v beside injected error", kind, records, err, want)
			}
			if after := getRecord(t, s, second.key()); after.revision != before.revision {
				t.Fatalf("%s changed its failed head: revision %d -> %d", kind, before.revision, after.revision)
			}
		})
	}
}
