//go:build twobuild

// The write path of a roll: this tree and the previous build write one database at once, as a
// rolling release runs them (twobuild_harness_test.go holds the harness both builds start with).

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The application name each build's processes connect under. pgx takes PGAPPNAME where the URL
// names none, so the row can tell those processes' backends from its own and wait for every one of
// them to end before it reads the database's deadlock count, which a backend flushes as it ends.
const (
	rollPreviousApplication = "twobuild roll previous"
	rollCurrentApplication  = "twobuild roll current"
)

// rollWorkerPath is the test hook that answers this tree's task progress worker state.
const rollWorkerPath = "/api/v1/issues/_test/task-progress-worker"

// rollFixtureMarkdown is the version the fixture hook stores with no count: one done task of three.
const rollFixtureMarkdown = "- [x] rollfixturedone\n- [ ] rollfixtureopen\n- [ ] rollfixturelater\n"

// Each build's processes create issues and then, beside the other build, append task items to
// their own issues' specs, rename the other build's issues and comment on them, while this tree's
// fixture hook stores a version of one more issue with no count, as a writer that records none
// would. Then:
//   - every write answers its success status (a transaction Postgres ends with 40P01 answers 500),
//     and while the builds write beside each other, a write of each is in flight at one moment;
//   - no commit owed an issue its count but the fixture's version: an audit trigger the row adds to
//     task_progress_owed keeps each owed row, also one the task progress loop deletes at once, so
//     a version of either build that owed its issue is named here;
//   - the fixture's version is counted, and this tree's loop then ends a round with no drift; beside
//     a build whose task progress runs at its boot alone, only this tree's loop can count it;
//   - every item the previous build wrote reaches search_items, and the queue holds none of them;
//   - once the previous build's process has exited, a comment this tree writes alone reaches
//     search_items too, which only this tree's worker can do, on the pass the comment's commit wakes;
//   - Postgres detected no deadlock in the database (pg_stat_database), read once every backend of
//     both processes has ended, and neither process logged one.
//
// The same pairing runs this tree on both sides, and every claim holds there too.
//
// Control: atOnce running each build's jobs to their end before it releases the other build's; the
// row fails, naming when each build's writes ran (requireOverlap).
//
// Control: configureWakes leaving the search items worker's wake nil (`var searchItemsEventsWake
// <-chan struct{}` in startup_wakes.go): this tree's worker drains its queue at its boot pass alone,
// and the row fails 30 s before the test binary's deadline, waiting for the comment this tree wrote
// once the previous build's process had exited, which the queue still holds.
func TestBothBuildsWriteOneDatabaseAtOnce(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	database := builds.database
	own := rollOwnApplications(t, database)
	rollAuditOwedRows(t, database)
	dispatchSlots.reserve(t, 2)
	deadlocksBefore := rollDeadlocks(t, database)
	previous := builds.startPrevious(t, map[string]string{"PGAPPNAME": rollPreviousApplication})
	current := builds.startCurrent(t, map[string]string{"PGAPPNAME": rollCurrentApplication})
	if served := defectsServerCommit(t, previous); served != builds.build.commit {
		t.Fatalf("the %s answers /healthz commit %q, want %s, the commit its directory names", builds.previousName(), served, builds.build.commit)
	}
	t.Logf("previous build commit=%s dir=%s; current build /healthz commit=%q", builds.build.commit, builds.build.dir, defectsServerCommit(t, current))
	testwait.Until(t, "the current build's task progress boot round to end", func() (docs.TaskProgressWorkerState, bool) {
		state := rollWorker(t, current)
		return state, state.BootDone
	})

	project := uniqueProjectKey(t, "RL")
	previous.createProject(t, project, "Two builds at once")
	fixtureKey, fixtureDocument := previous.createIssueIn(t, project, "The uncounted fixture", "- [ ] rollfixture0\n")

	const perBuild, rounds = 3, 3
	var writers []*rollWriter
	for _, side := range []struct {
		build   string
		process *dispatchProcess
	}{{"previous", previous}, {"current", current}} {
		for i := range perBuild {
			writers = append(writers, &rollWriter{build: side.build, process: side.process, tag: fmt.Sprintf("roll%s%d", side.build, i)})
		}
	}
	writes := &rollWrites{}
	creates := make([]rollJob, len(writers))
	for at, writer := range writers {
		creates[at] = rollJob{build: writer.build, process: writer.process, requests: []rollRequest{{
			method: http.MethodPost, path: "/api/v1/issues", status: http.StatusCreated,
			body: jsonBody(t, map[string]any{
				"project": project, "title": "Roll " + writer.title(0), "spec": "- [ ] " + writer.spec(0) + "\n", "force": true,
			}),
		}}}
	}
	created := writes.atOnce(creates)
	writes.requireLanded(t, "the issue creates")
	for at, writer := range writers {
		var issue struct {
			Key               string `json:"key"`
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		if err := json.Unmarshal(created[at][0], &issue); err != nil || issue.Key == "" || issue.PrimaryArtifactID == "" {
			t.Fatalf("decode the issue the %s created: %v: %s", writer.build, err, created[at][0])
		}
		writer.key, writer.document = issue.Key, issue.PrimaryArtifactID
	}

	before := rollWorker(t, current)
	jobs := make([]rollJob, 0, len(writers)+1)
	for at, writer := range writers {
		other := writers[(at+perBuild)%len(writers)]
		var requests []rollRequest
		for round := 1; round <= rounds; round++ {
			requests = append(requests,
				rollRequest{http.MethodPost, "/api/v1/artifacts/" + writer.document + "/edits", paragraphEdit(t, "- [ ] "+writer.spec(round)), http.StatusOK},
				rollRequest{http.MethodPatch, "/api/v1/issues/" + other.key, jsonBody(t, map[string]string{"title": "Roll " + writer.title(round)}), http.StatusOK},
				rollRequest{http.MethodPost, "/api/v1/issues/" + other.key + "/comments", jsonBody(t, map[string]string{"body": "A comment " + writer.comment(round)}), http.StatusCreated},
			)
		}
		jobs = append(jobs, rollJob{build: writer.build, process: writer.process, requests: requests})
	}
	jobs = append(jobs, rollJob{build: "current", process: current, requests: []rollRequest{{
		http.MethodPost, "/api/v1/artifacts/" + fixtureDocument + "/_test/stored-version",
		jsonBody(t, map[string]any{"markdown": rollFixtureMarkdown, "task_progress": "uncounted"}), http.StatusOK,
	}}})
	answers := writes.atOnce(jobs)
	writes.requireLanded(t, "the two builds' writes")
	writes.requireOverlap(t)

	var seeded struct {
		Version model.Version `json:"version"`
	}
	if err := json.Unmarshal(answers[len(writers)][0], &seeded); err != nil || seeded.Version.Number < 2 {
		t.Fatalf("decode the fixture hook's version: %v: %s", err, answers[len(writers)][0])
	}
	want := rollTuple{Done: 1, Total: 3, Version: seeded.Version.Number, Stamped: seeded.Version.Number, Rule: docs.TaskProgressRule}
	testwait.Until(t, "the fixture's uncounted version to be counted", func() (rollTuple, bool) {
		got := rollReadTuple(t, database, fixtureKey)
		return got, got == want
	})
	ended := testwait.Until(t, "the current build's task progress loop to end a round after the fixture with no drift", func() (docs.TaskProgressWorkerState, bool) {
		state := rollWorker(t, current)
		return state, state.Rounds > before.Rounds && state.LastRound != nil && !state.LastRound.DriftLeft
	})
	if ended.LastRound.Cause != docs.TaskProgressOwed {
		t.Fatalf("the current build's loop ended %+v after the fixture, want a round of cause %q", ended, docs.TaskProgressOwed)
	}
	var fixtureOwed bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select exists(select 1 from task_progress_owed where issue_key = $1)`, fixtureKey).Scan(&fixtureOwed); err != nil || fixtureOwed {
		t.Fatalf("task_progress_owed still holds the counted fixture %s: %t (%v)", fixtureKey, fixtureOwed, err)
	}
	t.Logf("fixture %s version %d counted %+v; the current build's loop has ended %d rounds, the last %+v", fixtureKey, seeded.Version.Number, want, ended.Rounds, *ended.LastRound)

	var expected []rollSearchItem
	for at, writer := range writers[:perBuild] {
		other := writers[at+perBuild]
		specs := make([]string, 0, rounds+1)
		for round := 0; round <= rounds; round++ {
			specs = append(specs, writer.spec(round))
		}
		expected = append(expected,
			rollSearchItem{kind: "document", id: writer.document, tokens: specs},
			rollSearchItem{kind: "issue", id: writer.key, tokens: []string{writer.spec(rounds)}},
			rollSearchItem{kind: "issue", id: other.key, tokens: []string{writer.title(rounds)}},
		)
		for round := 1; round <= rounds; round++ {
			answer := answers[at][3*round-1]
			var comment struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(answer, &comment); err != nil || comment.ID == "" {
				t.Fatalf("decode the comment the previous build wrote: %v: %s", err, answer)
			}
			expected = append(expected, rollSearchItem{kind: "comment", id: comment.ID, tokens: []string{writer.comment(round)}})
		}
	}
	testwait.Until(t, "every item the previous build wrote to reach search_items", func() ([]string, bool) {
		missing := rollMissingSearchItems(t, database, expected)
		return missing, len(missing) == 0
	})
	t.Logf("%d items the previous build wrote reached search_items", len(expected))

	var drift []string
	if err := database.Pool.QueryRow(testwait.Context(t), `select coalesce(array_agg(i.key order by i.key), '{}') from issues i where `+docs.TaskProgressDrift).Scan(&drift); err != nil || len(drift) > 0 {
		t.Errorf("issues whose stored count is drift once the writes settled: %v (%v), want none", drift, err)
	}

	rollRequireProcessBackends(t, database)
	stop(t, previous)
	// The previous build's worker drains the queue the two builds share whatever wakes this tree's
	// (each second, in a release that polls it), so every item above reaches search_items with this
	// tree's worker never woken. With that process exited, only this tree's worker can take a
	// write's row off the queue, on the pass the comment's commit earns through the wake
	// configureWakes registers on api.EventsChannel: its boot pass ran long before the write.
	writer := writers[perBuild]
	word := writer.comment(rounds + 1)
	answer := current.call(t, http.MethodPost, "/api/v1/issues/"+writer.key+"/comments", jsonBody(t, map[string]string{"body": "A comment " + word}), http.StatusCreated)
	var alone struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer, &alone); err != nil || alone.ID == "" {
		t.Fatalf("decode the comment the current build wrote alone: %v: %s", err, answer)
	}
	testwait.Until(t, "the comment the current build wrote once the previous build's process had exited to reach search_items", func() ([]string, bool) {
		missing := rollMissingSearchItems(t, database, []rollSearchItem{{kind: "comment", id: alone.ID, tokens: []string{word}}})
		return missing, len(missing) == 0
	})
	stop(t, current)
	rollAwaitProcessBackendsEnded(t, database, own)

	rollRequireOnlyFixtureOwed(t, database, writers[:perBuild], writers[perBuild:], fixtureKey)
	if deadlocks := rollDeadlocks(t, database) - deadlocksBefore; deadlocks != 0 {
		t.Errorf("Postgres detected %d deadlock(s) in the database while the two builds wrote it (pg_stat_database.deadlocks), want none", deadlocks)
	}
	for _, process := range []*dispatchProcess{previous, current} {
		for _, failure := range []string{"40P01", "deadlock detected"} {
			if lines := process.logLines(logLineStarting("").where(fmt.Sprintf("holding %q", failure), func(line logtest.Line) bool {
				return strings.Contains(line.Raw, failure)
			})); len(lines) > 0 {
				t.Errorf("the %s logged %q:\n%s", builds.buildName(process), failure, rawLines(lines))
			}
		}
	}
}

// rollWriter is one writer of one build: the issue it created and the words it writes.
type rollWriter struct {
	build         string
	process       *dispatchProcess
	tag           string
	key, document string
}

func (w *rollWriter) spec(round int) string    { return fmt.Sprintf("%sspec%d", w.tag, round) }
func (w *rollWriter) title(round int) string   { return fmt.Sprintf("%stitle%d", w.tag, round) }
func (w *rollWriter) comment(round int) string { return fmt.Sprintf("%scomment%d", w.tag, round) }

type rollRequest struct {
	method, path, body string
	status             int
}

// rollJob is the requests one goroutine sends to one process, in turn.
type rollJob struct {
	build    string
	process  *dispatchProcess
	requests []rollRequest
}

// rollWrites runs jobs at once and keeps every write that failed, and when each write of the last
// batch it ran was in flight, by build.
type rollWrites struct {
	mu       sync.Mutex
	failures []string
	spans    map[string][]rollSpan
}

// rollSpan is when one write was in flight: from before its request was sent until its answer was
// read.
type rollSpan struct{ began, ended time.Time }

// atOnce releases one goroutine for each job together and answers the body of each request, by job
// and request, nil for a request that failed. It keeps when each request was in flight in place of
// the last batch's.
func (w *rollWrites) atOnce(jobs []rollJob) [][][]byte {
	w.spans = map[string][]rollSpan{}
	answers := make([][][]byte, len(jobs))
	start := make(chan struct{})
	var group sync.WaitGroup
	for at, job := range jobs {
		answers[at] = make([][]byte, len(job.requests))
		group.Go(func() {
			<-start
			for n, request := range job.requests {
				answers[at][n] = w.send(job, request)
			}
		})
	}
	close(start)
	group.Wait()
	return answers
}

func (w *rollWrites) send(job rollJob, request rollRequest) []byte {
	began := time.Now()
	answer, err := job.process.trySend(request.method, request.path, request.body, asUser(dispatchTestLogin))
	ended := time.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.spans[job.build] = append(w.spans[job.build], rollSpan{began: began, ended: ended})
	what := fmt.Sprintf("the %s build's %s %s", job.build, request.method, request.path)
	switch {
	case err != nil:
		w.failures = append(w.failures, fmt.Sprintf("%s: %v", what, err))
	case answer.status != request.status:
		w.failures = append(w.failures, fmt.Sprintf("%s answered %s, want %d", what, answer, request.status))
	default:
		return answer.body
	}
	return nil
}

func (w *rollWrites) requireLanded(t *testing.T, writes string) {
	t.Helper()
	if len(w.failures) > 0 {
		t.Fatalf("%d of %s failed:\n%s", len(w.failures), writes, strings.Join(w.failures, "\n"))
	}
}

// requireOverlap fails unless a write of the previous build and one of the current build were in
// flight at one moment of the last batch. Each build's stretch, from its first write to its last,
// overlaps the other's also where the builds' writes take turns one at a time, so it compares the
// writes themselves.
func (w *rollWrites) requireOverlap(t *testing.T) {
	t.Helper()
	previous, current := w.spans["previous"], w.spans["current"]
	for _, p := range previous {
		for _, c := range current {
			if p.began.Before(c.ended) && c.began.Before(p.ended) {
				t.Logf("a write of each build was in flight at once: the previous build's ran %s to %s, the current build's %s to %s",
					p.began.Format(time.RFC3339Nano), p.ended.Format(time.RFC3339Nano), c.began.Format(time.RFC3339Nano), c.ended.Format(time.RFC3339Nano))
				return
			}
		}
	}
	t.Fatalf("no write of the previous build was in flight while one of the current build was: the previous build's %d writes ran %s, the current build's %d %s",
		len(previous), rollStretch(previous), len(current), rollStretch(current))
}

// rollStretch is when the first of spans began and the last of them ended.
func rollStretch(spans []rollSpan) string {
	if len(spans) == 0 {
		return "at no time"
	}
	first, last := spans[0].began, spans[0].ended
	for _, span := range spans[1:] {
		if span.began.Before(first) {
			first = span.began
		}
		if span.ended.After(last) {
			last = span.ended
		}
	}
	return first.Format(time.RFC3339Nano) + " to " + last.Format(time.RFC3339Nano)
}

// rollSearchItem is an item of search_items and words its text must hold.
type rollSearchItem struct {
	kind, id string
	tokens   []string
}

// rollMissingSearchItems names each of items whose row of search_items lacks a word its text must
// hold, and each that search_items_queue still holds.
func rollMissingSearchItems(t *testing.T, database *store.Store, items []rollSearchItem) []string {
	t.Helper()
	var missing []string
	for _, item := range items {
		var text string
		var queued bool
		if err := database.Pool.QueryRow(testwait.Context(t), `
			select coalesce((select text from search_items where kind = $1 and id = $2), ''),
			       exists(select 1 from search_items_queue where kind = $1 and item_id = $2)`,
			item.kind, item.id).Scan(&text, &queued); err != nil {
			t.Fatalf("read the search item %s %s: %v", item.kind, item.id, err)
		}
		for _, token := range item.tokens {
			if !strings.Contains(text, token) {
				missing = append(missing, fmt.Sprintf("%s %s has no %s", item.kind, item.id, token))
			}
		}
		if queued {
			missing = append(missing, fmt.Sprintf("%s %s is still queued", item.kind, item.id))
		}
	}
	return missing
}

type rollTuple struct {
	Done, Total, Version, Stamped int
	Rule                          string
}

// rollReadTuple reads the issue's stored count and its stamp, -1 for a null.
func rollReadTuple(t *testing.T, database *store.Store, key string) rollTuple {
	t.Helper()
	var tuple rollTuple
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select coalesce(i.tasks_done, -1), coalesce(i.tasks_total, -1), coalesce(i.tasks_version, -1),
		       coalesce(r.counted_version, -1), coalesce(r.rule, '')
		from issues i left join issue_task_progress_rules r on r.issue_key = i.key where i.key = $1
	`, key).Scan(&tuple.Done, &tuple.Total, &tuple.Version, &tuple.Stamped, &tuple.Rule); err != nil {
		t.Fatalf("read the stored count and stamp of %s: %v", key, err)
	}
	return tuple
}

