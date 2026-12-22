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

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
// the stream's 72-hour duplicate window). A confirmed failure stores nothing; a maybe_stored
// answer instead loses the acknowledgement of a stored copy.
type streamStandIn struct {
	mu          sync.Mutex
	at          time.Time
	failFirst   bool
	maybeStored bool
	sent        []controllerRolePublish
	stored      map[string]bool
}

func (s *streamStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if role, ok := strings.CutPrefix(r.URL.Path, "/v1/roles/"); ok && r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(map[string]any{"role": role, "holder": coreController, "last_seen": s.at.UnixMilli(),
			"holder_state": notify.StateLive, "capabilities": []string{}})
		return
	}
	var published struct {
		controllerRolePublish
		SourceSession string `json:"source_session"`
		KeepFor       string `json:"keep_for"`
		Handoff       *bool  `json:"handoff"`
	}
	if body, err := io.ReadAll(r.Body); err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" ||
		json.Unmarshal(body, &published) != nil || published.Keep == nil || !*published.Keep || published.KeepFor == "" ||
		published.SourceSession != "legion-daemon:LEGION" || published.Handoff == nil || *published.Handoff {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"want a kept role publish from the daemon"}`)
		return
	}
	s.sent = append(s.sent, published.controllerRolePublish)
	if s.failFirst && len(s.sent) == 1 {
		w.WriteHeader(http.StatusGatewayTimeout)
		_, _ = fmt.Fprintf(w, `{"reason":"delivery_failed","holder":%q,"error":"the forward was not stored"}`, coreController)
		return
	}
	duplicate := s.stored[published.DedupeKey]
	if !duplicate {
		if s.stored == nil {
			s.stored = map[string]bool{}
		}
		s.stored[published.DedupeKey] = true
		if s.maybeStored {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"code":"maybe_stored","error":"envoy: the message bus did not acknowledge the publish; it may have been stored"}`)
			return
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"topic": published.Topic, "dedupe_key": published.DedupeKey,
		"holder": coreController, "holder_state": notify.StateLive, "duplicate": duplicate})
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
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", coreController)
	return &outbox{log: slog.New(slog.NewTextHandler(io.Discard, nil)), pool: pool, dispatchProject: "LEGION", records: record.NewStore(),
		notices: notify.New(url, "").WithSourceSession(dispatch.DaemonSession("LEGION")), project: "legion",
		now: now, coreNow: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint}
}

func outboxKeyTestTime() time.Time {
	return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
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

// keptNoticeKey seeds the publication mark written by the pre-receipt daemon.
func keptNoticeKey(t testing.TB, pool *store.Pool, id int64, at time.Time) string {
	t.Helper()
	key := record.OutboxPublishKey(id, at)
	if _, err := pool.Exec(context.Background(), `insert into processed_events (source, event_id)
		values ('outbox-notice-published', $1)`, key); err != nil {
		t.Fatalf("seed the legacy publication mark for %s: %v", key, err)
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
	clock := outboxKeyTestTime()
	stream := &streamStandIn{at: clock}
	server := httptest.NewServer(stream)
	t.Cleanup(server.Close)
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

// A confirmed failed send is retried under the row's persisted key even after the runner's clock
// moves. A maybe_stored answer instead holds the row for a receipt without publishing it again.
func TestARetryAfterAConfirmedFailureUsesTheOriginalKey(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		uncertain  bool
		sends      int
		firstStore int
	}{
		{name: "confirmed failure", sends: 2},
		{name: "ambiguous answer", uncertain: true, sends: 1, firstStore: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock := outboxKeyTestTime()
			stream := &streamStandIn{at: clock, failFirst: !c.uncertain, maybeStored: c.uncertain}
			server := httptest.NewServer(stream)
			t.Cleanup(server.Close)
			runner := streamOutbox(t, server.URL, func() time.Time { return clock })
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, clock))
			id := noticeRowID(t, runner.pool)
			key := rowKey(t, runner.pool, id)
			left := func() int {
				return outboxRowsOfKind(t, runner.pool, "LEGION-2", record.OutboxKindControllerNotice)
			}
			runOnce(t, runner)
			sent, stored := stream.publishes()
			if len(sent) != 1 || sent[0].DedupeKey != key || stored != c.firstStore || left() != 1 {
				t.Fatalf("first attempt sent %+v, stored %d and left %v; want one send under %s, %d stored and the row still owed",
					sent, stored, standingRows(t, runner.pool), key, c.firstStore)
			}

			clock = clock.Add(time.Minute)
			runOnce(t, runner)
			sent, stored = stream.publishes()
			if len(sent) != c.sends || stored != 1 {
				t.Fatalf("sent %+v and stored %d; want %d sends and one stored notice", sent, stored, c.sends)
			}
			for _, p := range sent {
				if p.DedupeKey != key {
					t.Fatalf("sent under %q, want the original key %q", p.DedupeKey, key)
				}
			}
			if n := left(); n != 1 {
				t.Fatalf("%d controller notice rows left before a receipt, want the original row still owed", n)
			}
			takePublishedNotice(t, runner, outboxPublish{topic: sent[0].Topic, key: key}, clock)
			runOnce(t, runner)
			if sent, stored := stream.publishes(); len(sent) != c.sends || stored != 1 || left() != 0 {
				t.Fatalf("after the receipt, sent %+v, stored %d and left %v; want no more sends and the row finished",
					sent, stored, standingRows(t, runner.pool))
			}
		})
	}
}

