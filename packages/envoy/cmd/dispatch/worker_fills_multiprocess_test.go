//go:build multiprocess && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // the take-over of the fill is held to keywordFillTakeOverWithin.
func TestASearchAtAPastTimeIsRefusedUntilAnotherWorkersFillCatchesUp(t *testing.T) {
	dispatchSlots.reserve(t, 3)
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	options := keywordFillFailoverOptions(t)
	options.Env["DISPATCH_TEXT_FILL_PAUSE_BACKENDS"] = "100"
	a := startTaggedRole(t, database, "past-a", "api,rooms", options)
	c := startTaggedRole(t, database, "past-c", "worker", options)
	a.waitHealthy(t)
	first := keywordFillHolder(t, c)
	textversionstest.AwaitRowsUntil(t, database, writeKeywordFillComments(t, database, 4), nil)
	d := startTaggedRole(t, database, "past-d", "worker", options)
	d.waitForLoggedLine(t, 30*time.Second, keywordFillStandbyLine)

	step := keywordFillStepper(t, database, "past-c")
	var comment model.Comment
	if err := json.Unmarshal(a.call(t, http.MethodPost, "/api/v1/issues/"+textversionstest.Issue+"/comments",
		`{"body":"The signing keys of region 9 rotate on Monday."}`, http.StatusCreated), &comment); err != nil {
		t.Fatalf("read the outstanding comment: %v", err)
	}
	outstanding := migrateRead[int64](t, database, `select id from events where type = 'comment.created' and payload->>'id' = $1`, comment.ID)
	written := migrateRead[time.Time](t, database, `select created_at from events where id = $1`, outstanding)
	var cursor int64
	var reached, cut time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select event_id, reach, clock_timestamp() from search_text_versions_fill where id = 1`).Scan(&cursor, &reached, &cut); err != nil {
		t.Fatalf("read how far C's fill has written: %v", err)
	}
	if cursor >= outstanding {
		t.Fatalf("C's fill is at event %d, so event %d is not outstanding", cursor, outstanding)
	}
	search := func(asOf time.Time) httpAnswer {
		query := url.Values{"q": {"region"}, "keywords_only": {"true"}}
		if !asOf.IsZero() {
			query.Set("as_of", asOf.UTC().Format(time.RFC3339Nano))
		}
		return a.send(t, http.MethodGet, "/api/v1/search?"+query.Encode(), "", asUser(dispatchTestLogin))
	}
	var answer httpAnswer
	refused := func() bool {
		if answer := search(time.Time{}); answer.status != http.StatusOK {
			t.Fatalf("a search with no as_of answered %s, want 200", answer)
		}
		if answer := search(reached); answer.status != http.StatusOK {
			t.Fatalf("a search at %v, which C's fill had reached, answered %s, want 200", reached, answer)
		}
		answer = search(cut)
		if answer.status == http.StatusOK {
			return false
		}
		if answer.status != http.StatusConflict || answer.code() != contracts.DispatchAsOfSearchNotFilled {
			t.Fatalf("a search at %v answered %s, want 200 or 409 %s", cut, answer, contracts.DispatchAsOfSearchNotFilled)
		}
		return true
	}

	requireRefused := func(when string) {
		t.Helper()
		if !refused() {
			t.Fatalf("a search at %v answered 200 %s the kill, with event %d outstanding", cut, when, outstanding)
		}
		through, err := time.Parse(time.RFC3339Nano, answer.header.Get(contracts.DispatchAsOfFilledThroughHeader))
		if err != nil || through.Before(reached) || !through.Before(written) {
			t.Fatalf("the refusal %s the kill names %v (%v) as the time that the fill has reached, want a time from %v, which its cursor row stores, to before %v, when event %d was written",
				when, through, err, reached, written, outstanding)
		}
	}
	requireRefused("before")
	if !workerHoldIs(t, database, textversions.HoldName, first) {
		t.Fatal("C does not hold the keyword fill's hold at the kill")
	}
	killed := c.signal(t, syscall.SIGKILL)
	c.WaitExit(t, "SIGKILL")
	if cursor = textversionstest.Cursor(t, database); cursor >= outstanding {
		t.Fatalf("C's fill reached event %d by its exit, so event %d was not outstanding at the kill", cursor, outstanding)
	}
	requireRefused("after")
	step.release(t)
	testwait.WithinPolling(t, time.Until(killed.Add(keywordFillTakeOverWithin)), 100*time.Millisecond,
		"the refused search to answer once another worker's fill has caught up", func() bool { return !refused() })
	answered := time.Now()
	var found displaymodel.SearchResponse
	if err := json.Unmarshal(answer.body, &found); err != nil {
		t.Fatalf("read the search's first 200: %v\n%s", err, answer)
	}
	if !slices.ContainsFunc(found.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == "comment" && hit.ID == comment.ID }) {
		t.Fatalf("the refused search's first 200 does not find comment %s, which was outstanding: %s", comment.ID, answer)
	}
	second := keywordFillHolderAfter(t, d, killed)
	if took := d.loggedLineAt(t, keywordFillTookLine); took.After(answered) {
		t.Fatalf("the refused search answered 200 at %v, before D took the fill at %v", answered, took)
	}
	if cursor = textversionstest.Cursor(t, database); cursor < outstanding {
		t.Fatalf("the refused search answered 200 with the fill at event %d, before event %d", cursor, outstanding)
	}
	next := writeKeywordFillComments(t, database, 1)[0]
	reading := testwait.ReadingContext(t)
	testwait.Until(t, fmt.Sprintf("the fill to write event %d and to store a reach of %v or later", next, cut), func() (string, bool) {
		var at int64
		var reach *time.Time
		if err := database.Pool.QueryRow(reading, `select event_id, reach from search_text_versions_fill where id = 1`).Scan(&at, &reach); err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("event %d, reach %v", at, reach), at >= next && reach != nil && !reach.Before(cut)
	})
	if refused() {
		t.Fatalf("a search at %v was refused again after it had answered 200", cut)
	}
	if !workerHoldIs(t, database, textversions.HoldName, second) {
		t.Fatal("D does not hold the keyword fill's hold after it caught up")
	}
	t.Logf("the refused search answered 200 %v after the kill", answered.Sub(killed).Round(time.Millisecond))
}

func seedWorkerFills(t *testing.T, database *store.Store) []int64 {
	t.Helper()
	textversionstest.SeedIssue(t, database)
	ids := writeKeywordFillComments(t, database, 4)
	owesBM25Counts(t, database)
	return ids
}

type workerFillProgress struct {
	keyword       int64
	kind, id      string
	done, counted bool
}

func (p workerFillProgress) complete(last int64) bool {
	return p.keyword >= last && p.id != "" && p.done && p.counted
}

func readWorkerFillProgress(t *testing.T, database *store.Store) workerFillProgress {
	t.Helper()
	var progress workerFillProgress
	err := database.Pool.QueryRow(t.Context(), `
		select coalesce((select event_id from search_text_versions_fill where id = 1), 0),
		       f.kind, f.id, f.done,
		       exists (select from search_items_bm25_terms where kind = 'comment' and id = $1)
		from search_items_bm25_terms_fill f`, bm25OwedItem).
		Scan(&progress.keyword, &progress.kind, &progress.id, &progress.done, &progress.counted)
	if err != nil {
		t.Fatalf("read both fills' committed progress: %v", err)
	}
	return progress
}

func requireWorkerFillsDone(t *testing.T, database *store.Store, last int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the keyword cursor to reach %d and the BM25 fill to end with the owed counts", last), func() (workerFillProgress, bool) {
		progress := readWorkerFillProgress(t, database)
		return progress, progress.complete(last)
	})
}

func requireNoRoleFill(t *testing.T, database *store.Store, p *dispatchProcess, tag string) {
	t.Helper()
	if fields := roleLogFields(t, p, roleBootLog); fields["lease_callers"] != "0" {
		t.Fatalf("%s reserved fill callers: %v", tag, fields)
	}
	started := p.startedJobs(t)
	if slices.Contains(started, "keyword fill") || slices.Contains(started, "search counts") {
		t.Fatalf("%s started a fill: %v", tag, started)
	}
	var connections int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity
		where datname = current_database() and application_name = $1`, sessionName(t, p, tag+"/dispatch-leases")).Scan(&connections); err != nil {
		t.Fatal(err)
	}
	if connections != 0 {
		t.Fatalf("%s holds %d lease connections, want none", tag, connections)
	}
	for _, fill := range workerFills {
		if running := p.goroutinesIn(t, functionName(fill)); len(running) != 0 {
			t.Fatalf("%s runs %s:\n%s", tag, functionName(fill), strings.Join(running, "\n\n"))
		}
	}
}

