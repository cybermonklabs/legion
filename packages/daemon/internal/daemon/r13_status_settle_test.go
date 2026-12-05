package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestR13AnAcceptedPlainWriteWithNoIssueKeepsItsCount(t *testing.T) {
	t.Parallel()
	t.Run("seen_sequence", func(t *testing.T) {
		testR13AcceptedPlainWriteWithNoIssue(t, false)
	})
	t.Run("unseen_later_move", func(t *testing.T) {
		testR13AcceptedPlainWriteWithNoIssue(t, true)
	})
}

func testR13AcceptedPlainWriteWithNoIssue(t *testing.T, unseenMove bool) {
	t.Helper()
	const key = "LEGION-843"
	pool := isolatedOutboxPool(t)
	seedRecord(t, pool, record.Issue{Key: key, Status: "todo", DispatchStatus: "triage", LastDispatchSeq: 10, SeenSeq: 10})
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	write := record.OrdinaryStatusWrite("todo", "triage", "")
	write.TracksCount, write.Call, write.ObservedSeq = true, string(intake.ReleaseChildrenCall), 10
	q := queueStatusRow(t, pool, key, write, []intake.Handler{engine})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.SetStatusOwner(ctx, tx, key, q.id, false)
	}); err != nil {
		t.Fatal(err)
	}

	var accepted atomic.Bool
	var readsAfterPatch atomic.Int32
	events := []json.RawMessage{
		issueEvent(key, 11, "comment.created", dispatch.Actor{Kind: "system", ID: "parent-status-rule"},
			map[string]any{"id": "status-change-comment", "body": "Status changed."}),
	}
	if unseenMove {
		events = append(events, issueEvent(key, 12, "issue.updated", dispatch.Actor{Kind: "user", ID: "person"},
			map[string]any{"key": key, "status": "backlog", "changed": []string{"status"}}))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v2/issues/"+key, func(w http.ResponseWriter, _ *http.Request) {
		status, seq := "triage", 10
		if accepted.Load() {
			readsAfterPatch.Add(1)
			status, seq = "todo", 11
			if unseenMove {
				status, seq = "backlog", 12
			}
		}
		fmt.Fprintf(w, `{"key":%q,"project":"LEGION","status":%q,"last_seq":%d}`, key, status, seq)
	})
	mux.HandleFunc("PATCH /api/v1/issues/"+key, func(w http.ResponseWriter, _ *http.Request) {
		accepted.Store(true)
		fmt.Fprint(w, `{}`)
	})
	mux.HandleFunc("GET /api/v1/issues/"+key+"/events", func(w http.ResponseWriter, _ *http.Request) {
		if err := json.NewEncoder(w).Encode(events); err != nil {
			t.Errorf("serve the status events: %v", err)
		}
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	q.runner.dispatch = dispatch.New(server.URL, server.Client().Transport)

	q.run()
	if n := readsAfterPatch.Load(); n != 1 {
		t.Fatalf("GETs after the accepted PATCH = %d, want 1", n)
	}
	got := recordOf(t, pool, records, key)
	if unseenMove {
		if got.Status != "todo" || got.DispatchStatus != "triage" || got.StatusOwner != q.id || !q.queued() || factApplied(t, pool, settledID(q)) {
			t.Fatalf("settled ahead of unseen backlog event: counted %q, Dispatch %q, owner %d, row queued %t", got.Status, got.DispatchStatus, got.StatusOwner, q.queued())
		}
		if got.SeenSeq != 10 || got.LastDispatchSeq != 10 {
			t.Fatalf("unseen backlog event moved the cursors: seen %d, last Dispatch %d, want both 10", got.SeenSeq, got.LastDispatchSeq)
		}
		return
	}
	if got.Status != "todo" || !record.InLegionsWork(got) {
		t.Fatalf("accepted PATCH left %s in %s; want todo in Legion's work", got.Status, got.Phase)
	}
	if got.DispatchStatus != "todo" || got.StatusOwner != 0 || q.queued() {
		t.Fatalf("count did not settle: Dispatch status %q, owner %d, row queued %t", got.DispatchStatus, got.StatusOwner, q.queued())
	}
	if got.SeenSeq != 11 {
		t.Fatalf("settlement did not wait for the read's sequence: seen %d, want 11", got.SeenSeq)
	}
	if got.LastDispatchSeq != 10 {
		t.Fatalf("settlement read applied an event: last Dispatch sequence = %d, want 10", got.LastDispatchSeq)
	}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		written, err := records.StatusCallWritesAfter(ctx, tx, key, 10)
		if len(written) != 0 {
			t.Error("settlement read recorded a write receipt for the caller")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestR13AMatchingReadDoesNotApplyAnUnseenStatusEvent(t *testing.T) {
	t.Parallel()
	const key = "LEGION-843"
	pool := isolatedOutboxPool(t)
	seedRecord(t, pool, record.Issue{Key: key, Status: "testing", DispatchStatus: "in_progress", LastDispatchSeq: 10, SeenSeq: 10})
	write := record.OrdinaryStatusWrite("testing", "in_progress", "")
	write.TracksCount = true
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	offered := false
	probe := outboxReplyRace{outboxFactHandler: &outboxFactHandler{}, move: func() { offered = true }}
	q := queueStatusRow(t, pool, key, write, []intake.Handler{probe, engine})
	shown := dispatch.Issue{Key: key, Status: "testing", LastSeq: 12}
	q.runner.dispatch = &fencedDispatch{events: []json.RawMessage{
		issueEvent(key, 11, "issue.updated", dispatch.Actor{Kind: "user", ID: "person"}, map[string]any{"key": key, "status": "backlog", "changed": []string{"status"}}),
		issueEvent(key, 12, "issue.updated", dispatch.Actor{Kind: "user", ID: "person"}, map[string]any{"key": key, "status": "testing", "changed": []string{"status"}}),
	}}
	row := record.OutboxRow{ID: q.id, Issue: key}
	err := q.runner.applyOwnStatus(t.Context(), row, write, shown, false)
	if offered {
		t.Fatal("matching read offered a synthetic status write to intake")
	}
	if err == nil {
		t.Fatal("matching read settled while the person's status events were still unapplied")
	}
	got, err := q.runner.recordedIssue(t.Context(), key)
	if err != nil || got == nil || got.LastDispatchSeq != 10 {
		t.Fatalf("matching read moved the event cursor: record=%+v err=%v", got, err)
	}
}

func TestR13AnOptionAnswerWaitsForItsSkippedStepEvent(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-843", "LEGION-844"
	pool := isolatedOutboxPool(t)
	seedRecords(t, pool, map[string]int64{root: 10, child: 10})
	write := record.OrdinaryStatusWrite("icebox", "in_progress", "")
	write.TracksCount, write.IncludeChildren = true, true
	moved := []record.MovedStatus{{Issue: child, Status: "icebox"}}
	write.Moved = &moved
	q := queueStatusRow(t, pool, root, write, nil)
	q.runner.dispatch = &fencedDispatch{events: []json.RawMessage{
		issueEvent(child, 11, "issue.updated", dispatch.Actor{Kind: "user", ID: "person"}, map[string]any{"key": child, "status": "in_progress"}),
		issueEvent(child, 12, "issue.updated", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(child)}, map[string]any{"key": child, "status": "icebox", "changed": []string{"status"}}),
	}}
	row := record.OutboxRow{ID: q.id, Issue: root}
	entries := []dispatch.StatusChangeEntry{
		{Key: child, Issue: &dispatch.Issue{Key: child, Status: "icebox", LastSeq: 12}, PreviousLastSeq: 11},
		{Key: root, Issue: &dispatch.Issue{Key: root, Status: "in_progress", LastSeq: 10}},
	}
	if err := q.runner.applyEntries(t.Context(), row, "option", write, entries); err != nil {
		t.Fatal(err)
	}
	if err := q.runner.settleCounts(t.Context(), row, write, entries, true, nil); err == nil {
		t.Fatal("option answer settled a child ahead of the events the reply could not apply")
	}
}

func TestR13AnUnwrittenPhaseRestoresTheRecordedDispatchStatus(t *testing.T) {
	t.Parallel()
	const key = "LEGION-843"
	pool := isolatedOutboxPool(t)
	seedRecord(t, pool, record.Issue{Key: key, Status: "testing", DispatchStatus: "reviewing", LastDispatchSeq: 10, SeenSeq: 10})
	write := record.OrdinaryStatusWrite("testing", "in_progress", "")
	write.TracksCount = true
	write.DispatchStatus = "in_progress"
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	q := queueStatusRow(t, pool, key, write, []intake.Handler{engine})
	d := &fencedDispatch{outboxDispatch: q.client.outboxDispatch}
	d.issue.Status, d.issue.LastSeq = "icebox", 11
	event := issueEvent(key, 11, "issue.updated", dispatch.Actor{Kind: "user", ID: "person"}, map[string]any{
		"key": key, "title": key, "status": "icebox", "rank": "U", "resolved_repo": "acme/widgets",
		"changed": []string{"status"}, "labels": []string{"legion"},
	})
	d.events = []json.RawMessage{event}
	q.runner.dispatch = d
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.SetStatusOwner(ctx, tx, key, q.id, false)
	}); err != nil {
		t.Fatal(err)
	}
	q.run()
	got, err := q.runner.recordedIssue(t.Context(), key)
	if err != nil || got == nil || got.Status != "reviewing" || got.StatusOwner != 0 ||
		got.LastDispatchSeq != 10 || q.queued() || len(d.statuses) != 0 {
		t.Fatalf("unwritten phase did not restore the observed Dispatch status before its unseen event: record=%+v err=%v writes=%v", got, err, d.statuses)
	}
	fact, _, err := intake.DecodeDispatchEvent("LEGION", key, event)
	if err != nil {
		t.Fatal(err)
	}
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	if result, err := intake.ApplyFact(t.Context(), pool, "dispatch", "dispatch-1011", fact, engine, admission); err != nil || result.Refusal != nil {
		t.Fatalf("apply the postponed event: %+v, %v", result.Refusal, err)
	}
	final := recordOf(t, pool, records, key)
	if final.Status != d.issue.Status || final.DispatchStatus != d.issue.Status || final.LastDispatchSeq != d.issue.LastSeq {
		t.Fatalf("after the event the record is %s/%s at %d, want Dispatch's %s at %d",
			final.Status, final.DispatchStatus, final.LastDispatchSeq, d.issue.Status, d.issue.LastSeq)
	}
}

