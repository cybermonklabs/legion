package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// streamStandIn is the Envoy listener in front of the notification stream, as a controller notice
// meets it: every role lookup names ses_controller, live, and a publish is stored under the message
// id of its dedupe key unless the stream holds a message under that id already, which it answers
// as a duplicate and stores nothing (packages/envoy/cmd/listener's ForwardMsgID and KeptMsgID, and
// the stream's 72-hour duplicate window). With maybeStored, the first publish of each key is
// stored and answered 503 maybe_stored, as a listener whose bus did not acknowledge the write.
type streamStandIn struct {
	mu          sync.Mutex
	maybeStored bool
	sent        []controllerRolePublish
	stored      map[string]bool
}

func (s *streamStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if role, ok := strings.CutPrefix(r.URL.Path, "/v1/roles/"); ok && r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(map[string]any{"role": role, "holder": "ses_controller", "last_seen": time.Now().UnixMilli(),
			"holder_state": notify.StateLive, "capabilities": []string{}})
		return
	}
	var published controllerRolePublish
	if body, err := io.ReadAll(r.Body); err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" ||
		json.Unmarshal(body, &published) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.sent = append(s.sent, published)
	if s.stored[published.DedupeKey] {
		_, _ = io.WriteString(w, `{"duplicate":true}`)
		return
	}
	if s.stored == nil {
		s.stored = map[string]bool{}
	}
	s.stored[published.DedupeKey] = true
	if s.maybeStored {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"code":"maybe_stored","error":"envoy: the message bus did not acknowledge the publish; it may have been stored"}`)
		return
	}
	_, _ = io.WriteString(w, `{}`)
}

// publishes is every publish the stand-in was sent, in order, and how many messages the stream
// stored.
func (s *streamStandIn) publishes() ([]controllerRolePublish, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]controllerRolePublish(nil), s.sent...), len(s.stored)
}

// streamOutbox is an outbox over a store of its own, cloned from the package's migrated template,
// with a registered controller, publishing to the stand-in at url.
func streamOutbox(t *testing.T, url string, now func() time.Time) *outbox {
	t.Helper()
	pool := isolatedOutboxPool(t)
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	return &outbox{log: slog.New(slog.NewTextHandler(io.Discard, nil)), pool: pool, dispatchProject: "LEGION", records: record.NewStore(),
		notices: notify.New(url, ""), project: "legion", now: now}
}

// rowReader is what reads one row of the store: a pool of either kind, or a transaction.
type rowReader interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// rowKey is the key outbox row id must go out under: legion-outbox:<id>:<created_at>, its
// created_at as Postgres stored it, in integer microseconds since the epoch. It reads the row, so
// it is called while the row is still queued.
func rowKey(t testing.TB, pool rowReader, id int64) string {
	t.Helper()
	return fmt.Sprintf("legion-outbox:%d:%d", id, rowCreatedAt(t, pool, id).UnixMicro())
}

// rowCreatedAt is outbox row id's created_at as Postgres stored it.
func rowCreatedAt(t testing.TB, pool rowReader, id int64) time.Time {
	t.Helper()
	var createdAt time.Time
	if err := pool.QueryRow(context.Background(), `select created_at from outbox where id = $1`, id).Scan(&createdAt); err != nil {
		t.Fatalf("read the created_at of outbox row %d: %v", id, err)
	}
	return createdAt
}

func keptNoticeKey(t testing.TB, pool *store.Pool, id int64, at time.Time) string {
	t.Helper()
	key := record.OutboxPublishKey(id, at)
	if err := store.KeepPublishedNoticeKey(context.Background(), pool, key); err != nil {
		t.Fatalf("keep the published notice key %s: %v", key, err)
	}
	return key
}

func datedOutboxRow(t *testing.T, issue string, payload record.OutboxPayload, at time.Time) record.OutboxRow {
	t.Helper()
	row := mustOutboxRow(t, issue, payload, at)
	row.CreatedAt = at
	return row
}

// A store made afresh behind the same daemon, or cloned from the same template or backup, counts
// its outbox rows on from the same number, so its first notice to a role has the id the other
// store's first notice had. The listener forwards and keeps a role message under the message id of
// its dedupe key, and the stream drops a second message under one message id inside its 72-hour
// duplicate window, answering it with the first one's copy: a dedupe key that names the row's id
// alone would lose the second store's notice to the first one's. So each notice goes under its row's
// id and its created_at, which Postgres stamped (the rows here take the database's now(), since
// mustOutboxRow gives no created_at), and both are stored.
func TestANoticeOfAReplacedStoreGoesUnderAKeyTheOldStoresRowNeverHad(t *testing.T) {
	t.Parallel()
	stream := &streamStandIn{}
	server := httptest.NewServer(stream)
	t.Cleanup(server.Close)
	clock := time.Now().UTC()
	var ids []int64
	var keys []string
	for _, name := range []string{"the replaced store", "the store made afresh"} {
		runner := streamOutbox(t, server.URL, func() time.Time { return clock })
		enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, clock))
		id := noticeRowID(t, runner.pool)
		ids, keys = append(ids, id), append(keys, rowKey(t, runner.pool, id))
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run the outbox of %s: %v", name, err)
		}
	}
	if ids[0] != ids[1] {
		t.Fatalf("UNKNOWN: the two stores gave their notices ids %d and %d, want one id, the case of a store counting on from it", ids[0], ids[1])
	}
	if keys[0] == keys[1] {
		t.Fatalf("UNKNOWN: the two stores' rows have one created_at, %s, want two: the case tests nothing", keys[0])
	}
	published, stored := stream.publishes()
	if len(published) != 2 {
		t.Fatalf("published %+v, want each store's notice once", published)
	}
	if stored != 2 {
		t.Fatalf("both stores published row %d under the dedupe keys %q and %q, and the stream stored %d: the new store's notice was answered with the old one's copy and dropped",
			ids[0], published[0].DedupeKey, published[1].DedupeKey, stored)
	}
	for i, p := range published {
		if p.DedupeKey != keys[i] {
			t.Fatalf("notice %d went out under %q, want %q, its row's id and created_at", i, p.DedupeKey, keys[i])
		}
	}
}

// A row the outbox runs again, here after the listener stored its first publish and answered it
// 503 maybe_stored, goes out under the key its first attempt had, though the runner's clock moved
// an hour between them: the key is built from the row's stored created_at, never from the clock, so
// the stream drops the retry as a duplicate and the holder receives the notice once.
func TestARetriedRowGoesOutUnderItsFirstKeyAndTheStreamDropsTheRetry(t *testing.T) {
	t.Parallel()
	stream := &streamStandIn{maybeStored: true}
	server := httptest.NewServer(stream)
	t.Cleanup(server.Close)
	clock := time.Now().UTC()
	runner := streamOutbox(t, server.URL, func() time.Time { return clock })
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, clock))
	id := noticeRowID(t, runner.pool)
	key := rowKey(t, runner.pool, id)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the first attempt: %v", err)
	}
	if left := outboxRows(t, runner.pool); left != 1 {
		t.Fatalf("UNKNOWN: %d rows left after the 503, want the row waiting for its retry, so the retry tests nothing", left)
	}
	clock = clock.Add(time.Hour)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the retry: %v", err)
	}
	published, stored := stream.publishes()
	if len(published) != 2 || published[0].DedupeKey != published[1].DedupeKey || stored != 1 {
		t.Fatalf("published %+v and the stream stored %d, want two attempts under one key and one stored copy", published, stored)
	}
	if published[0].DedupeKey != key {
		t.Fatalf("both attempts went out under %q, want %q, the row's id and created_at", published[0].DedupeKey, key)
	}
	if left := outboxRows(t, runner.pool); left != 0 {
		t.Fatalf("%d rows left after the retry the stream answered as a duplicate, want the row finished", left)
	}
}

// Two rows one transaction writes share its now(), so their created_at is one; their ids still
// differ, and so do their keys: both notices are stored.
func TestTwoRowsOfOneTransactionGoOutUnderTwoKeys(t *testing.T) {
	t.Parallel()
	stream := &streamStandIn{}
	server := httptest.NewServer(stream)
	t.Cleanup(server.Close)
	clock := time.Now().UTC()
	runner := streamOutbox(t, server.URL, func() time.Time { return clock })
	if err := store.Transact(context.Background(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range []string{"LEGION-2", "LEGION-3"} {
			if err := runner.records.Enqueue(ctx, tx, mustOutboxRow(t, issue, record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, clock)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("queue two notices in one transaction: %v", err)
	}
	var ids []int64
	var keys []string
	rows, err := runner.pool.Query(context.Background(), `select id from outbox where kind = 'controller_notice' order by id`)
	if err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan a row: %v", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 2 {
		t.Fatalf("UNKNOWN: %d rows queued, want two", len(ids))
	}
	for _, id := range ids {
		keys = append(keys, rowKey(t, runner.pool, id))
	}
	if at := rowCreatedAt(t, runner.pool, ids[0]); !at.Equal(rowCreatedAt(t, runner.pool, ids[1])) {
		t.Fatalf("UNKNOWN: the rows of one transaction have two created_at values, want one: the case tests nothing")
	}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	published, stored := stream.publishes()
	if len(published) != 2 || stored != 2 {
		t.Fatalf("published %+v and the stream stored %d, want both notices stored", published, stored)
	}
	for i, p := range published {
		if p.DedupeKey != keys[i] {
			t.Fatalf("notice %d went out under %q, want %q, its row's id and created_at", i, p.DedupeKey, keys[i])
		}
	}
}

// A store restored from a backup taken after a row was written holds that row again, with its id
// and its created_at. The old store published it already, so the restored store's publish goes out
// under the same key, and the stream drops it as the duplicate it is.
func TestARestoredRowTheOldStorePublishedGoesOutUnderItsKeyAgain(t *testing.T) {
	t.Parallel()
	stream := &streamStandIn{}
	server := httptest.NewServer(stream)
	t.Cleanup(server.Close)
	clock := time.Now().UTC()
	old := streamOutbox(t, server.URL, func() time.Time { return clock })
	enqueueOutbox(t, old.pool, old.records, mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, clock))
	id := noticeRowID(t, old.pool)
	key := rowKey(t, old.pool, id)
	var kind, issue, payload string
	var createdAt time.Time
	if err := old.pool.QueryRow(context.Background(), `select kind, issue, payload::text, created_at from outbox where id = $1`, id).
		Scan(&kind, &issue, &payload, &createdAt); err != nil {
		t.Fatalf("read the row the backup holds: %v", err)
	}
	restored := streamOutbox(t, server.URL, func() time.Time { return clock })
	if _, err := restored.pool.Exec(context.Background(), `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, created_at)
		values ($1, $2, $3, $4::jsonb, 0, $5, '', $6)`, id, kind, issue, payload, clock, createdAt); err != nil {
		t.Fatalf("restore the row: %v", err)
	}
	if _, err := restored.pool.Exec(context.Background(), `select setval('outbox_id_seq', $1)`, id); err != nil {
		t.Fatalf("restore the row's sequence: %v", err)
	}
	for _, runner := range []*outbox{old, restored} {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
	}
	published, stored := stream.publishes()
	if len(published) != 2 || stored != 1 {
		t.Fatalf("published %+v and the stream stored %d, want the row published by each store and stored once", published, stored)
	}
	for i, p := range published {
		if p.DedupeKey != key {
			t.Fatalf("publish %d went out under %q, want %q, the row's id and created_at, which the restore kept", i, p.DedupeKey, key)
		}
	}
}

// A listener reports a forward it could not complete under the dedupe key the publish carried. A
// report of a publish this daemon made before a restart is held again by the runner after it, on
// the same store: the store keeps the key it published under. A report naming the same row's id
// with another time is another store's row of that id, and queues nothing. The copy goes out under
// the key of the row it copies, so a session that did get the forward recognises it.
func TestAReportOfAPublishMadeBeforeARestartIsHeldAgain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	before, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, before, "LEGION-1", supervise.StateWorking, "ses_live")
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: before, project: "legion", now: time.Now}
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", notice, time.Now()))
	id := noticeRowID(t, pool)
	key := rowKey(t, pool, id)
	other := fmt.Sprintf("legion-outbox:%d:%d", id, rowCreatedAt(t, pool, id).UnixMicro()+1)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("publish the notice: %v", err)
	}
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 {
		t.Fatalf("published %+v, want the one notice", delivered)
	}

	after, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, after, "LEGION-1", supervise.StateWorking, "ses_live")
	restarted := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: after, project: "legion", now: time.Now}
	sent := delivered[0]
	report := func(eventID, key string) {
		t.Helper()
		if err := restarted.rehold(context.Background(), laneReport{eventID, "delivery_failed", sent.topic, sent.message, sent.payload, key, "ses_live"}.envelope(t)); err != nil {
			t.Fatalf("rehold the report under %s: %v", key, err)
		}
	}
	report("evt-other-time", other)
	if got := queuedNotices(t, pool); len(got) != 0 {
		t.Fatalf("a report under %s, row %d's id with another time, queued %v; want nothing: it is another store's row", other, id, got)
	}
	report("evt-own", key)
	want := fmt.Sprintf(`LEGION-2 {"kind": "pull-request-missing", "role": "architect", "reason": "no pull request", "resends": 1, "resend_of": %d}`, id)
	if got := queuedNotices(t, pool); len(got) != 1 || got[0] != want {
		t.Fatalf("a report under %s, the key of the publish made before the restart, queued %v; want %s", key, got, want)
	}
	if err := restarted.RunOnce(context.Background()); err != nil {
		t.Fatalf("publish the copy: %v", err)
	}
	if _, delivered = publisher.snapshot(); len(delivered) != 2 || delivered[1].key != key {
		t.Fatalf("published %+v, want the copy after the notice, under %s, the key of the row it copies", delivered, key)
	}
	if delivered[0].key != key {
		t.Fatalf("the notice went out under %q, want %q, its row's id and created_at", delivered[0].key, key)
	}
}

// The controller reads a notice back by the key its delivery named: its row's id and created_at,
// or the row's id alone, the key a release before this one published. A key that names the row's
// id with another time is another store's row of that id, and the daemon published no notice under
// it (NOTICE_NOT_FOUND).
func TestTheControllerReadsANoticeBackByItsKeyAndNotByAnotherTimeOfItsRow(t *testing.T) {
	t.Parallel()
	clock := time.Now().UTC()
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return clock })
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION", record.ControllerNotice{Kind: record.TickNotice, Reason: "Review the next admission batch"}, clock))
	id := noticeRowID(t, runner.pool)
	at := rowCreatedAt(t, runner.pool, id).UnixMicro()
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if published := listener.publishes(); len(published) != 1 {
		t.Fatalf("published %+v, want the notice once", published)
	}
	grants := credential.New(nil)
	grant, err := grants.MintController("ses_controller", 1)
	if err != nil {
		t.Fatal(err)
	}
	handler := api.NewServer("127.0.0.1", 0, api.Options{Pool: runner.pool, Project: "legion", DispatchProject: "LEGION",
		Grants: grants, Now: func() time.Time { return clock }}).Handler
	for _, tc := range []struct {
		name, key string
		want      int
	}{
		{"the row's id and created_at", fmt.Sprintf("legion-outbox:%d:%d", id, at), http.StatusOK},
		{"the row's id alone, a release before", fmt.Sprintf("legion-outbox:%d", id), http.StatusOK},
		{"the row's id with another time", fmt.Sprintf("legion-outbox:%d:%d", id, at+1), http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(api.ControllerNoticeRequest{GrantID: grant.ID, Key: tc.key})
			if err != nil {
				t.Fatal(err)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/legion/v1/controller/notice", bytes.NewReader(body)))
			if response.Code != tc.want {
				t.Fatalf("read the notice under %s: got %d %s, want %d", tc.key, response.Code, response.Body, tc.want)
			}
			if tc.want == http.StatusNotFound {
				var failure api.Failure
				if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil || failure.Code != "NOTICE_NOT_FOUND" {
					t.Fatalf("read the notice under %s: got %s (%v), want NOTICE_NOT_FOUND", tc.key, response.Body, err)
				}
			}
		})
	}
}

// A notice row can retry for most of the stream's 72 hours before a publish of it is forwarded, and
// the listener can report that forward up to 72 hours after it. Each attempt keeps the row's key
// afresh (store.KeepPublishedNoticeKey), so the report finds it kept: here the retry comes 71 hours
// after the first attempt and the report two hours after the retry, 73 hours after the first
// attempt, and the notice is queued again.
func TestAReportOfARetryIsHeldAgainPastItsFirstAttemptsRetention(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now}
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-2", notice, time.Now()))
	key := rowKey(t, pool, row.ID)
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("publish the notice: %v", err)
	}
	moved, err := pool.Exec(context.Background(), `update processed_events set processed_at = processed_at - interval '71 hours'
		where source = 'outbox-notice-published' and event_id = $1`, key)
	if err != nil || moved.RowsAffected() != 1 {
		t.Fatalf("UNKNOWN: moved %d kept keys 71 hours back (%v), want the row's one key, so the retry tests nothing", moved.RowsAffected(), err)
	}
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("publish the notice again: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `update processed_events set processed_at = processed_at - interval '2 hours'
		where source = 'outbox-notice-published'`); err != nil {
		t.Fatalf("move the kept keys two hours back: %v", err)
	}
	_, delivered := publisher.snapshot()
	if len(delivered) != 2 || delivered[0].key != key || delivered[1].key != key {
		t.Fatalf("UNKNOWN: published %+v, want the notice twice under %s, so the report tests nothing", delivered, key)
	}
	sent := delivered[1]
	if err := runner.rehold(context.Background(), laneReport{"evt-retry", "delivery_failed", sent.topic, sent.message, sent.payload, key, "ses_live"}.envelope(t)); err != nil {
		t.Fatalf("rehold the report of the retry: %v", err)
	}
	var hours float64
	if err := pool.QueryRow(context.Background(), `select coalesce(max(extract(epoch from now() - processed_at) / 3600), -1)::float8
		from processed_events where source = 'outbox-notice-published' and event_id = $1`, key).Scan(&hours); err != nil {
		t.Fatalf("read the kept key's age: %v", err)
	}
	want := fmt.Sprintf(`LEGION-2 {"kind": "pull-request-missing", "role": "architect", "reason": "no pull request", "resends": 1, "resend_of": %d}`, row.ID)
	if got := queuedNotices(t, pool); len(got) != 2 || got[1] != want {
		t.Fatalf("the report of the retry's forward queued %v, its key kept %.1f hours before it (-1: not kept); want the row and its copy %s: the retry keeps the key afresh", got, hours, want)
	}
}

// The listener reports each publish it refused because no live session held the role
// (roleholder.IsNoHolderReason), every few hundred milliseconds at hundreds of unheld roles. Such
// a report queues nothing, whichever store published it, so the runner reads nothing of its store
// for it: here the runner's pool is closed before a report under a key with a time, and the report
// is still no error and queues nothing.
func TestAReportOfAPublishTheListenerRefusedReadsNothingOfTheStore(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	raw, err := pgxpool.NewWithConfig(context.Background(), pool.Config())
	if err != nil {
		t.Fatalf("open a second pool on the store: %v", err)
	}
	closed := store.NewPool(raw)
	closed.Close()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	var logged bytes.Buffer
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})), pool: closed,
		dispatchProject: "LEGION", records: record.NewStore(), supervisor: sup, project: "legion", now: time.Now}
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	key := record.OutboxPublishKey(7, time.Now())
	report := laneReport{"evt-unclaimed", "unclaimed", architectTopic(t, "LEGION-1"), "pull-request-missing on LEGION-2", notice, key, ""}
	if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
		t.Fatalf("rehold the report of a publish the listener refused, under %s = %v; want nil: such a report is answered before any read of the store", key, err)
	}
	if got := queuedNotices(t, pool); len(got) != 0 {
		t.Fatalf("the report of a publish the listener refused queued %v; want nothing: its row retries on its own", got)
	}
	if line := logged.String(); !strings.Contains(line, "the listener refused its publish") || !strings.Contains(line, key) {
		t.Fatalf("logged %q; want the debug line of a refused publish, naming %s", line, key)
	}
}

// A report under a key with a time that this store never kept (another store's row of that id,
// or a report later than the 72 hours a key is kept) queues nothing, and writes one debug line
// naming the key, so an operator can find why the notice was not queued again.
func TestAReportUnderAKeyThisStoreNeverKeptQueuesNothingAndSaysSoAtDebug(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	var logged bytes.Buffer
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})), pool: pool,
		dispatchProject: "LEGION", records: record.NewStore(), supervisor: sup, project: "legion", now: time.Now}
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	key := record.OutboxPublishKey(7, time.Now())
	report := laneReport{"evt-unkept", "delivery_failed", architectTopic(t, "LEGION-1"), "pull-request-missing on LEGION-2", notice, key, "ses_live"}
	if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
		t.Fatalf("rehold the report under %s, a key this store never kept = %v; want nil", key, err)
	}
	if got := queuedNotices(t, pool); len(got) != 0 {
		t.Fatalf("the report under %s, a key this store never kept, queued %v; want nothing: it is another store's row", key, got)
	}
	lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "level=DEBUG") || !strings.Contains(lines[0], "not a key this store kept") ||
		!strings.Contains(lines[0], key) {
		t.Fatalf("the report under %s, a key this store never kept, logged %q; want one debug line naming the key and saying it is not a key this store kept",
			key, logged.String())
	}
}

// reportingPublisher is a listener whose forward of each publish fails, and whose report of that
// failure reaches the daemon (rehold) before its answer to the publish does: the report goes over
// core NATS while the publish still waits for its answer. reported is what rehold returned for
// each report.
type reportingPublisher struct {
	holderPublisher
	t        *testing.T
	runner   *outbox
	reported []error
}

func (p *reportingPublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	report := laneReport{"evt-before-the-answer", "delivery_failed", topic, message, unmarked(payload), key, "ses_live"}
	p.reported = append(p.reported, p.runner.rehold(ctx, report.envelope(p.t)))
	return p.holderPublisher.Publish(ctx, topic, message, payload, key)
}

// A listener's report of a failed forward can reach the daemon while the publish it reports still
// waits for its answer. The key is kept before the publish (deliverNotice), so that report finds
// it kept, and the notice is queued again.
func TestAReportThatComesBeforeItsPublishAnswersIsHeldAgain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	publisher := &reportingPublisher{t: t}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now}
	publisher.runner = runner
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-2", notice, time.Now()))
	key := rowKey(t, pool, row.ID)
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("publish the notice: %v", err)
	}
	if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].key != key || len(publisher.reported) != 1 {
		t.Fatalf("UNKNOWN: published %+v with %d reports; want the notice once under %s and its one report, so the order tests nothing",
			delivered, len(publisher.reported), key)
	}
	if err := publisher.reported[0]; err != nil {
		t.Fatalf("rehold the report that came before its publish answered: %v", err)
	}
	want := fmt.Sprintf(`LEGION-2 {"kind": "pull-request-missing", "role": "architect", "reason": "no pull request", "resends": 1, "resend_of": %d}`, row.ID)
	if got := queuedNotices(t, pool); len(got) != 2 || got[1] != want {
		t.Fatalf("the report under %s that came before its publish answered queued %v; want the row and its copy %s: the key is kept before the publish",
			key, got, want)
	}
}

// A report under a key this store never published queues nothing, and so does a report under a
// key kept longer ago than the 72 hours a key is kept (store.PublishedControllerNoticeRetention),
// here 72 hours and a second: the next keep's prune deletes that key. A key kept 71 hours and 59
// minutes ago still reads as kept.
func TestAReportOfAKeyNeverKeptOrKeptPast72HoursQueuesNothingAndThePruneDeletesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now}
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", notice, time.Now()))
	id := noticeRowID(t, pool)
	key := rowKey(t, pool, id)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("publish the notice: %v", err)
	}
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 || delivered[0].key != key {
		t.Fatalf("UNKNOWN: published %+v; want the notice once under %s, so no report tests anything", delivered, key)
	}
	sent := delivered[0]
	report := func(eventID, key string) {
		t.Helper()
		if err := runner.rehold(ctx, laneReport{eventID, "delivery_failed", sent.topic, sent.message, sent.payload, key, "ses_live"}.envelope(t)); err != nil {
			t.Fatalf("rehold the report under %s: %v", key, err)
		}
	}
	backdate := func(key string, age time.Duration) {
		t.Helper()
		moved, err := pool.Exec(ctx, `update processed_events set processed_at = now() - make_interval(secs => $2)
			where source = 'outbox-notice-published' and event_id = $1`, key, age.Seconds())
		if err != nil || moved.RowsAffected() != 1 {
			t.Fatalf("UNKNOWN: moved %d kept keys %s back (%v); want the one key %s, so its age tests nothing", moved.RowsAffected(), age, err, key)
		}
	}
	never := "legion-outbox:999:1797681534774051"
	report("evt-never", never)
	if got := queuedNotices(t, pool); len(got) != 0 {
		t.Fatalf("a report under %s, a key this store never published, queued %v; want nothing", never, got)
	}
	backdate(key, 72*time.Hour+time.Second)
	report("evt-expired", key)
	if got := queuedNotices(t, pool); len(got) != 0 {
		t.Fatalf("a report under %s, kept 72 hours and a second before it, queued %v; want nothing", key, got)
	}
	next := "legion-outbox:1000:1797681534774051"
	if err := store.KeepPublishedNoticeKey(ctx, pool, next); err != nil {
		t.Fatalf("keep the next key %s: %v", next, err)
	}
	var left int
	if err := pool.QueryRow(ctx, `select count(*) from processed_events where source = 'outbox-notice-published' and event_id = $1`, key).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the next keep's prune left %d of the key %s kept 72 hours and a second ago (%v); want it deleted", left, key, err)
	}
	backdate(next, 71*time.Hour+59*time.Minute)
	if kept, err := store.PublishedNoticeKeyKept(ctx, pool, next); err != nil || !kept {
		t.Fatalf("the key %s kept 71 hours and 59 minutes ago reads kept=%t (%v); want kept", next, kept, err)
	}
}