func awaitTwoLoadReadsOfEachFill(t *testing.T, database *store.Store, p *dispatchProcess, tag string) {
	t.Helper()
	seen := map[string][]time.Time{sessionName(t, p, tag): nil, sessionName(t, p, tag+"/dispatch-leases"): nil}
	testwait.Until(t, "the keyword fill and the BM25 fill to read the database load two more times each", func() (map[string][]time.Time, bool) {
		rows, err := database.Pool.Query(t.Context(), `select application_name, max(query_start) from pg_stat_activity
			where datname = current_database() and application_name = any($1)
			  and query = left($2, (select setting::int - 1 from pg_settings where name = 'track_activity_query_size'))
			group by application_name`, slices.Collect(maps.Keys(seen)), textversions.LoadSignalStatement)
		if err != nil {
			t.Fatalf("read when the fills last read the load: %v", err)
		}
		var application string
		var started time.Time
		if _, err := pgx.ForEachRow(rows, []any{&application, &started}, func() error {
			if reads := seen[application]; len(reads) == 0 || started.After(reads[len(reads)-1]) {
				seen[application] = append(reads, started)
			}
			return nil
		}); err != nil {
			t.Fatalf("read when the fills last read the load: %v", err)
		}
		for _, reads := range seen {
			if len(reads) < 3 {
				return seen, false
			}
		}
		return seen, true
	})
}