// Two rows one transaction writes share its now(), so their created_at is one; their ids still
// differ, and so do their keys: both notices are stored.
func TestTwoRowsOfOneTransactionGoOutUnderTwoKeys(t *testing.T) {
	t.Parallel()
	twoNoticesWithOneCreatedAt(t, false)
}

func TestTwoRowsFromSeparateTransactionsWithOneCreatedAtGoOutUnderTwoKeys(t *testing.T) {
	t.Parallel()
	twoNoticesWithOneCreatedAt(t, true)
}

func twoNoticesWithOneCreatedAt(t *testing.T, separate bool) {
	t.Helper()
	clock := outboxKeyTestTime()
	stream := &streamStandIn{at: clock}
	server := httptest.NewServer(stream)
	t.Cleanup(server.Close)
	runner := streamOutbox(t, server.URL, func() time.Time { return clock })
	payload := record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}
	if separate {
		// Simulate separate transactions whose writes have the same timestamp.
		for _, issue := range []string{"LEGION-2", "LEGION-3"} {
			enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, issue, payload, clock))
		}
	} else if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range []string{"LEGION-2", "LEGION-3"} {
			if err := runner.records.Enqueue(ctx, tx, mustOutboxRow(t, issue, payload, clock)); err != nil {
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
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Fatalf("queued the notices under %v, want two distinct ids", ids)
	}
	for _, id := range ids {
		keys = append(keys, rowKey(t, runner.pool, id))
	}
	if at := rowCreatedAt(t, runner.pool, ids[0]); !at.Equal(rowCreatedAt(t, runner.pool, ids[1])) {
		t.Fatalf("the two rows have different created_at values, want one so only the ids distinguish their keys")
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
	clock := outboxKeyTestTime()
	stream := &streamStandIn{at: clock}
	server := httptest.NewServer(stream)
	t.Cleanup(server.Close)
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
	if restoredKey := rowKey(t, restored.pool, id); restoredKey != key {
		t.Fatalf("restored the row under %q, want the saved identity %q", restoredKey, key)
	}
	runOnce(t, old)
	clock = clock.Add(time.Minute)
	runOnce(t, restored)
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

// A receipt for the publish from before a restart takes the original owed notice. A receipt
// naming the same row number with a different creation time cannot take it.
func TestAnExactReceiptTakesTheNoticeAfterARestart(t *testing.T) {
	t.Parallel()
	clock := outboxKeyTestTime()
	now := func() time.Time { return clock }
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	publisher := &holderPublisher{}
	publisher.holdBy(func() string { return "ses_live" })
	newRunner := func() *outbox {
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
		return &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: record.NewStore(), notices: publisher,
			supervisor: sup, project: "legion", now: now, coreNow: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint}
	}
	runner := newRunner()
	outputs := captureNoticeOutputs(t, runner)
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", notice, clock))
	id := noticeRowID(t, pool)
	key := rowKey(t, pool, id)
	other := fmt.Sprintf("legion-outbox:%d:%d", id, rowCreatedAt(t, pool, id).UnixMicro()+1)
	runOnce(t, runner)
	attempts, delivered := publisher.snapshot()
	if attempts != 1 || len(delivered) != 1 || delivered[0].key != key || outboxRows(t, pool) != 1 {
		t.Fatalf("before restart, sent %+v in %d attempts and left %v; want one publish under %s and the row still owed",
			delivered, attempts, standingRows(t, pool), key)
	}

	restarted := newRunner()
	outputs.attach(t, restarted)
	clock = clock.Add(time.Minute)
	receipt := delivered[0]
	receipt.key = other
	takePublishedNotice(t, restarted, receipt, clock)
	runOnce(t, restarted)
	if left := outboxRows(t, pool); left != 1 || noticeRowID(t, pool) != id {
		t.Fatalf("the receipt under %s left %v, want the original row %d alone", other, standingRows(t, pool), id)
	}
	takePublishedNotice(t, restarted, delivered[0], clock)
	runOnce(t, restarted)
	if attempts, _ := publisher.snapshot(); attempts != 1 || outboxRows(t, pool) != 0 {
		t.Fatalf("after the receipt under %s, made %d publish attempts and left %v; want no more publishes and the original row finished",
			key, attempts, standingRows(t, pool))
	}
	outputs.requireCount(t, "LEGION-2", 0)
}

// The controller reads a notice back by the key its delivery named: its row's id and created_at,
// or the row's id alone, the key a release before this one published. A key that names the row's
// id with another time is another store's row of that id, and the daemon published no notice under
// it (NOTICE_NOT_FOUND).
func TestTheControllerReadsANoticeBackByItsKeyAndNotByAnotherTimeOfItsRow(t *testing.T) {
	t.Parallel()
	clock := outboxKeyTestTime()
	now := func() time.Time { return clock }
	stream := &streamStandIn{at: clock}
	server := httptest.NewServer(stream)
	t.Cleanup(server.Close)
	runner := streamOutbox(t, server.URL, now)
	const reason = "Review the next admission batch"
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION", record.ControllerNotice{Kind: record.TickNotice, Reason: reason}, clock))
	id := noticeRowID(t, runner.pool)
	key := rowKey(t, runner.pool, id)
	at := rowCreatedAt(t, runner.pool, id).UnixMicro()
	runOnce(t, runner)
	published, stored := stream.publishes()
	if len(published) != 1 || stored != 1 || published[0].DedupeKey != key || published[0].Payload == nil || outboxRows(t, runner.pool) != 1 {
		t.Fatalf("published %+v, stored %d and left %v; want the notice once under %s, still owed pending a receipt",
			published, stored, standingRows(t, runner.pool), key)
	}
	takePublishedNotice(t, runner, outboxPublish{topic: published[0].Topic, key: key}, clock)
	runOnce(t, runner)
	if left := outboxRows(t, runner.pool); left != 0 {
		t.Fatalf("%d rows left after the receipt, want to redeem after the row is gone", left)
	}
	grants := credential.New(now)
	grant, err := grants.MintController("ses_controller", 1)
	if err != nil {
		t.Fatal(err)
	}
	handler := api.NewServer("127.0.0.1", 0, api.Options{Pool: runner.pool, Project: "legion", DispatchProject: "LEGION",
		Grants: grants, Now: now}).Handler
	for _, tc := range []struct {
		name, key string
		want      int
	}{
		{"the row's id and created_at", key, http.StatusOK},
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
			} else {
				var answer api.ControllerNoticeResponse
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Issue != "LEGION" {
					t.Fatalf("read the notice under %s: got %s (%v), want the published project notice", tc.key, response.Body, err)
				}
				var notice markedNotice
				if err := json.Unmarshal(answer.Notice, &notice); err != nil || notice.Key != key || notice.Kind != record.TickNotice || notice.Reason != reason {
					t.Fatalf("read the notice under %s: got %s (%v), want the published notice under %s", tc.key, answer.Notice, err, key)
				}
			}
		})
	}
}

