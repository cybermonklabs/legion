package cistore

import (
	"sort"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

// A note never costs a head the settlements of its check runs. A job's attempt or a dropped run
// whose write would take the record past its bound is not written, as a commit status is not: the
// record stays as it was and is not marked Overflowed, one WARN line names the head and the note,
// and the note answers no error. Each kind of note is written onto a record its job attempts fill
// to the bound.
func TestANotePastTheRecordBoundGivesWay(t *testing.T) {
	const bigID = int64(1) << 40
	for _, tc := range []struct {
		name  string
		note  func(*Store, head) error
		noted func(State) bool
		label string
	}{
		{"a job's attempt", func(s *Store, h head) error {
			return s.NoteJobAttempt(t.Context(), contracts.JobAttempt{Owner: h.owner, Repo: h.repo, SHA: h.sha, JobID: bigID, Attempt: 2})
		}, func(st State) bool { _, ok := st.JobAttempts[bigID]; return ok }, "job 1099511627776 in attempt 2"},
		{"a dropped run of a pull request", func(s *Store, h head) error {
			return s.NoteDroppedRun(t.Context(), droppedRun(h, h.number, bigID))
		}, func(st State) bool { return len(st.DroppedRuns) > 0 }, "dropped run 1099511627776 of suite 9000"},
		{"a dropped run that names no pull request", func(s *Store, h head) error {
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
					st.JobAttempts = make(map[int64]int, n)
					for i := 1; i <= n; i++ {
						st.JobAttempts[int64(i)] = 1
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
			if err := tc.note(s, h); err != nil {
				t.Fatalf("a note past the bound answered %v, want no error", err)
			}
			after := getState(t, s, h.owner, h.repo, h.number, h.sha)
			if after.Overflowed || tc.noted(after) || len(after.JobAttempts) != n || len(after.Checks) != 1 {
				t.Fatalf("after a note past the bound the record is overflowed %v with %d job attempts, %d checks and dropped runs %v; want it as it was",
					after.Overflowed, len(after.JobAttempts), len(after.Checks), after.DroppedRuns)
			}
			assertWarning(t, &logs, "ci record refused a note past its bound", h, map[string]any{"note": tc.label})
		})
	}
}

// droppedRun is a GitHub Actions run of suite 9000 at h, numbered number ("" for none), with id.
func droppedRun(h head, number string, id int64) contracts.CIObservation {
	return contracts.CIObservation{Owner: h.owner, Repo: h.repo, Number: number, SHA: h.sha, AppID: contracts.GithubActionsAppID,
		CheckName: "tester", CheckRunID: uint64(id), SuiteID: "9000", Status: "completed", Conclusion: "success"}
}