var workerFills = []any{textversions.Run, search.RunSearchCounts}

func TestAWorkerAloneWritesBothFillsWithoutAPICallers(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 3)
	options := dispatchOptions{SigningKey: multiprocessSigningKey, Env: map[string]string{
		"DISPATCH_PARENT_STATUS_RULE_PROJECTS": "", "DISPATCH_TEXT_FILL_PAUSE_BACKENDS": "8", "DISPATCH_PPROF_PORT": "0",
	}}
	t.Run("worker alone", func(t *testing.T) {
		database := storetest.Open(t)
		ids := seedWorkerFills(t, database)
		worker := startTaggedRole(t, database, "fill-worker-alone", "worker", options)
		worker.waitHealthy(t)
		fields := roleLogFields(t, worker, roleBootLog)
		if fields["roles"] != "worker" || fields["lease_callers"] != strconv.Itoa(store.LeaseCallersFor(workerRole)) {
			t.Errorf("worker's boot inventory is %v; want worker with %d lease callers", fields, store.LeaseCallersFor(workerRole))
		}
		started := worker.startedJobs(t)
		if !slices.Contains(started, "keyword fill") || !slices.Contains(started, "search counts") {
			t.Errorf("worker started %v; want keyword fill and search counts", started)
		}
		requireWorkerFillsDone(t, database, ids[len(ids)-1])
		textversionstest.AwaitRowsUntil(t, database, ids, nil)
		for _, fill := range workerFills {
			if running := worker.goroutinesIn(t, functionName(fill)); len(running) == 0 {
				t.Errorf("the worker's goroutines name no %s, so the same read of a process without the worker role shows nothing", functionName(fill))
			}
		}
		for _, word := range []string{"api,rooms", "rooms"} {
			tag := "fill-beside-" + word
			p := startTaggedRole(t, database, tag, word, options)
			p.waitHealthy(t)
			requireNoRoleFill(t, database, p, tag)
		}
	})
	for _, word := range []string{"api,rooms", "rooms"} {
		t.Run(word+" without worker", func(t *testing.T) {
			database := storetest.Open(t)
			seedWorkerFills(t, database)
			migrateSQL(t, database, `select pg_stat_force_next_flush()`)
			progressReads := func() map[string]int64 {
				return postgresTableStats(t, database, `seq_scan + coalesce(idx_scan, 0)`, []string{"search_text_versions_fill", "search_items_bm25_terms_fill"})
			}
			before := progressReads()
			tag := "fill-before-" + word
			p := startTaggedRole(t, database, tag, word, options)
			p.waitHealthy(t)
			requireNoRoleFill(t, database, p, tag)
			stopToReportStats(t, database, p)
			assertTableStatsUnchanged(t, before, progressReads())
			if progress := readWorkerFillProgress(t, database); progress != (workerFillProgress{}) {
				t.Fatalf("%s wrote fill progress without worker: %+v", word, progress)
			}
		})
	}
}