// Fresh notices keep their dated key through retry and take without creating a
// mark in the ledger used to identify copies queued by an earlier release.
func TestAnOriginalNoticeRetriesAndSettlesWithoutALegacyPublishMark(t *testing.T) {
	t.Parallel()
	r := newCoreRig(t, false, false)
	r.clock = outboxKeyTestTime()
	architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_live")
	topic := architectTopic(t, "LEGION-1")
	r.listener.refuse(topic, confirmedAnswer(notify.ReasonDeliveryFailed, "ses_live"))
	payload := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	id := r.queue("LEGION-2", payload)
	key := rowKey(t, r.pool, id)
	noLegacyMark := func(stage string) {
		t.Helper()
		var marks int
		if err := r.pool.QueryRow(t.Context(), `select count(*) from processed_events
			where source = 'outbox-notice-published'`).Scan(&marks); err != nil {
			t.Fatalf("read the legacy publication ledger: %v", err)
		}
		if marks != 0 {
			t.Fatalf("%s: legacy publication ledger holds %d marks for fresh notice %s, want none", stage, marks, key)
		}
	}
	r.run()
	if sent := r.listener.to(topic); len(sent) != 1 || sent[0].key != key {
		t.Fatalf("first attempt sent %+v, want one publish under %s", sent, key)
	}
	noLegacyMark("after the failed publish")
	r.listener.refuse(topic, nil)
	r.after(time.Minute)
	sent := r.listener.to(topic)
	if len(sent) != 2 || sent[1].key != key {
		t.Fatalf("retry sent %+v, want a second publish under %s", sent, key)
	}
	if _, held := r.nextAt(id); !held {
		t.Fatalf("storage of %s finished the notice before its take", key)
	}
	noLegacyMark("after storage")
	takePublishedNotice(t, r.runner, sent[1], r.clock)
	r.run()
	if _, held := r.nextAt(id); held {
		t.Fatalf("the exact take of %s did not finish the notice", key)
	}
	r.untold(controllerRoleTopic)
	r.notOnItsIssue("LEGION-2")
	if _, alerts := r.alerts.state(); len(alerts) != 0 {
		t.Fatalf("alerts after the take = %+v, want none", alerts)
	}
	noLegacyMark("after the take")
}
