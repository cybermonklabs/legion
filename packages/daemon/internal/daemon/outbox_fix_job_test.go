package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The CI job a fix starts for, as the fix's job read (record.FixJobRead) asks Dispatch for it.
const (
	fixJobHead    = "c0de000000000000000000000000000000000001"
	fixJobAnother = "c0de000000000000000000000000000000000002"
	fixJobOldest  = "c0de000000000000000000000000000000000003"
	fixJobPage    = "https://github.com/o/r/actions/runs/7/job/9"
)

// fixJobReadOf is the read of fix 1 of task default at run 1, of check k-ci at fixJobHead.
func fixJobReadOf(check string) record.FixJobRead {
	return record.FixJobRead{Generation: 1, Task: "default", Fix: 1, Check: check, Head: fixJobHead}
}

// resultsAnswer is Dispatch's answer to GET /api/v1/issues/{key}/results for stepIssue: the check
// k-ci, which CI proves, with its two results of role ci, newest first, the newer at newer with the
// page of its run as its observed text's last https:// line, and the older at fixJobOldest with a
// page of its own; beside it the check k-unit, whose result at fixJobHead names another page.
func resultsAnswer(t *testing.T, newer string) string {
	t.Helper()
	result := func(id, commit, observed string, at time.Time) map[string]any {
		return map[string]any{"id": id, "role": "ci", "verdict": "fail", "commit_sha": commit, "observed": observed,
			"created_at": at, "actor": map[string]string{"kind": "github_app", "id": "legion-ci"}, "session": ""}
	}
	at := time.Date(2026, 11, 23, 15, 0, 0, 0, time.UTC)
	answer := map[string]any{"issue": stepIssue, "verification_artifact_id": "a-verification", "checks": []any{
		map[string]any{"block_id": "k-unit", "ci_check": "unit", "ci": map[string]any{"run": "unit", "state": "fail", "case": "failure"},
			"results": []any{result("ci-run:3", fixJobHead, "failure\nhttps://github.com/o/r/actions/runs/7/job/3", at)}},
		map[string]any{"block_id": "k-ci", "ci_check": "daemon-go", "ci": map[string]any{"run": "daemon-go (race)", "state": "fail", "case": "failure"},
			"results": []any{
				result("ci-run:9", newer, "failure\nThe race step failed\nhttps://docs.example/flakes\n2 tests failed\n"+fixJobPage, at),
				result("ci-run:5", fixJobOldest, "failure\nhttps://github.com/o/r/actions/runs/4/job/5", at.Add(-time.Hour)),
			}},
	}}
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// fixJobRig is one fix's job read of stepIssue (record.FixJobRead), drained by hand (RunOnce) on
// a clock the test holds, against a stand-in of Dispatch's results route reached through the
// daemon's real client, with each fact the row applies kept.
type fixJobRig struct {
	t      *testing.T
	pool   *store.Pool
	runner *outbox
	clock  *heldClock
	facts  *outboxFactHandler
	logs   *syncBuffer
	mu     sync.Mutex
	reads  int
}

// newFixJobRig queues read, first due now, against a Dispatch that answers its results read
// numbered n, from 0, with answer(n): the status and the body.
func newFixJobRig(t *testing.T, read record.FixJobRead, answer func(n int) (int, string)) *fixJobRig {
	t.Helper()
	rig := &fixJobRig{t: t, pool: isolatedOutboxPool(t), clock: microClock(), facts: &outboxFactHandler{}, logs: &syncBuffer{}}
	results := "/api/v1/issues/" + stepIssue + "/results"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != results {
			t.Errorf("Dispatch was asked %s %s, want GET %s alone", req.Method, req.URL.Path, results)
			http.Error(w, "no route", http.StatusNotFound)
			return
		}
		rig.mu.Lock()
		n := rig.reads
		rig.reads++
		rig.mu.Unlock()
		status, body := answer(n)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	rig.runner = &outbox{pool: rig.pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: dispatch.New(server.URL, dispatch.BearerTransport("agent-token", nil)),
		handlers: []intake.Handler{rig.facts}, log: slog.New(slog.NewJSONHandler(rig.logs, nil)), now: rig.clock.Now}
	row := mustOutboxRow(t, stepIssue, read, rig.clock.Now())
	row.CreatedAt = rig.clock.Now()
	enqueueOutbox(t, rig.pool, record.NewStore(), row)
	return rig
}

// drain runs every row due now.
func (r *fixJobRig) drain() {
	r.t.Helper()
	if err := r.runner.RunOnce(context.Background()); err != nil {
		r.t.Fatalf("drain the outbox: %v", err)
	}
}

func (r *fixJobRig) readsMade() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads
}

// applied is each fix job read the row applied.
func (r *fixJobRig) applied() []intake.FixJobRead {
	var reads []intake.FixJobRead
	for _, fact := range r.facts.facts() {
		if read, ok := fact.(intake.FixJobRead); ok {
			reads = append(reads, read)
		}
	}
	return reads
}