func TestR13AConfirmedStatusWriteExpiresOlderDroppedRequests(t *testing.T) {
	t.Parallel()
	for _, echoFirst := range []bool{false, true} {
		name := "reply before echo"
		if echoFirst {
			name = "echo before reply"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testConfirmedReplayExpiry(t, echoFirst)
		})
	}
}

func testConfirmedReplayExpiry(t *testing.T, echoFirst bool) {
	t.Helper()
	const key = "LEGION-843"
	pool := isolatedOutboxPool(t)
	seq, status := int64(10), "in_progress"
	if echoFirst {
		seq, status = 11, "testing"
	}
	seedRecord(t, pool, record.Issue{Key: key, Status: "testing", DispatchStatus: status, LastDispatchSeq: seq, SeenSeq: seq})
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	write := record.OrdinaryStatusWrite("testing", "in_progress", "")
	write.TracksCount = true
	q := queueStatusRow(t, pool, key, write, []intake.Handler{engine})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.SetStatusOwner(ctx, tx, key, q.id, false); err != nil {
			return err
		}
		return records.SetStatusReplay(ctx, tx, key, &record.StatusReplay{Row: q.id, Write: write,
			Pending: map[int64]record.StatusObservation{999: {MovedStatus: record.MovedStatus{Issue: key, Status: "reviewing"}, Seq: 10}},
		})
	}); err != nil {
		t.Fatal(err)
	}
	row := record.OutboxRow{ID: q.id, Issue: key}
	written := dispatch.Issue{Key: key, Status: "testing", LastSeq: 11}
	if err := q.runner.applyOwnWrite(t.Context(), row, write, written); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		replay, err := records.StatusReplay(ctx, tx, key)
		if err == nil && replay != nil {
			t.Errorf("confirmed newer write left an older request pending: %+v", replay)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestR13NoRouteKeepsTheKeyButOnlyAmbiguousSendsCanLand(t *testing.T) {
	t.Parallel()
	const key = "LEGION-41"
	noRoute := keyAnswer{file: "status_change_no_route.http"}
	for _, ambiguous := range []bool{false, true} {
		name := "no handler ran"
		script := []keyAnswer{noRoute, noRoute}
		if ambiguous {
			name = "an earlier send may still commit"
			script[0] = keyAnswer{err: &dispatch.Error{Status: 502, Message: "Bad Gateway"}}
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := newOptionRow(t, key, script...)
			q.run()
			q.run()
			q.wantKeys(1, 1, 1)
			if err := store.Transact(t.Context(), q.pool, func(ctx context.Context, tx pgx.Tx) error {
				dropped, err := q.runner.records.DropStatusWrites(ctx, tx, key)
				if err != nil {
					return err
				}
				if len(dropped) != 1 || (dropped[0].SentAfter != nil) != ambiguous {
					t.Errorf("drop retained the wrong replay fence: %+v (ambiguous=%t)", dropped, ambiguous)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type refusalAheadOfEvent struct {
	*keyRuleDispatch
	event json.RawMessage
}

func (d *refusalAheadOfEvent) IssueRow(context.Context, string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	shown := d.issue
	if len(d.sent) != 0 {
		shown.LastSeq++
	}
	return shown, nil
}

func (d *refusalAheadOfEvent) EventsAfter(_ context.Context, _ string, after int64) ([]json.RawMessage, error) {
	if after < 11 {
		return []json.RawMessage{d.event}, nil
	}
	return nil, nil
}

func TestR13ARefusalWaitingForAnEventReusesItsKey(t *testing.T) {
	t.Parallel()
	const key = "LEGION-41"
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	seedRecord(t, pool, record.Issue{Key: key, Status: "backlog", DispatchStatus: "in_progress", LastDispatchSeq: 10, SeenSeq: 10})
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	write := record.OrdinaryStatusWrite("backlog", "in_progress", "")
	write.IncludeChildren, write.TracksCount, write.Controller = true, true, true
	write.Call, write.ObservedSeq = string(intake.SetStatusCall), 10
	q := queueStatusRow(t, pool, key, write, []intake.Handler{engine},
		refusedForGood, keyAnswer{file: "status_change_include_children.http"})
	d := &refusalAheadOfEvent{keyRuleDispatch: q.client, event: issueEvent(
		key, 11, "issue.updated", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)},
		map[string]any{"key": key, "status": "in_progress", "title": key, "rank": "U", "resolved_repo": "acme/widgets", "labels": []string{"legion"}},
	)}
	q.runner.dispatch = d
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.SetStatusOwner(ctx, tx, key, q.id, false)
	}); err != nil {
		t.Fatal(err)
	}
	q.run()
	if got := recordOf(t, pool, records, key); !q.queued() || got.StatusOwner != q.id || got.Status != "backlog" || factApplied(t, pool, settledID(q)) {
		t.Fatalf("the refusal must wait for the earlier event with its count still owned, got status=%s owner=%d", got.Status, got.StatusOwner)
	}
	fact, _, err := intake.DecodeDispatchEvent("LEGION", key, d.event)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "dispatch-1011", fact, engine); err != nil {
		t.Fatal(err)
	}
	q.run()
	keys := q.client.keys()
	if len(keys) != 2 || keys[0] != q.key(1) || keys[1] != keys[0] || len(q.client.script) != 1 {
		t.Fatalf("retry sent a new request key instead of replaying the refusal: keys=%v unsent successes=%d", keys, len(q.client.script))
	}
	if got := recordOf(t, pool, records, key); q.queued() || got.StatusOwner != 0 || got.Status != "in_progress" || !factApplied(t, pool, settledID(q)) {
		t.Fatalf("the recorded refusal did not settle after the event: status=%s owner=%d row queued=%t", got.Status, got.StatusOwner, q.queued())
	}
	var notices int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue=$1 and kind='controller_notice'
		and payload->>'kind' = 'message-refused'`, key).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	if notices != 1 {
		t.Fatalf("refusal queued %d controller notices, want one", notices)
	}
}

type unlinkGateDispatch struct {
	outboxDispatch
	rows  map[string]dispatch.Issue
	reads []string
}

func (d *unlinkGateDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.reads = append(d.reads, key)
	if issue, ok := d.rows[key]; ok {
		return issue, nil
	}
	return dispatch.Issue{}, fmt.Errorf("unexpected read of %s", key)
}

func TestR13KeptUnlinkConfirmsOnlyDetachedGates(t *testing.T) {
	t.Parallel()
	const root, answered, skipped, alreadyDetached = "LEGION-41", "LEGION-42", "LEGION-43", "LEGION-44"
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	parent := root
	seedRecord(t, pool, record.Issue{Key: root, Status: "backlog", DispatchStatus: "backlog", LastDispatchSeq: 10, SeenSeq: 10})
	for _, key := range []string{answered, skipped, alreadyDetached} {
		seedRecord(t, pool, record.Issue{Key: key, Parent: &parent, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 10, SeenSeq: 10})
	}
	write := record.OrdinaryStatusWrite("backlog", "in_progress", "")
	write.UnlinkChildren, write.TracksCount = true, true
	q := queueStatusRow(t, pool, root, write, []intake.Handler{engine})
	d := &unlinkGateDispatch{rows: map[string]dispatch.Issue{
		skipped:         {Key: skipped, Status: "done", Parent: &parent},
		alreadyDetached: {Key: alreadyDetached, Status: "in_progress"},
	}}
	q.runner.dispatch = d
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.MarkProvisionalGates(ctx, tx, []string{answered, skipped, alreadyDetached}, q.id)
	}); err != nil {
		t.Fatal(err)
	}
	entries := []dispatch.StatusChangeEntry{
		{Key: answered, Issue: &dispatch.Issue{Key: answered, Status: "in_progress", LastSeq: 11}},
		{Key: root, Issue: &dispatch.Issue{Key: root, Status: "backlog", LastSeq: 10}},
	}
	if err := q.runner.settleCounts(ctx, record.OutboxRow{ID: q.id, Issue: root}, write, entries, true, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(d.reads, []string{skipped, alreadyDetached}) {
		t.Fatalf("settlement read %v, want only the issues omitted from the response", d.reads)
	}
	for _, key := range []string{answered, skipped, alreadyDetached} {
		got := recordOf(t, pool, records, key)
		if got.HoldsGate != (key != skipped) || got.GateMarkOwner != 0 {
			t.Errorf("gate on %s holds=%t owner=%d; want permanent only on detached issues", key, got.HoldsGate, got.GateMarkOwner)
		}
	}
}