func startFillDatabaseLoad(t *testing.T, database *store.Store) func() {
	t.Helper()
	cmd := exec.Command(dispatchCopy(t))
	cmd.Env = append(os.Environ(), fillLoadChildEnv+"="+databaseURLOf(t, database))
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close() })
	child := cmdtest.Start(t, "external database load", cmd)
	child.WaitForOutput(t, "fill database load ready")
	return sync.OnceFunc(func() {
		if _, err := input.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		child.WaitExit(t, "the release of its transactions")
		if child.Cmd.ProcessState.ExitCode() != 0 {
			t.Fatalf("database load exited with %s:\n%s", child.Cmd.ProcessState, child.Output.String())
		}
	})
}

func requireFillSignal(t *testing.T, database *store.Store, high bool) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("database load above bound: %t", high), func() (int, bool) {
		count, _, err := textversions.ReadLoadSignal(t.Context(), database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return count, (count >= 8) == high
	})
}

func owesLongBM25Comments(t *testing.T, database *store.Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := database.Pool.Exec(t.Context(), `insert into search_items
				(kind, id, written_at, node_kind, node_id, text, search)
				values ('comment', $1, now(), 'comment', $1, repeat('orchard ', 600), ''::tsvector)`, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `delete from search_items_bm25_terms where kind = 'comment' and id = any($1)`, ids); err != nil {
		t.Fatal(err)
	}
}

func lockBM25Comment(t *testing.T, database *store.Store, id string) (gate pgx.Tx, blocker int32) {
	t.Helper()
	gate, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	if err := gate.QueryRow(t.Context(), `select pg_backend_pid() from search_items where kind = 'comment' and id = $1 for update`, id).Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	return gate, blocker
}

func awaitBM25BatchBehind(t *testing.T, database *store.Store, blocker int32, tag, first string) {
	t.Helper()
	testwait.Until(t, tag+"'s committed BM25 batch and its next batch blocked on the locked item", func() (string, bool) {
		var id string
		var done, counted, waiting bool
		if err := database.Pool.QueryRow(t.Context(), `select f.id, f.done,
				exists (select from search_items_bm25_terms where kind = 'comment' and id = $3),
				exists (select from pg_stat_activity where datname = current_database()
					and split_part(application_name, ' ', 1) = $2 and query like '%for share of s%' and $1 = any(pg_blocking_pids(pid)))
				from search_items_bm25_terms_fill f`, blocker, tag, first).Scan(&id, &done, &counted, &waiting); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("id=%s done=%t counted=%t waiting=%t", id, done, counted, waiting),
			id == first && !done && counted && waiting
	})
}

func awaitNewLines(p *dispatchProcess, lines ...string) func(*testing.T) {
	had := make([]int, len(lines))
	for i, line := range lines {
		had[i] = len(p.linesMatching(logLine(line)))
	}
	return func(t *testing.T) {
		t.Helper()
		for i, line := range lines {
			testwait.Until(t, fmt.Sprintf("a new line %q", line), func() (int, bool) {
				count := len(p.linesMatching(logLine(line)))
				return count, count > had[i]
			})
		}
	}
}