func rollWorker(t *testing.T, process *dispatchProcess) docs.TaskProgressWorkerState {
	t.Helper()
	var state docs.TaskProgressWorkerState
	getJSON(t, process, rollWorkerPath, &state)
	return state
}

// rollAuditOwedRows keeps every row inserted into task_progress_owed in a table of the row's own,
// written in the inserting transaction: the task progress loop deletes an owed row as it counts
// the issue, so the owed table alone cannot show what was owed.
func rollAuditOwedRows(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t), `
		create table twobuild_roll_owed (issue_key text not null, owed_at timestamptz not null default clock_timestamp());
		create function twobuild_roll_owed() returns trigger language plpgsql as $$
		begin
			insert into twobuild_roll_owed (issue_key) values (new.issue_key);
			return null;
		end $$;
		create trigger twobuild_roll_owed after insert on task_progress_owed
			for each row execute function twobuild_roll_owed()`); err != nil {
		t.Fatalf("add the audit of task_progress_owed: %v", err)
	}
}

// rollRequireOnlyFixtureOwed fails unless the audit holds exactly one owed row, the fixture's,
// naming any issue of either build's writers that was owed.
func rollRequireOnlyFixtureOwed(t *testing.T, database *store.Store, previous, current []*rollWriter, fixture string) {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `select issue_key, count(*) from twobuild_roll_owed group by issue_key order by issue_key`)
	if err != nil {
		t.Fatalf("read the audit of task_progress_owed: %v", err)
	}
	defer rows.Close()
	owed := map[string]int{}
	for rows.Next() {
		var key string
		var times int
		if err := rows.Scan(&key, &times); err != nil {
			t.Fatalf("read the audit of task_progress_owed: %v", err)
		}
		owed[key] = times
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the audit of task_progress_owed: %v", err)
	}
	if owed[fixture] != 1 {
		t.Errorf("the fixture %s, whose version was stored with no count, was owed %d time(s), want once", fixture, owed[fixture])
	}
	delete(owed, fixture)
	builds := map[string]string{}
	for _, writer := range previous {
		builds[writer.key] = "the previous build"
	}
	for _, writer := range current {
		builds[writer.key] = "the current build"
	}
	for key, times := range owed {
		writer, ok := builds[key]
		if !ok {
			writer = "no writer of this row"
		}
		t.Errorf("issue %s, whose versions %s writes, was owed its count %d time(s), want never", key, writer, times)
	}
}

