package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each queue is isolated: a text in another queue must not hide a walk that stops at one page.
func TestTheOwedTextHookFindsTextPastNonTextPages(t *testing.T) {
	t.Parallel()
	queues := []refs.OwedQueue{refs.BlockGrammarOwed, refs.RefsGrammarOwed, refs.RefsFormsOwed}
	for _, queue := range []refs.OwedQueue{refs.RefsGrammarOwed, refs.RefsFormsOwed} {
		t.Run(queue.Table(), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			// No document settlement runs while the queue's order is held to the fixture below.
			handler, database, _ := newTestServer(t, testServerOptions{testHooks: true, settle: time.Hour})
			issue := createInteractionIssue(t, handler, "OWED", "The text past the documents", "Before.")
			comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "See dispatch://" + issue.Key + "."}, "alice")
			removed, err := database.Pool.Exec(ctx, `delete from refs where from_kind = 'comment' and from_id = $1 and to_kind = 'issue' and to_id = $2`, comment.ID, issue.Key)
			if err != nil || removed.RowsAffected() != 1 {
				t.Fatalf("remove the comment's reference before its re-index: removed %d (%v), want one", removed.RowsAffected(), err)
			}
			for _, other := range queues {
				if _, err := database.Pool.Exec(ctx, `delete from `+other.Table()); err != nil {
					t.Fatalf("empty %s before isolating %s: %v", other.Table(), queue.Table(), err)
				}
			}
			owed := oweBlockGrammar(t, database, "comment", comment.ID)
			if _, err := database.Pool.Exec(ctx, `insert into `+queue.Table()+` (kind, id, enqueued_at) select kind, id, enqueued_at from block_grammar_owed`); err != nil {
				t.Fatalf("owe the comment to %s alone: %v", queue.Table(), err)
			}
			if _, err := database.Pool.Exec(ctx, `delete from block_grammar_owed`); err != nil {
				t.Fatalf("leave the earlier queue empty: %v", err)
			}
			const skipped = 2*reindexOwedTextListed + 1
			// All rows tie on time. Artifacts sort before the comment by kind, and each page
			// within the artifacts must also resume past its last UUID, not just its time.
			if _, err := database.Pool.Exec(ctx, `
				insert into `+queue.Table()+` (kind, id, enqueued_at)
				select 'artifact', md5('reindex-owed-' || n::text)::uuid, $1
				from generate_series(1, $2::int) n
			`, owed.EnqueuedAt, skipped); err != nil {
				t.Fatalf("owe more than two pages of earlier documents: %v", err)
			}
			if count, err := queue.Count(ctx, database.Pool); err != nil || count != skipped+1 {
				t.Fatalf("the isolated queue holds %d rows (%v), want %d documents and the comment", count, err, skipped)
			}
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/_test/reindex-owed", nil, "alice")
			if response.Code != http.StatusNoContent {
				t.Fatalf("re-index the text past the documents: status=%d body=%s", response.Code, response.Body.String())
			}
			var indexed bool
			if err := database.Pool.QueryRow(ctx, `select exists (select 1 from refs where from_kind = 'comment' and from_id = $1 and to_kind = 'issue' and to_id = $2)`, comment.ID, issue.Key).Scan(&indexed); err != nil || !indexed {
				t.Fatalf("the hook restored the comment's reference = %t (%v), want true", indexed, err)
			}
			if count, err := queue.Count(ctx, database.Pool); err != nil || count != skipped {
				t.Fatalf("after the re-index the queue holds %d rows (%v), want the %d documents alone", count, err, skipped)
			}
			response = dispatchRequest(t, handler, http.MethodPost, "/api/v1/_test/reindex-owed", nil, "alice")
			if response.Code != http.StatusNotFound {
				t.Fatalf("exhaust the queue of documents with no text left: status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
}

// A writer commits new state and attributes while the visibility hook waits behind its node lock.
// The node is the rig's constraint, a kind the store takes at either visibility (nodeVisibility).
func TestTheNodeVisibilityHookKeepsAConcurrentWritersStateAndAttributes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newStoreWriterRig(t)
	node, held, err := graphstore.ReadNode[graphstore.ConstraintAttributes](ctx, rig.database.Pool, graphstore.KindConstraint, rig.constraint)
	if err != nil || !held {
		t.Fatalf("read the constraint's node before the concurrent write: held %t, %v", held, err)
	}
	run := rig.nodeVisibility().ready(t, ctx)
	visibility := graphstore.VisibilityAuthor
	if node.Visibility == graphstore.VisibilityAuthor {
		visibility = graphstore.VisibilityProject
	}
	const state = "proposed"
	attributes := graphstore.ConstraintAttributes{Standard: "The concurrent writer's standard"}
	if node.State == state || node.Attributes == attributes {
		t.Fatal("the concurrent write must change both the node's state and its attributes")
	}
	node.State, node.Attributes, node.SourceEvent = state, attributes, graphstore.NoEvent
	holder, release := rig.beginHolder(t, ctx)
	if err := graphstore.Write(ctx, holder, []graphstore.Node{node}, nil); err != nil {
		t.Fatalf("write the holder's new state and attributes: %v", err)
	}
	backend := rig.callBackend(t, ctx)
	answered := make(chan error, 1)
	finished := make(chan struct{})
	testcleanup.Add(t, func() {
		release()
		testwait.Receive(t, "the visibility request to finish during cleanup", finished)
	})
	go func() {
		defer close(finished)
		answered <- run.write()
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, backend, answered); early {
		t.Fatalf("the visibility hook answered before waiting for the holder's node: %v", answer)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the holder's state and attributes: %v", err)
	}
	release()
	if err := testwait.Receive(t, "the visibility request to commit after the holder", answered); err != nil {
		t.Fatalf("the visibility hook: %v", err)
	}
	testwait.Receive(t, "the visibility request to finish", finished)
	after, held, err := graphstore.ReadNode[graphstore.ConstraintAttributes](ctx, rig.database.Pool, node.Kind, node.ID)
	if err != nil || !held {
		t.Fatalf("read the node after both writers committed: held %t, %v", held, err)
	}
	if after.State != state || after.Attributes != attributes || after.Visibility != visibility {
		t.Errorf("after both writers the node has state %q, attributes %v and visibility %q; want %q, %v and %q", after.State, after.Attributes, after.Visibility, state, attributes, visibility)
	}
	for _, attribute := range []struct{ kind, want string }{
		{graphstore.AttributeState, state},
		{graphstore.AttributeVisibility, visibility},
	} {
		value, held, err := graphstore.CurrentValue(ctx, rig.database.Pool, node.Kind, node.ID, attribute.kind)
		if err != nil || !held || value != attribute.want {
			t.Errorf("the node's newest %s tuple is %q (held %t, %v), want %q", attribute.kind, value, held, err, attribute.want)
		}
	}
}

// backlinkHookLeaseNamespace is the first key every loop lease is taken under, duty's
// leaseNamespace ("LOOP"): a check takes the sweep's lease itself in that two-key form, beside the
// lease's hashtext, to hold it the way another process's sweep would.
const backlinkHookLeaseNamespace int32 = 0x4C4F4F50

// backlinkHookPool is the pool a check hands the process's count definition to make its sweep stop:
// every statement goes to the pool beneath it, and a BeginTx fails while fail is set, so the sweep
// stops at the first transaction it opens, its rank's.
type backlinkHookPool struct {
	refs.BacklinkPool
	fail atomic.Bool
}

func (p *backlinkHookPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if p.fail.Load() {
		return nil, errors.New("the check fails this transaction of the sweep")
	}
	return p.BacklinkPool.BeginTx(ctx, options)
}

// backlinkHookRig is a server with the test hooks over a database of its own whose process holds
// this build's count definition (Deps.BacklinkCounts) and the lease pool of its daily sweep
// (Deps.BacklinkSweepLeases), with a worker of the definition the check passes itself, as no test
// server runs the mark loop. Project ACME holds cited, which a comment on host cites, host, and
// bystander, which nothing cites; the worker has counted every issue, and no fill has run.
type backlinkHookRig struct {
	handler    http.Handler
	raw        *store.Store
	pool       *backlinkHookPool
	identity   *refs.BacklinkIdentity
	leases     *store.LeasePool
	logs       *logtest.Buffer
	definition string
	worker     *refs.BacklinkWorker
	comment    string

	cited, host, bystander string
}

func newBacklinkHookRig(t *testing.T) *backlinkHookRig {
	t.Helper()
	ctx := context.Background()
	raw := storetest.Open(t)
	rig := &backlinkHookRig{raw: raw, pool: &backlinkHookPool{BacklinkPool: raw.Pool}, logs: &logtest.Buffer{}}
	rig.identity = refs.NewBacklinkIdentity(rig.pool, "backlink-hooks", slog.New(slog.NewJSONHandler(rig.logs, nil)))
	if err := rig.identity.Refresh(ctx); err != nil {
		t.Fatalf("register the count definition: %v", err)
	}
	definition, ok := rig.identity.Current()
	if !ok {
		t.Fatalf("the process registered no count definition over a database its own build migrated; its lines:\n%s", rig.logs.String())
	}
	rig.definition = definition.ID
	rig.worker = &refs.BacklinkWorker{Pool: raw.Pool, Definition: definition.ID, Process: "backlink-hooks", Logger: slog.New(slog.DiscardHandler)}
	_, _, deps := newTestServer(t, testServerOptions{store: raw, testHooks: true, backlinkCounts: rig.identity})
	rig.leases = storetest.Leases(t, raw.Pool)
	deps.BacklinkSweepLeases = rig.leases
	mux := http.NewServeMux()
	testcleanup.Add(t, Register(mux, t.Context(), deps).Wait)
	rig.handler = mux
	createReferenceAPIProject(t, rig.handler, "ACME")
	rig.cited = rig.issue(t, "Counted target")
	rig.host = rig.issue(t, "Discussion host")
	rig.bystander = rig.issue(t, "Uncited bystander")
	rig.comment = createThreadComment(t, rig.handler, rig.host, map[string]any{"body": "Waits on dispatch://" + rig.cited + "."}, "alice").ID
	rig.settle(t)
	return rig
}

// issue creates an issue of ACME titled title as alice and answers its key. Each title shares no
// word with another, so no create is refused as a possible duplicate.
func (r *backlinkHookRig) issue(t *testing.T, title string) string {
	t.Helper()
	created := dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "ACME", "title": title}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue %q: status=%d body=%s", title, created.Code, created.Body.String())
	}
	return decodeBody[model.Issue](t, created).Key
}