//nolint:paralleltest // the paused phase observes a child process across the one-second pause sampler.
func TestTheWorkerFillsPauseOnExternalDatabaseLoad(t *testing.T) {
	dispatchSlots.reserve(t, 1)
	const tag = "fill-paused-worker"
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	owesBM25Counts(t, database)
	owesLongBM25Comments(t, database, "bm25-load-01", "bm25-load-02", "bm25-load-03")
	ids := writeKeywordFillComments(t, database, 2000)
	step := keywordFillStepper(t, database, tag)
	gate, blocker := lockBM25Comment(t, database, "bm25-load-02")
	p := startTaggedRole(t, database, tag, "worker", dispatchOptions{
		Env: map[string]string{"DISPATCH_TEXT_FILL_PAUSE_BACKENDS": "8"},
	})
	p.waitHealthy(t)
	left := step.through(t, ids[0])
	awaitBM25BatchBehind(t, database, blocker, tag, "bm25-load-01")
	paused := awaitNewLines(p, keywordPauseLines.Paused, bm25CountsPauseLines.Paused)
	continued := awaitNewLines(p, keywordPauseLines.Continues, bm25CountsPauseLines.Continues)
	release := startFillDatabaseLoad(t, database)
	requireFillSignal(t, database, true)
	testwait.Span(t, 1100*time.Millisecond, "Each fill waits in a batch and acts on its last load read for one second. Past that second its next batch reads the load above.")
	step.release(t)
	if err := gate.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	paused(t)
	before := readWorkerFillProgress(t, database)
	if before.keyword < ids[0] || before.keyword >= ids[len(ids)-1] || before.id == "" || before.done || before.counted {
		t.Fatalf("the fills paused at %+v; want each with a committed batch and work still owed", before)
	}
	if waiting := left + (left - ids[0] + 1); before.keyword > waiting {
		t.Fatalf("the keyword fill paused at cursor %d; want no batch after the one that waited when the load began, which ends at %d", before.keyword, waiting)
	}
	awaitTwoLoadReadsOfEachFill(t, database, p, tag)
	requireFillSignal(t, database, true)
	if after := readWorkerFillProgress(t, database); after != before {
		t.Fatalf("fill progress moved while database load stayed high: before %+v, after %+v", before, after)
	}
	release()
	requireFillSignal(t, database, false)
	continued(t)
	requireWorkerFillsDone(t, database, ids[len(ids)-1])
	textversionstest.AwaitRowsUntil(t, database, ids, nil)
}

const slowAnswersRead = 800 * time.Millisecond