// rollOwnApplications is the application names of the row's own connections to database, read
// before any process connects: the store's pool's.
func rollOwnApplications(t *testing.T, database *store.Store) []string {
	t.Helper()
	var connected []string
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select coalesce(array_agg(distinct application_name), '{}') from pg_stat_activity
		where datname = current_database() and backend_type = 'client backend'`).Scan(&connected); err != nil {
		t.Fatalf("read the row's own connections: %v", err)
	}
	return append(connected, database.Pool.Config().ConnConfig.RuntimeParams["application_name"])
}

// rollRequireProcessBackends fails unless each build's processes hold a backend under their
// application name, so rollAwaitProcessBackendsEnded waits for backends it can see.
func rollRequireProcessBackends(t *testing.T, database *store.Store) {
	t.Helper()
	for _, application := range []string{rollPreviousApplication, rollCurrentApplication} {
		var backends int
		if err := database.Pool.QueryRow(testwait.Context(t), `
			select count(*) from pg_stat_activity
			where datname = current_database() and backend_type = 'client backend' and application_name = $1`, application).Scan(&backends); err != nil || backends == 0 {
			t.Fatalf("the database lists %d backend(s) named %q (%v), want the backends of that build's process", backends, application, err)
		}
	}
}

// rollAwaitProcessBackendsEnded waits until the database lists no backend but the row's own. A
// backend flushes its statistics, the deadlocks it detected among them, before it leaves
// pg_stat_activity.
func rollAwaitProcessBackendsEnded(t *testing.T, database *store.Store, own []string) {
	t.Helper()
	testwait.Until(t, "every backend of the two builds' processes to end", func() ([]string, bool) {
		var left []string
		if err := database.Pool.QueryRow(testwait.Context(t), `
			select coalesce(array_agg(application_name || ' pid ' || pid order by pid), '{}') from pg_stat_activity
			where datname = current_database() and backend_type = 'client backend' and application_name <> all($1::text[])`, own).Scan(&left); err != nil {
			t.Fatalf("read the database's backends: %v", err)
		}
		return left, len(left) == 0
	})
}

func rollDeadlocks(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var deadlocks int64
	if err := database.Pool.QueryRow(testwait.Context(t), `select deadlocks from pg_stat_database where datname = current_database()`).Scan(&deadlocks); err != nil {
		t.Fatalf("read the database's deadlock count: %v", err)
	}
	return deadlocks
}