// settle passes the worker until it settles: no raw mark it has not taken and no issue mark of
// its definition.
func (r *backlinkHookRig) settle(t *testing.T) {
	t.Helper()
	refstest.SettleBacklinks(t, r.raw.Pool, func(ctx context.Context) error {
		_, err := r.worker.Pass(ctx)
		return err
	}, r.definition)
}

// endFill runs the process's fill loop (refs.RunBacklinkFill) until the definition's fill has
// ended, as a process's fill does after its start: the worker has counted every issue, so its
// first round finds none to count and ends the fill.
func (r *backlinkHookRig) endFill(t *testing.T) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		refs.RunBacklinkFill(ctx, r.identity, 1)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.Receive(t, "the fill loop to return once its context ends", done)
	})
	testwait.Eventually(t, "the definition's fill to end", func() bool {
		var ended bool
		if err := r.raw.Pool.QueryRow(context.Background(), `select fill_ended_at is not null from issue_backlink_count_definitions where id = $1`, r.definition).Scan(&ended); err != nil {
			t.Fatalf("read the fill's end: %v", err)
		}
		return ended
	})
	stop()
	testwait.Receive(t, "the fill loop to return once its context ends", done)
}

// lines is every line of the definition's logger whose msg is msg, each as its attributes.
func (r *backlinkHookRig) lines(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range logtest.JSONLines(t, r.logs.String()) {
		if line["msg"] == msg {
			lines = append(lines, line)
		}
	}
	return lines
}