//nolint:paralleltest // the answers read is held past slowAnswersRead on the wall clock while both fills commit.
func TestSlowLocalAnswersDoNotPauseEitherFill(t *testing.T) {
	dispatchSlots.reserve(t, 1)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `update key_fill_control set paused = true`); err != nil {
		t.Fatalf("pause the key fill, whose batches read comment_deliveries too: %v", err)
	}
	textversionstest.SeedIssue(t, database)
	before := writeKeywordFillComments(t, database, 1)
	owesBM25Counts(t, database)
	leaseConn, err := pgx.Connect(t.Context(), databaseURLOf(t, database))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = leaseConn.Close(context.Background()) }()
	if _, err := leaseConn.Exec(t.Context(), `select pg_advisory_lock($1, hashtext($2))`, advisorystore.LeaseNamespace, search.BM25CountsFillLease); err != nil {
		t.Fatal(err)
	}
	p := startTaggedRole(t, database, "fill-slow-answers", "all", dispatchOptions{
		Env: map[string]string{
			"DISPATCH_TEXT_FILL_PAUSE_BACKENDS": "8",
			"DISPATCH_TEST_LEASE_INTERVAL":      "500ms",
		},
	})
	p.waitHealthy(t)
	textversionstest.AwaitRowsUntil(t, database, before, nil)
	answerGate, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answerGate.Rollback(context.Background()) }()
	if _, err := answerGate.Exec(t.Context(), `lock table comment_deliveries in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	var blocker int32
	if err := answerGate.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	answer := make(chan error, 1)
	go func() {
		_, err := p.tryCall(http.MethodGet, "/api/v1/agents/fill-slow-answers/answers", "", http.StatusOK)
		answer <- err
	}()
	pid := testwait.UntilBeforeAnswer(t, "the answers backend to queue on comment_deliveries", "answers read", answer, func() (int32, bool) {
		var pid int32
		if err := database.Pool.QueryRow(t.Context(), `select coalesce((select pid from pg_stat_activity
			where datname = current_database() and split_part(application_name, ' ', 1) = 'fill-slow-answers'
			  and query like '%reached_by_destination%'
			  and $1 = any(pg_blocking_pids(pid))), 0)`, blocker).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
	testwait.Span(t, slowAnswersRead+300*time.Millisecond, "The child process's pause sampler uses wall time. The backend must have waited beyond slowAnswersRead and the one-second sample cache before new fill work is released.")
	requireFillSignal(t, database, false)
	ids := writeKeywordFillComments(t, database, 4)
	if _, err := leaseConn.Exec(t.Context(), `select pg_advisory_unlock($1, hashtext($2))`, advisorystore.LeaseNamespace, search.BM25CountsFillLease); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "both fills to write while the answers read is still slow", func() bool {
		return readWorkerFillProgress(t, database).complete(ids[len(ids)-1])
	})
	var stillHeld bool
	if err := database.Pool.QueryRow(t.Context(), `select $1 = any(pg_blocking_pids($2))`, blocker, pid).Scan(&stillHeld); err != nil || !stillHeld {
		t.Fatalf("answers backend %d no longer waits on its holder: %t, %v", pid, stillHeld, err)
	}
	requireFillSignal(t, database, false)
	if err := answerGate.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the held answers read to answer", answer); err != nil {
		t.Fatal(err)
	}
	access := logLine(accesslog.Message, "path", "/api/v1/agents/fill-slow-answers/answers")
	p.awaitLoggedLine(t, access)
	line := p.linesMatching(access)[0]
	took, _ := line.Field("elapsed_ms")
	elapsed, err := strconv.ParseInt(took, 10, 64)
	if err != nil || time.Duration(elapsed)*time.Millisecond <= slowAnswersRead {
		t.Fatalf("the answers access line's elapsed_ms is %d (%v), want more than %s:\n%s", elapsed, err, slowAnswersRead, line.Raw)
	}
}

//nolint:paralleltest // the SIGKILL takeover is held to keywordFillTakeOverWithin.
func TestAWorkerTakesEachFillOfAKilledWorker(t *testing.T) {
	dispatchSlots.reserve(t, 2)
	takeoverOptions := func(t *testing.T) dispatchOptions {
		t.Helper()
		options := keywordFillFailoverOptions(t)
		options.Env["DISPATCH_TEST_LEASE_INTERVAL"] = "1s"
		options.Env["DISPATCH_TEXT_FILL_PAUSE_BACKENDS"] = "8"
		return options
	}
	t.Run("keyword", func(t *testing.T) {
		options := takeoverOptions(t)
		database := storetest.Open(t)
		textversionstest.SeedIssue(t, database)
		ids := writeKeywordFillComments(t, database, 4000)
		writes := recordKeywordFillWrites(t, database)
		step := keywordFillStepper(t, database, "fill-take-c")
		c := startTaggedRole(t, database, "fill-take-c", "worker", options)
		c.waitHealthy(t)
		first := keywordFillHolder(t, c)
		left := step.through(t, ids[0])
		if left >= ids[len(ids)-1] {
			t.Fatal("C has no keyword work left at SIGKILL")
		}
		d := startTaggedRole(t, database, "fill-take-d", "worker", options)
		d.waitHealthy(t)
		d.waitForLoggedLine(t, 30*time.Second, keywordFillStandbyLine)
		kept := keywordRowsThrough(t, database, left)
		second := keywordFillHolderAfter(t, d, c.signal(t, syscall.SIGKILL))
		step.release(t)
		textversionstest.AwaitRowsUntil(t, database, ids, nil)
		requireKeywordFillContinuedFrom(t, database, writes(), first, second, left, kept)
		if cursor := textversionstest.Cursor(t, database); cursor <= left {
			t.Fatalf("D left the keyword cursor at %d, not beyond C's %d", cursor, left)
		}
		stopRepairBoot(t, d)
	})
	t.Run("BM25 counts", func(t *testing.T) {
		options := takeoverOptions(t)
		database := storetest.Open(t)
		seedWorkerFills(t, database)
		if _, err := database.Pool.Exec(t.Context(), `
				delete from search_items where kind = 'comment' and id = $1`, bm25OwedItem); err != nil {
			t.Fatal(err)
		}
		owesLongBM25Comments(t, database, "bm25-take-01", "bm25-take-02")
		if _, err := database.Pool.Exec(t.Context(), `update search_items_bm25_terms_fill set force = true`); err != nil {
			t.Fatal(err)
		}
		gate, blocker := lockBM25Comment(t, database, "bm25-take-02")
		c := startTaggedRole(t, database, "fill-take-c", "worker", options)
		c.waitHealthy(t)
		awaitBM25BatchBehind(t, database, blocker, "fill-take-c", "bm25-take-01")
		var kept string
		if err := database.Pool.QueryRow(t.Context(), `
			select xmin::text from search_items_bm25_terms
			where kind = 'comment' and id = 'bm25-take-01'`).Scan(&kept); err != nil {
			t.Fatalf("read C's committed BM25 count row: %v", err)
		}
		lease := workerTakeover{name: search.BM25CountsFillLease}
		rig := workerTakeoverRig{t: t, database: database}
		if !rig.fillHeld(lease, c, "fill-take-c") {
			t.Fatal("C holds no search-items-fill lease while its BM25 batch is outstanding")
		}
		d := startTaggedRole(t, database, "fill-take-d", "worker", options)
		d.waitHealthy(t)
		d.waitForLoggedLine(t, 30*time.Second, logLine(leaseSkipped, "lease", search.BM25CountsFillLease))
		if !rig.fillHeld(lease, c, "fill-take-c") {
			t.Fatal("C lost the search-items-fill lease before its SIGKILL, so D's takeover would not follow from the kill")
		}
		deadline := c.signal(t, syscall.SIGKILL).Add(keywordFillTakeOverWithin)
		takeover, cancel := context.WithDeadline(testwait.Context(t), deadline)
		defer cancel()
		rig.awaitKilledBackendsGone(takeover, blocker, roleProcessID(t, c), "fill-take-c")
		untilWithin(t, time.Until(deadline), testwait.Poll, fmt.Sprintf("D to resume the BM25 counts fill, which C left at (comment, bm25-take-01), within %v of C's SIGKILL", keywordFillTakeOverWithin), func() (workerFillProgress, bool) {
			return readWorkerFillProgress(t, database), rig.fillHeld(lease, d, "fill-take-d") && rig.sqlBool(`select exists (select from pg_stat_activity
				where datname = current_database() and split_part(application_name, ' ', 1) = 'fill-take-d'
				  and $1 = any(pg_blocking_pids(pid)))`, blocker)
		})
		if err := gate.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "D to advance BM25 beyond C's cursor to done", func() (workerFillProgress, bool) {
			progress := readWorkerFillProgress(t, database)
			past := progress.kind > "comment" || progress.kind == "comment" && progress.id > "bm25-take-01"
			return progress, progress.done && past
		})
		var counted bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from search_items_bm25_terms where kind = 'comment' and id = 'bm25-take-02')`).Scan(&counted); err != nil || !counted {
			t.Fatalf("D did not count the item C left: %t, %v", counted, err)
		}
		var writer string
		if err := database.Pool.QueryRow(t.Context(), `
			select xmin::text from search_items_bm25_terms
			where kind = 'comment' and id = 'bm25-take-01'`).Scan(&writer); err != nil {
			t.Fatalf("read the BM25 count row before C's checkpoint: %v", err)
		}
		if writer != kept {
			t.Errorf("D rewrote the BM25 count row at C's checkpoint: transaction %s became %s; want continuation after (comment, bm25-take-01)",
				kept, writer)
		}
		stopRepairBoot(t, d)
	})
}
