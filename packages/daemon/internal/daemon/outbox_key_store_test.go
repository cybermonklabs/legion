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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/credential"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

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

func (s *streamStandIn) publishes() ([]controllerRolePublish, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]controllerRolePublish(nil), s.sent...), len(s.stored)
}

func streamOutbox(t *testing.T, url string, now func() time.Time) *outbox {
	t.Helper()
	pool := isolatedOutboxPool(t)
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	return &outbox{log: slog.New(slog.NewTextHandler(io.Discard, nil)), pool: pool, dispatchProject: "LEGION", records: record.NewStore(),
		notices: notify.New(url, ""), project: "legion", now: now}
}

type rowReader interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func rowKey(t testing.TB, pool rowReader, id int64) string {
	t.Helper()
	return fmt.Sprintf("legion-outbox:%d:%d", id, rowCreatedAt(t, pool, id).UnixMicro())
}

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
	moved, err := pool.Exec(context.Background(), `update processed_events set processed_at = processed_at - interval '167 hours'
		where source = 'outbox-notice-published' and event_id = $1`, key)
	if err != nil || moved.RowsAffected() != 1 {
		t.Fatalf("UNKNOWN: moved %d kept keys 167 hours back (%v), want the row's one key, so the retry tests nothing", moved.RowsAffected(), err)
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

// A notice row a refusal held goes out again under its key with the count of its refusals after
// it (record.AfterRefusals), and the daemon keeps that key before the publish
// (store.KeepPublishedNoticeKey), so the listener's report of a failed forward of that attempt
// finds its row: the notice is queued again, and the copy goes out under that same key. The
// control is a report under a key of the row that no attempt sent, a count of refusals the row
// never met: no publish of this store's, so it queues nothing.
func TestAReportOfAnAttemptAfterARefusalFindsItsRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	listener := newListenerStandIn(t, 0, "")
	service := listener.answersAsRoleService(refusedUnclaimed)
	runner, id, _ := queueWorkingArchitectsNotice(t, listener)
	first := publishKey(t, runner.pool, id)
	retried := record.AfterRefusals(first, 1)
	runRowAt(t, runner, id, 0)
	service.holderTakes()
	runRowAt(t, runner, id, 5*time.Minute)
	if keys := publishedKeys(listener); len(keys) != 2 || keys[1] != retried || !slices.Equal(service.takenKeys(), []string{retried}) {
		t.Fatalf("UNKNOWN: publishes under %v, the holder took %v; want the attempt after the refusal delivered under %s, so the report tests nothing",
			keys, service.takenKeys(), retried)
	}
	sent := listener.publishes()[1]
	report := func(eventID, key string) {
		t.Helper()
		if err := runner.rehold(ctx, laneReport{eventID, "delivery_failed", sent.Topic, sent.Message, json.RawMessage(*sent.Payload), key, "ses_live"}.envelope(t)); err != nil {
			t.Fatalf("rehold the report under %s: %v", key, err)
		}
	}
	never := record.AfterRefusals(first, 2)
	report("evt-never-sent", never)
	if got := queuedNotices(t, runner.pool); len(got) != 0 {
		t.Fatalf("a report under %s, a count of refusals row %d never met, queued %v; want nothing: no attempt sent that key", never, id, got)
	}
	service.forwardFailed(retried)
	report("evt-retried", retried)
	got := queuedNotices(t, runner.pool)
	if len(got) != 1 || !strings.Contains(got[0], fmt.Sprintf(`"resend_of": %d`, id)) {
		t.Fatalf("a report under %s, the key of the attempt after the refusal, queued %v; want the copy of row %d", retried, got, id)
	}
	runRowAt(t, runner, noticeRowID(t, runner.pool), time.Hour)
	if keys := publishedKeys(listener); len(keys) != 3 || keys[2] != retried {
		t.Fatalf("publishes under %v; want the copy under %s, the key of the forward that failed", keys, retried)
	}
}