// backlinkHookSweepRecord is the sweep's record in the definition's row, each time zero where unset.
type backlinkHookSweepRecord struct {
	firstStarted, firstEnded, lastStarted, lastEnded time.Time
}

func (r *backlinkHookRig) sweepRecord(t *testing.T) backlinkHookSweepRecord {
	t.Helper()
	var firstStarted, firstEnded, lastStarted, lastEnded *time.Time
	if err := r.raw.Pool.QueryRow(context.Background(), `
		select first_sweep_started_at, first_sweep_ended_at, last_sweep_started_at, last_sweep_ended_at
		from issue_backlink_count_definitions where id = $1
	`, r.definition).Scan(&firstStarted, &firstEnded, &lastStarted, &lastEnded); err != nil {
		t.Fatalf("read the sweep record of definition %s: %v", r.definition, err)
	}
	var record backlinkHookSweepRecord
	for _, field := range []struct{ from, to *time.Time }{
		{firstStarted, &record.firstStarted}, {firstEnded, &record.firstEnded}, {lastStarted, &record.lastStarted}, {lastEnded, &record.lastEnded},
	} {
		if field.from != nil {
			*field.to = *field.from
		}
	}
	return record
}

// sweepPeriods is every row duty_passes holds of the sweep's lease, as its key and boundary.
func (r *backlinkHookRig) sweepPeriods(t *testing.T) []string {
	t.Helper()
	rows, err := r.raw.Pool.Query(context.Background(), `
		select lease || ' ' || boundary::text from duty_passes where lease = $1 or lease like $1 || '/%' order by lease
	`, refs.BacklinkSweepLease)
	if err != nil {
		t.Fatalf("read the periods the sweep's lease served: %v", err)
	}
	periods, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the periods the sweep's lease served: %v", err)
	}
	return periods
}