// One read of Dispatch's results gives the fix its job: the name of the check run the check's CI
// job makes, and the page of the newest result of role ci at the fix's head, the last line of its
// observed text that starts with https://. The read takes neither from another check, nor from a
// result at another commit. The control is a newest result at another commit, beside an older one
// at another commit still: the read answers the name and no page, where a read that took the
// newest result whatever its commit would answer a page. A check Dispatch does not list answers
// neither. Each starts the fix: the row applies the read once and ends.
func TestTheFixJobReadTakesTheNameAndTheAddress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		check string
		newer string
		want  intake.FixJobRead
	}{
		{name: "the newer result at the head", check: "k-ci", newer: fixJobHead,
			want: intake.FixJobRead{Key: stepIssue, Generation: 1, Task: "default", Fix: 1, Name: "daemon-go (race)", URL: fixJobPage}},
		{name: "control: the newest result at another commit", check: "k-ci", newer: fixJobAnother,
			want: intake.FixJobRead{Key: stepIssue, Generation: 1, Task: "default", Fix: 1, Name: "daemon-go (race)"}},
		{name: "a check Dispatch does not list", check: "k-gone", newer: fixJobHead,
			want: intake.FixJobRead{Key: stepIssue, Generation: 1, Task: "default", Fix: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := resultsAnswer(t, tc.newer)
			rig := newFixJobRig(t, fixJobReadOf(tc.check), func(int) (int, string) { return http.StatusOK, body })
			rig.drain()
			if reads := rig.readsMade(); reads != 1 {
				t.Fatalf("Dispatch's results were read %d times, want once", reads)
			}
			if got := rig.applied(); len(got) != 1 || !reflect.DeepEqual(got[0], tc.want) {
				t.Fatalf("the row applied %+v, want the one read %+v", got, tc.want)
			}
			if left := outboxRowsOf(t, rig.pool, stepIssue); left != 0 {
				t.Fatalf("rows left after the read applied = %d, want none", left)
			}
			if errored := loggedLines(t, rig.logs.String(), `"level":"ERROR"`); len(errored) != 0 {
				t.Fatalf("logged %d ERROR lines for a read Dispatch answered: %s", len(errored), rig.logs.String())
			}
		})
	}
}

// A read Dispatch does not answer is made again on the row's backoff, and applies nothing while
// the row is younger than fixJobReadBound: the fix waits for its job. The first read that fails at
// or after that bound from the row's first try starts the fix without its job: the row applies the
// read with the failure's text and no name and no page, and ends. The control is a Dispatch that
// answers after two failures, well inside the bound: the fix starts with its job, and the failures
// leave no trace on the fact.
func TestAFixJobReadThatNeverAnswersStartsTheFixAfterItsBound(t *testing.T) {
	t.Parallel()
	const unavailable = `{"code":"DATABASE_UNAVAILABLE","error":"database unavailable"}`

	t.Run("a Dispatch that never answers", func(t *testing.T) {
		t.Parallel()
		rig := newFixJobRig(t, fixJobReadOf("k-ci"), func(int) (int, string) { return http.StatusServiceUnavailable, unavailable })
		first := rig.clock.Now()
		for attempt := 0; ; attempt++ {
			waited := rig.clock.Now().Sub(first)
			rig.drain()
			if reads := rig.readsMade(); reads != attempt+1 {
				t.Fatalf("after attempt %d, %s after the first try, Dispatch was read %d times, want one read an attempt",
					attempt+1, waited, reads)
			}
			applied := rig.applied()
			if waited < fixJobReadBound {
				if len(applied) != 0 {
					t.Fatalf("attempt %d, %s after the first try and inside the bound of %s, applied %+v, want nothing: the fix waits for its job",
						attempt+1, waited, fixJobReadBound, applied)
				}
				if left := outboxRowsOf(t, rig.pool, stepIssue); left != 1 {
					t.Fatalf("rows left after attempt %d = %d, want the read kept for its retry", attempt+1, left)
				}
				rig.clock.advance(fault.Backoff(attempt))
				continue
			}
			if len(applied) != 1 {
				t.Fatalf("attempt %d, %s after the first try, past the bound of %s, applied %+v, want the one read that starts the fix",
					attempt+1, waited, fixJobReadBound, applied)
			}
			got := applied[0]
			if got.Key != stepIssue || got.Generation != 1 || got.Task != "default" || got.Fix != 1 || got.Name != "" || got.URL != "" {
				t.Fatalf("the read applied = %+v, want fix 1 of task default of %s at run 1 with no name and no page", got, stepIssue)
			}
			if !strings.Contains(got.ReadFailed, "DATABASE_UNAVAILABLE: database unavailable") {
				t.Fatalf("the read's failure = %q, want the text of Dispatch's last answer, DATABASE_UNAVAILABLE: database unavailable", got.ReadFailed)
			}
			if left := outboxRowsOf(t, rig.pool, stepIssue); left != 0 {
				t.Fatalf("rows left after the read applied = %d, want none", left)
			}
			return
		}
	})

	t.Run("control: a Dispatch that answers inside the bound", func(t *testing.T) {
		t.Parallel()
		body := resultsAnswer(t, fixJobHead)
		rig := newFixJobRig(t, fixJobReadOf("k-ci"), func(n int) (int, string) {
			if n < 2 {
				return http.StatusServiceUnavailable, unavailable
			}
			return http.StatusOK, body
		})
		for attempt := range 3 {
			rig.drain()
			rig.clock.advance(fault.Backoff(attempt))
		}
		want := intake.FixJobRead{Key: stepIssue, Generation: 1, Task: "default", Fix: 1, Name: "daemon-go (race)", URL: fixJobPage}
		if got := rig.applied(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
			t.Fatalf("the row applied %+v after two failed reads and one answered, want the one read %+v", got, want)
		}
		if reads := rig.readsMade(); reads != 3 {
			t.Fatalf("Dispatch's results were read %d times, want three", reads)
		}
		if left := outboxRowsOf(t, rig.pool, stepIssue); left != 0 {
			t.Fatalf("rows left after the read applied = %d, want none", left)
		}
	})
}