// A controller notice its listener answered 404 holder_lapsed waits for its holder, and once the
// holder is back the retry goes out under the row's key with the count of the refusal after it,
// and is delivered. The controller reads the notice back by the key its delivery named, and by the
// key of the refused attempt, both keys of the row. The control is a key the daemon's parse
// refuses (record.ParseOutboxKey): a count after a key of the row's id alone, and a count of 0,
// each answered 400 INVALID_KEY.
func TestTheControllerReadsBackANoticeDeliveredAfterARefusalByItsDeliverysKey(t *testing.T) {
	t.Parallel()
	listener := newListenerStandIn(t, 0, "")
	for _, gap := range incompleteSavedPublicationCases {
		for _, callerHasPin := range []bool{false, true} {
			t.Run("an incomplete saved publication, "+gap.name+", caller has pin "+fmt.Sprint(callerHasPin), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				listener := newListenerStandIn(t, 0, "")
				listener.answersAsRoleService(answeredTaken).holderTakes()
				runner, id, _ := queueControllerNotice(t, listener)
				savedKey := fmt.Sprintf("legion-outbox:%d:%d", id, rowCreatedAt(t, runner.pool, id).Add(-time.Hour).UnixMicro())
				first := record.FirstPublish{DedupeKey: savedKey, Message: "the saved controller summary",
					Payload: fmt.Sprintf(`{"reason":%q,"kind":"held","role":"tester","phase":"testing","origin":"daemon","class":"escalation","key":%q}`,
						gap.sentinel, savedKey)}
				row, saved := claimIncompleteSavedPublication(t, runner, id, first, gap, callerHasPin)
				executed := runner.execute(ctx, row)
				runner.settle(ctx, row, executed)
				if sent := listener.publishes(); len(sent) != 0 {
					t.Errorf("the controller's incomplete saved publication sent %+v; want no HTTP publication", sent)
				}
				wantIncompleteSavedPublicationHeld(t, runner, row, saved, gap, 0)
				if retained, ok, err := store.PublishedControllerNotice(ctx, runner.pool, runner.dispatchProject, id, runner.now()); err != nil || ok {
					t.Errorf("the controller can read retained publication %+v, found %t (%v); want none for the incomplete saved record", retained, ok, err)
				}
			})
		}
	}
	for _, callerHasPin := range []bool{false, true} {
		t.Run("a saved publication, caller has pin "+fmt.Sprint(callerHasPin), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			listener := newListenerStandIn(t, 0, "")
			listener.answersAsRoleService(answeredTaken).holderTakes()
			runner, id, _ := queueControllerNotice(t, listener)
			row := claimedRow(t, runner, id)
			derived := fmt.Sprintf("legion-outbox:%d:%d", id, row.CreatedAt.UnixMicro())
			savedKey := fmt.Sprintf("legion-outbox:%d:%d", id, row.CreatedAt.Add(-time.Hour).UnixMicro())
			notice := record.ControllerNotice{Kind: "held", Role: claim.RoleTester, Phase: phase.Testing, Reason: "the saved controller instructions"}
			marked := markedNotice{Notice: record.Notice(notice), Origin: noticeOrigin, Class: record.ClassEscalation, Key: savedKey}
			payload, err := json.Marshal(marked)
			if err != nil {
				t.Fatal(err)
			}
			first := record.FirstPublish{Message: "the saved controller summary", Payload: string(payload), DedupeKey: savedKey}
			if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := runner.records.KeepFirstPublish(ctx, tx, id, row.LeaseToken, first, nil)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if callerHasPin {
				row.FirstPublish = &first
			}
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("publish with the complete stored pin: %v", err)
			}
			sent := listener.publishes()
			if len(sent) != 1 || sent[0].DedupeKey != savedKey || sent[0].Message != first.Message ||
				sent[0].Payload == nil || *sent[0].Payload != first.Payload {
				t.Fatalf("HTTP publication %+v, want saved key %s, message %q and payload %s", sent, savedKey, first.Message, first.Payload)
			}
			retained, ok, err := store.PublishedControllerNotice(ctx, runner.pool, runner.dispatchProject, id, runner.now())
			if err != nil || !ok || retained.Key != savedKey {
				t.Fatalf("retained publication %+v, found %t (%v), want saved key %s", retained, ok, err, savedKey)
			}
			requireSameJSONB(t, runner.pool, retained.Payload, []byte(first.Payload))
			var encoded []byte
			if err := runner.pool.QueryRow(ctx, `select first_publish from outbox where id = $1`, id).Scan(&encoded); err != nil {
				t.Fatal(err)
			}
			var kept record.FirstPublish
			if err := json.Unmarshal(encoded, &kept); err != nil || kept != first {
				t.Fatalf("stored pin %s (%v), want the unchanged complete publication %+v", encoded, err, first)
			}
			grants := credential.New(nil)
			grant, err := grants.MintController("ses_controller", 1)
			if err != nil {
				t.Fatal(err)
			}
			handler := api.NewServer("127.0.0.1", 0, api.Options{Pool: runner.pool, Project: "legion", DispatchProject: "LEGION",
				Grants: grants, Now: runner.now}).Handler
			for _, tc := range []struct {
				key  string
				want int
			}{{savedKey, http.StatusOK}, {derived, http.StatusNotFound}} {
				body, err := json.Marshal(api.ControllerNoticeRequest{GrantID: grant.ID, Key: tc.key})
				if err != nil {
					t.Fatal(err)
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/controller/notice", bytes.NewReader(body)))
				if response.Code != tc.want {
					t.Fatalf("read under %s: got %d %s, want %d", tc.key, response.Code, response.Body, tc.want)
				}
				if tc.want == http.StatusOK {
					var read api.ControllerNoticeResponse
					if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
						t.Fatal(err)
					}
					if read.Issue != row.Issue {
						t.Fatalf("read-back issue %q, want saved publication's issue %q", read.Issue, row.Issue)
					}
					requireSameJSONB(t, runner.pool, read.Notice, []byte(first.Payload))
				}
			}
		})
	}
	service := listener.answersAsRoleService(refusedLapsed)
	runner, id, _ := queueControllerNotice(t, listener)
	first := publishKey(t, runner.pool, id)
	delivered := record.AfterRefusals(first, 1)
	runRowAt(t, runner, id, 0)
	service.holderTakes()
	runRowAt(t, runner, id, 5*time.Minute)
	if keys := publishedKeys(listener); len(keys) != 2 || keys[1] != delivered {
		t.Fatalf("UNKNOWN: publishes under %v, want the retry after the refusal under %s, so the read-back tests nothing", keys, delivered)
	}
	grants := credential.New(nil)
	grant, err := grants.MintController("ses_controller", 1)
	if err != nil {
		t.Fatal(err)
	}
	clock := runner.now()
	handler := api.NewServer("127.0.0.1", 0, api.Options{Pool: runner.pool, Project: "legion", DispatchProject: "LEGION",
		Grants: grants, Now: func() time.Time { return clock }}).Handler
	for _, tc := range []struct {
		name, key string
		want      int
		code      string
	}{
		{"the key of the delivery", delivered, http.StatusOK, ""},
		{"the key of the refused attempt", first, http.StatusOK, ""},
		{"control: a count of refusals after the row's id alone", record.AfterRefusals(record.OutboxKey(id), 1), http.StatusBadRequest, "INVALID_KEY"},
		{"control: a count of 0", first + ":r0", http.StatusBadRequest, "INVALID_KEY"},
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
			if tc.code != "" {
				var failure api.Failure
				if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil || failure.Code != tc.code {
					t.Fatalf("read the notice under %s: got %s (%v), want %s", tc.key, response.Body, err, tc.code)
				}
				return
			}
			var read api.ControllerNoticeResponse
			if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
				t.Fatalf("decode the read-back under %s: %v", tc.key, err)
			}
			var marked struct {
				Kind string `json:"kind"`
				Key  string `json:"key"`
			}
			if err := json.Unmarshal(read.Notice, &marked); err != nil || read.Issue != "LEGION-2" || marked.Kind != "held" || marked.Key != delivered {
				t.Fatalf("read the notice under %s: %+v (%v); want LEGION-2's held notice as its delivery under %s carried it", tc.key, read, err, delivered)
			}
		})
	}
}