// TestTheSweepHookRunsOneWholeSweep holds POST /api/v1/_test/backlink-sweep to one whole sweep after
// the sweep at the process's start has served the day, as RunBacklinkSweep runs it at a process's
// start. Before the definition's fill has ended the hook sweeps nothing: it answers 500
// TEST_HOOK_FAILED and records no start. Once the fill has ended and the start's sweep has served
// the day, with the sweep's lease held elsewhere, the hook finds it held, tries again, and sweeps once
// it is free, answering 204: the definition's last sweep is then the hook's, started after the
// first one ended and ended, the first pair still the first sweep's; its `sweep ended` line
// compared every issue and marked none, the counts being settled; and the lease's record of the
// periods it served is the one the start's sweep wrote, since the hook's sweep has no period. A
// hook that the daily period skipped would find the day served and sweep nothing. A sweep that
// stops, its first transaction refused, answers 500 TEST_HOOK_FAILED and records no end.
func TestTheSweepHookRunsOneWholeSweep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newBacklinkHookRig(t)
	held := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/_test/backlink-sweep", nil, "alice")
	if held.Code != http.StatusInternalServerError || responseCode(t, held) != "TEST_HOOK_FAILED" {
		t.Errorf("the hook before the definition's fill ended answered %d %s, want 500 TEST_HOOK_FAILED", held.Code, held.Body.String())
	}
	if record := rig.sweepRecord(t); record != (backlinkHookSweepRecord{}) {
		t.Errorf("the hook before the definition's fill ended left the sweep record %+v, want no start", record)
	}
	rig.endFill(t)
	var issues int
	if err := rig.raw.Pool.QueryRow(ctx, `select count(*) from issues`).Scan(&issues); err != nil {
		t.Fatal(err)
	}

	daily, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		refs.RunBacklinkSweep(daily, rig.identity, rig.leases)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.Receive(t, "the daily sweep's loop to return once its context ends", done)
	})
	start := testwait.Until(t, "the sweep at the process's start to end and serve its day", func() (backlinkHookSweepRecord, bool) {
		record := rig.sweepRecord(t)
		return record, !record.lastEnded.IsZero() && len(rig.sweepPeriods(t)) > 0
	})
	served := rig.sweepPeriods(t)

	holder, err := rig.raw.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1, hashtext($2))`, backlinkHookLeaseNamespace, refs.BacklinkSweepLease); err != nil {
		t.Fatalf("hold the sweep's lease as another process's sweep would: %v", err)
	}
	skipped := len(rig.lines(t, "dispatch duty: leased pass skipped"))
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/_test/backlink-sweep", nil, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		answered <- response
	}()
	testwait.Eventually(t, "the hook to find the sweep's lease held and try again", func() bool {
		return len(rig.lines(t, "dispatch duty: leased pass skipped")) >= skipped+2
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("free the sweep's lease: %v", err)
	}
	if response := testwait.Receive(t, "the hook to answer once the sweep's lease is free", answered); response.Code != http.StatusNoContent {
		t.Fatalf("POST /api/v1/_test/backlink-sweep after the sweep at the process's start answered %d %s, want 204", response.Code, response.Body.String())
	}

	swept := rig.sweepRecord(t)
	if !swept.lastStarted.After(start.lastEnded) || !swept.lastEnded.After(swept.lastStarted) ||
		!swept.firstStarted.Equal(start.firstStarted) || !swept.firstEnded.Equal(start.firstEnded) {
		t.Errorf("after the hook the sweep record is %+v, want a last sweep started after the start's ended at %s, and the first pair the start's %s to %s",
			swept, start.lastEnded, start.firstStarted, start.firstEnded)
	}
	ended := rig.lines(t, "dispatch: backlink count sweep ended")
	if len(ended) != 2 {
		t.Fatalf("the sweeps logged %d `sweep ended` lines, want the start's and the hook's", len(ended))
	}
	if hook := ended[1]; hook["issues"] != float64(issues) || hook["marked"] != float64(0) {
		t.Errorf("the hook's sweep ended with %v, want all %d issues compared and none marked", hook, issues)
	}
	if periods := rig.sweepPeriods(t); !slices.Equal(periods, served) {
		t.Errorf("after the hook the sweep's lease records the periods %v, want the start's %v: the hook's sweep serves no period", periods, served)
	}

	rig.pool.fail.Store(true)
	stopped := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/_test/backlink-sweep", nil, "alice")
	rig.pool.fail.Store(false)
	if stopped.Code != http.StatusInternalServerError || responseCode(t, stopped) != "TEST_HOOK_FAILED" {
		t.Errorf("the hook whose sweep stopped answered %d %s, want 500 TEST_HOOK_FAILED", stopped.Code, stopped.Body.String())
	}
	if record := rig.sweepRecord(t); !record.lastEnded.Equal(swept.lastEnded) || !record.lastStarted.After(swept.lastEnded) {
		t.Errorf("after the sweep that stopped the record is %+v, want its start after %s and the hook's end %s kept", record, swept.lastEnded, swept.lastEnded)
	}
}

// TestTheOwedHookAnswersEachKindOfWaitingMark holds GET /api/v1/_test/backlink-owed to each kind of
// mark a count can still wait on, each committed alone over settled counts and deleted after:
// an issue mark of the issue, which another issue's read does not see; a queue row of the
// definition naming the issue; a raw mark in the shared inbox that names the issue only through
// the comment that cites it; and a queue row that names that comment and no issue. Each answers
// {"owed": true}, and with none of them the read answers {"owed": false}. A read that names no
// issue is refused 400 INVALID_QUERY.
func TestTheOwedHookAnswersEachKindOfWaitingMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newBacklinkHookRig(t)
	owed := func(t *testing.T, issue string) bool {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/_test/backlink-owed?issue="+issue, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/_test/backlink-owed?issue=%s answered %d %s, want 200", issue, response.Code, response.Body.String())
		}
		return decodeBody[backlinkOwedState](t, response).Owed
	}
	exec := func(t *testing.T, what, statement string, args ...any) {
		t.Helper()
		if _, err := rig.raw.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	queue := `delete from issue_backlink_mark_queue where definition_id = $1`
	for _, row := range []struct {
		name       string
		insert     string
		insertArgs []any
		remove     string
		removeArgs []any
		othersOwed bool
	}{
		{
			name:       "issue-mark",
			insert:     `insert into issue_backlink_issue_marks (definition_id, issue_key, mark_id, at) values ($1, $2, 0, now())`,
			insertArgs: []any{rig.definition, rig.cited},
			remove:     `delete from issue_backlink_issue_marks where definition_id = $1`,
			removeArgs: []any{rig.definition},
		},
		{
			name:       "queue-row-naming-the-issue",
			insert:     `insert into issue_backlink_mark_queue (definition_id, mark_id, at, issues, nodes) values ($1, 0, now(), array[$2::text], '[]')`,
			insertArgs: []any{rig.definition, rig.cited},
			remove:     queue,
			removeArgs: []any{rig.definition},
			othersOwed: true,
		},
		{
			name:       "raw-mark-in-the-inbox",
			insert:     `insert into issue_backlink_marks (relation, op, issues, nodes) values ('comments', 'update', '{}', jsonb_build_array(jsonb_build_array('comment', $1::text)))`,
			insertArgs: []any{rig.comment},
			remove:     `delete from issue_backlink_marks`,
			othersOwed: true,
		},
		{
			name:       "node-only-queue-row",
			insert:     `insert into issue_backlink_mark_queue (definition_id, mark_id, at, issues, nodes) values ($1, 0, now(), '{}', jsonb_build_array(jsonb_build_array('comment', $2::text)))`,
			insertArgs: []any{rig.definition, rig.comment},
			remove:     queue,
			removeArgs: []any{rig.definition},
			othersOwed: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if owed(t, rig.cited) {
				t.Fatalf("%s is owed a count before the %s was written: the counts are settled", rig.cited, row.name)
			}
			exec(t, "write the "+row.name, row.insert, row.insertArgs...)
			defer exec(t, "delete the "+row.name, row.remove, row.removeArgs...)
			if !owed(t, rig.cited) {
				t.Errorf("with the %s waiting, GET /api/v1/_test/backlink-owed?issue=%s answered owed false", row.name, rig.cited)
			}
			if got := owed(t, rig.bystander); got != row.othersOwed {
				t.Errorf("with the %s waiting, %s, which nothing cites, is owed %t, want %t", row.name, rig.bystander, got, row.othersOwed)
			}
		})
	}
	t.Run("none", func(t *testing.T) {
		for _, issue := range []string{rig.cited, rig.host, rig.bystander} {
			if owed(t, issue) {
				t.Errorf("%s is owed a count with no mark waiting", issue)
			}
		}
	})
	t.Run("no-issue", func(t *testing.T) {
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/_test/backlink-owed", nil, "alice")
		if response.Code != http.StatusBadRequest || responseCode(t, response) != "INVALID_QUERY" {
			t.Errorf("GET /api/v1/_test/backlink-owed with no issue answered %d %s, want 400 INVALID_QUERY", response.Code, response.Body.String())
		}
	})
}
