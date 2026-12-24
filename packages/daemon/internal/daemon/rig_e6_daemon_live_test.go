//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/enginefault"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func init() {
	registerEngineContractCase("v-engine-replay", e6DaemonReplay)
	registerEngineContractCase("feed-burst", e6DaemonFeedBurst)
	registerEngineContractCase("v-engine-request-answer", e6DaemonRequestAnswer)
}

func TestE6TaggedLegionCanBuildFromTheDriverPackage(t *testing.T) {
	legion := filepath.Join(t.TempDir(), "legion")
	if _, err := compileLegion(legion, "enginefault"); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), legion, "engine", "request", "--help")
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("--body-file")) {
		t.Fatalf("the rebuilt tagged command did not expose the request sender: %v: %s", err, out)
	}
}

type e6IdentityTransport func(*http.Request)

func (identify e6IdentityTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	identify(r)
	return http.DefaultTransport.RoundTrip(r)
}

type e6RoundTripFunc func(*http.Request) (*http.Response, error)

func (f e6RoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type e6DaemonFeed struct {
	r      *engineContractRig
	client *dispatch.HTTPClient
	w      *workflowRuntime
	config string
	store  *store.Store
}

func newE6DaemonFeed(t *testing.T, r *engineContractRig) *e6DaemonFeed {
	t.Helper()
	dsn := testdb.Database(t, "legion_e6_engine_feed")
	st, err := testpg.OpenStore(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	credential, err := natsgo.NkeyOptionFromSeed(r.nats.daemonSeedFile)
	if err != nil {
		t.Fatal(err)
	}
	nc, err := natsgo.Connect(r.nats.url, credential)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := openEngineFeed(t.Context(), js, "LEGION")
	if err != nil {
		t.Fatal(err)
	}
	client := dispatch.New(r.dispatch.base, api.DaemonAPIVersion(), e6IdentityTransport(r.token("daemon", "LEGION")))
	dir := t.TempDir()
	cfg := filepath.Join(dir, "legion.yaml")
	writeProofFile(t, cfg, fmt.Sprintf("project: LEGION\nport: 13370\npostgres_dsn: %q\nstate_dir: %q\n", dsn, filepath.Join(dir, "state")))
	w := &workflowRuntime{pool: st.Pool(), records: record.NewStore(), dispatchProject: "LEGION", engineFeed: consumer,
		log: quietLogger(), dispatch: client, engineEvents: client}
	w.outbox = &outbox{pool: w.pool, records: w.records, dispatch: client, dispatchProject: "LEGION", log: w.log, now: time.Now}
	return &e6DaemonFeed{r: r, client: client, w: w, config: cfg, store: st}
}

func (f *e6DaemonFeed) snapshotAtSavedWatermark(ctx context.Context) (int64, error) {
	watermark, err := record.EngineFeedCursor(ctx, f.w.pool, f.w.dispatchProject)
	if err != nil {
		return 0, err
	}
	return f.w.loadEngineSnapshot(ctx, watermark)
}

func (f *e6DaemonFeed) start() func() {
	t := f.r.t
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- f.w.runEngineFeed(pg.Worker(ctx, pg.ClassFacts), make(chan struct{})) }()
	stop := sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("engine feed: %v", err)
		}
	})
	t.Cleanup(stop)
	awaitE6Consumer(t, f.w.engineFeed, 0)
	return stop
}

func (f *e6DaemonFeed) view(key string) record.EngineIssue {
	t := f.r.t
	t.Helper()
	cmd := exec.CommandContext(t.Context(), buildLegion(t), "engine", "view", "--issue", key, "--config", f.config)
	body, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("UNKNOWN: legion engine view could not read %s: %v: %s", key, err, body)
	}
	var issue record.EngineIssue
	if err := json.Unmarshal(body, &issue); err != nil || issue.IssueKey != key || issue.RunEpoch == 0 {
		t.Fatalf("UNKNOWN: legion engine view did not identify %s: %v: %s", key, err, body)
	}
	return issue
}

func (f *e6DaemonFeed) await(key, status string, watermark int64) {
	t := f.r.t
	t.Helper()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	testwait.Eventually(t, fmt.Sprintf("daemon projection %s at %s through %d", key, status, watermark), func() bool {
		issue, found, err := record.ReadEngineIssue(ctx, f.w.pool, key)
		return err == nil && found && issue.Status == status && issue.AppliedEventSeq >= watermark
	})
}

func createE6CompanionIssue(t *testing.T, base string) string {
	t.Helper()
	code, body := dispatchAnswerAs(t, base, http.MethodPost, "/api/v1/issues",
		map[string]string{"project": "LEGION", "title": "Other E6 proof issue"}, asPerson)
	if code != http.StatusCreated {
		t.Fatalf("create E6 companion issue: HTTP %d: %s", code, body)
	}
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(body, &issue); err != nil || issue.Key == "" {
		t.Fatalf("read E6 companion issue: %s: %v", body, err)
	}
	return issue.Key
}

func e6DaemonReplay(t *testing.T) {
	switch os.Getenv(rigLeaveOutEnv) {
	case "omit-retained-publication":
		e6ReplayRetainedAuthority(t)
		return
	case "skip-snapshot-after-gap":
	default:
		t.Run("retained-authority", e6ReplayRetainedAuthority)
	}
	r := startEngineContract(t)
	d := r.startDispatch()
	key := createScratchDispatchIssue(t, d.base)
	other := createE6CompanionIssue(t, d.base)
	if other == key {
		t.Fatal("the replay fixture needs two distinct issues")
	}
	tap := r.startTap(true)
	move := func(key, status string) {
		t.Helper()
		code, body := dispatchAnswerAs(t, d.base, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": status}, asPerson)
		if code != http.StatusOK {
			t.Fatalf("set %s to %s: HTTP %d: %s", key, status, code, body)
		}
	}
	f := newE6DaemonFeed(t, r)
	var snapshots atomic.Int64
	identify := e6IdentityTransport(r.token("daemon", "LEGION"))
	metered := dispatch.New(d.base, api.DaemonAPIVersion(), e6RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/api/v2/engine/snapshot" {
			snapshots.Add(1)
		}
		return identify.RoundTrip(req)
	}))
	f.w.dispatch, f.w.engineEvents = metered, metered
	move(key, "todo")
	stop := f.start()
	f.await(key, "todo", 1)
	first := f.view(key)
	stop()

	const held = "DISPATCH_TEST_HOLD_PUBLISH_TYPES=issue.status_changed"
	r.restartDispatch("DISPATCH_TEST_HOOKS=1", held)
	move(key, "backlog")
	move(key, "todo")
	beforeRestart, err := f.client.EngineEventsAfter(t.Context(), "LEGION", first.AppliedEventSeq)
	if err != nil || len(beforeRestart.Events) != 2 {
		t.Fatalf("Dispatch replay of stop/return: %+v, %v", beforeRestart, err)
	}
	stop = f.start()
	f.await(key, "todo", beforeRestart.NextAfter)
	resumed := f.view(key)
	if resumed.RunEpoch != first.RunEpoch+1 {
		t.Fatalf("ENGINE_CASE_FAIL boot-recovery: daemon did not recover the stopped epoch: %d to %d", first.RunEpoch, resumed.RunEpoch)
	}
	for _, wire := range beforeRestart.Events {
		var event engineevent.IssueStatusChangedEngine
		if err := json.Unmarshal(wire, &event); err != nil || event.EventID == "" {
			t.Fatalf("unreadable persisted stop/return event: %s: %v", wire, err)
		}
		if tap.count("notifications.dispatch.engine.LEGION."+key+".issue.status_changed", event.EventID) != 0 {
			t.Fatal("a held publication became visible before Dispatch restarted")
		}
	}
	r.restartDispatch()
	subject := "notifications.dispatch.engine.LEGION." + key + ".issue.status_changed"
	for _, wire := range beforeRestart.Events {
		var event engineevent.IssueStatusChangedEngine
		if err := json.Unmarshal(wire, &event); err != nil {
			t.Fatal(err)
		}
		tap.await(subject, event.EventID)
		if count := tap.count(subject, event.EventID); count != 1 {
			t.Fatalf("ENGINE_CASE_FAIL retained-publication: held publication %s appeared %d times, want one", event.EventID, count)
		}
	}
	move(other, "todo")
	barrier, err := f.client.Snapshot(t.Context(), "LEGION")
	if err != nil || barrier.Watermark <= resumed.AppliedEventSeq {
		t.Fatalf("UNKNOWN: the pre-watermark replay has no later Dispatch barrier: %+v, %v", barrier, err)
	}
	f.await(other, "todo", barrier.Watermark)
	for _, wire := range beforeRestart.Events {
		var event engineevent.IssueStatusChangedEngine
		if err := json.Unmarshal(wire, &event); err != nil {
			t.Fatal(err)
		}
		if count := tap.count(subject, event.EventID); count != 1 {
			t.Fatalf("ENGINE_CASE_FAIL retained-publication: held publication %s appeared %d times by the later applied event, want one", event.EventID, count)
		}
	}
	if row := f.view(key); row.RunEpoch != resumed.RunEpoch || row.Revision != resumed.Revision {
		t.Fatalf("ENGINE_CASE_FAIL pre-watermark-replay: delivery changed the snapshot: before %+v, after %+v", resumed, row)
	}
	stop()

	t.Setenv("LEGION_ENGINEFAULT_DROP_EVENTS", "issue.status_changed:2")
	if os.Getenv(rigLeaveOutEnv) == "skip-snapshot-after-gap" {
		t.Setenv("LEGION_ENGINEFAULT_POINT", "skip-snapshot-after-gap")
		if !enginefault.SkipSnapshotAfterGap() {
			t.Fatal("UNKNOWN: the replay control requires a driver built with enginefault")
		}
	}
	f.start()
	f.await(key, "todo", resumed.AppliedEventSeq)
	beforeGap := snapshots.Load()
	move(key, "backlog")
	move(key, "todo")
	dropped, err := f.client.EngineEventsAfter(t.Context(), "LEGION", barrier.Watermark)
	if err != nil || len(dropped.Events) != 2 {
		t.Fatalf("UNKNOWN: expected precisely the stop and return before the gap barrier: %+v, %v", dropped, err)
	}
	for _, wire := range dropped.Events {
		var event engineevent.IssueStatusChangedEngine
		if err := json.Unmarshal(wire, &event); err != nil {
			t.Fatal(err)
		}
		tap.await(subject, event.EventID)
	}
	move(other, "in_progress")
	final, err := f.client.Snapshot(t.Context(), "LEGION")
	if err != nil || final.Watermark != barrier.Watermark+3 {
		t.Fatalf("UNKNOWN: the planted gap did not create the two edges and one later fact: %+v, %v", final, err)
	}
	f.await(other, "in_progress", final.Watermark)
	if row := f.view(key); row.Status != "todo" || row.RunEpoch != resumed.RunEpoch+1 || row.AppliedEventSeq != final.Watermark {
		t.Fatalf("ENGINE_CASE_FAIL skip-snapshot-after-gap: after a dropped stop, the daemon read %s epoch %d at %d; want todo epoch %d at %d", row.Status, row.RunEpoch, row.AppliedEventSeq, resumed.RunEpoch+1, final.Watermark)
	}
	if n := snapshots.Load() - beforeGap; n != 1 {
		t.Fatalf("ENGINE_CASE_FAIL gap-snapshot-count: gap recovery read %d snapshots, want one", n)
	}
	move(other, "todo")
	f.await(other, "todo", final.Watermark+1)
	if n := snapshots.Load() - beforeGap; n != 1 {
		t.Fatalf("ENGINE_CASE_FAIL gap-snapshot-count: applying a later event read additional snapshots: %d since gap, want one", n)
	}
}

func e6ReplayRetainedAuthority(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch("DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_HOLD_PUBLISH_TYPES=request.answered")
	tap := r.startTap(true)
	issue := createScratchDispatchIssue(t, d.base)
	db, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	if _, err := db.Exec(t.Context(), `update issues set mode='a2',status='in_progress' where key=$1`, issue); err != nil {
		t.Fatal(err)
	}
	architect, daemon := r.token("architect", "LEGION"), r.token("daemon", "LEGION")
	path := "/api/v2/issues/" + issue
	if code, body := dispatchAnswerWith(t, d.base, http.MethodPut, path+"/claim",
		map[string]any{"actor": map[string]string{"kind": "session", "id": r.caller(architect).Session}}, architect); code != http.StatusOK {
		t.Fatalf("UNKNOWN: could not establish architect custody: HTTP %d %s", code, body)
	}
	grant := func(epoch int64) engineevent.EngineArchitectAuthorityRequest {
		t.Helper()
		var revision int64
		if err := db.QueryRow(t.Context(), `select last_seq from issues where key=$1`, issue).Scan(&revision); err != nil {
			t.Fatal(err)
		}
		return engineevent.EngineArchitectAuthorityRequest{RequestID: uuid.NewString(), SessionAttempt: uuid.NewString(),
			RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision, AuthorityEpoch: epoch}
	}
	send := func(in engineevent.EngineArchitectAuthorityRequest) []byte {
		t.Helper()
		code, body := dispatchAnswerWith(t, d.base, http.MethodPost, path+"/architect-authority", in, daemon)
		var answer engineevent.EngineHTTPAnswer
		if err := json.Unmarshal(body, &answer); code != http.StatusOK || err != nil ||
			answer.RequestID != in.RequestID || answer.Answer != "committed" {
			t.Fatalf("UNKNOWN: authority %s did not commit: HTTP %d %s (%v)", in.RequestID, code, body, err)
		}
		return body
	}
	publication := func(id string) (string, int64, bool) {
		t.Helper()
		var event string
		var seq int64
		var published bool
		if err := db.QueryRow(t.Context(), `select engine_payload->>'event_id', event_seq, published_at is not null
			from events where issue_key=$1 and type='request.answered' and engine_payload->'payload'->>'request_id'=$2`,
			issue, id).Scan(&event, &seq, &published); err != nil || event == "" || seq == 0 {
			t.Fatalf("UNKNOWN: authority %s has no readable publication identity: %v", id, err)
		}
		return event, seq, published
	}
	first := grant(1)
	original := send(first)
	event, seq, published := publication(first.RequestID)
	subject := "notifications.dispatch.engine.LEGION." + issue + ".request.answered"
	if published || tap.count(subject, event) != 0 {
		t.Fatalf("UNKNOWN: publication %s escaped the pre-crash hold", event)
	}
	if err := d.command.Process.Kill(); err != nil {
		t.Fatalf("UNKNOWN: could not crash Dispatch at the publication barrier: %v", err)
	}
	d.command = nil
	if err := testwait.Receive(t, "crashed Dispatch to exit", d.exited); err == nil {
		t.Fatal("UNKNOWN: Dispatch did not exit as a crash")
	}
	if os.Getenv(rigLeaveOutEnv) == "omit-retained-publication" {
		tag, err := db.Exec(t.Context(), `update events set published_at=now()
			where issue_key=$1 and event_seq=$2 and published_at is null`, issue, seq)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("UNKNOWN: could not omit the retained publication for %s: %v, %v", event, tag, err)
		}
	}
	r.restartDispatch()
	if replay := send(first); !bytes.Equal(original, replay) {
		t.Fatalf("authority retry changed its answer: first %s, retry %s", original, replay)
	}
	second := grant(2)
	send(second)
	barrier, _, _ := publication(second.RequestID)
	tap.await(subject, barrier)
	if count := tap.count(subject, event); count != 1 {
		t.Fatalf("ENGINE_CASE_FAIL omit-retained-publication: committed authority event %s appeared %d times before later event %s, want one", event, count, barrier)
	}
	event2, seq2, _ := publication(first.RequestID)
	var count, epoch int
	if err := db.QueryRow(t.Context(), `select (select count(*) from events where issue_key=$1
		and type='request.answered' and engine_payload->'payload'->>'request_id'=$2), architect_authority_epoch
		from issues where key=$1`, issue, first.RequestID).Scan(&count, &epoch); err != nil ||
		count != 1 || epoch != 2 || event2 != event || seq2 != seq {
		t.Fatalf("authority replay changed effects or identity: answers %d, authority epoch %d, event %s/%d (%v)", count, epoch, event2, seq2, err)
	}
}

func e6DaemonFeedBurst(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch()
	busy := createScratchDispatchIssue(t, d.base)
	other := createE6CompanionIssue(t, d.base)
	if other == busy {
		t.Fatal("the burst fixture needs two distinct issues")
	}
	moveE6Issue(t, d.base, other, "todo")
	f := newE6DaemonFeed(t, r)
	const burst = 35_256
	ordinary := "notifications.dispatch.issue.LEGION." + busy + ".check.state_changed"
	misplaced := "notifications.dispatch.engine.LEGION." + busy + ".misplaced"
	meter := &e6BurstMeter{Consumer: f.w.engineFeed, ordinary: ordinary, misplaced: misplaced}
	measured, err := store.OpenTraced(t.Context(), f.w.pool.Config().ConnString(), meter)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(measured.Close)
	f.w.pool, f.w.engineFeed = measured.Pool(), meter
	identify := e6IdentityTransport(r.token("daemon", "LEGION"))
	metered := dispatch.New(d.base, api.DaemonAPIVersion(), e6RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		meter.http.Add(1)
		if meter.inMisplaced.Load() {
			meter.misplacedHTTP.Add(1)
		}
		return identify.RoundTrip(req)
	}))
	f.w.dispatch, f.w.engineEvents = metered, metered
	stop := f.start()
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the metered engine feed to recover its snapshot", f.w.engineProjectionLive.Load)
	watermark, err := record.EngineFeedCursor(pg.Worker(t.Context(), pg.ClassFacts), f.store.Pool(), "LEGION")
	if err != nil || meter.http.Load() == 0 || meter.tx.Load() == 0 {
		t.Fatalf("UNKNOWN: the metered feed did not use the HTTP and database witnesses at startup: %v", err)
	}
	beforeTx := meter.tx.Load()
	for i, subject := range []string{ordinary, misplaced} {
		status := []string{"backlog", "todo"}[i]
		floor, seq := publishE6Burst(t, f, subject, other, status, watermark, burst)
		watermark = seq
		if subject == misplaced {
			awaitE6Consumer(t, meter, floor)
		}
		wantMisplaced := int64(i * burst)
		if got := meter.misplacedDeliveries.Load(); got != wantMisplaced || meter.ordinaryDeliveries.Load() != 0 {
			t.Fatalf("ENGINE_CASE_FAIL burst-delivery-count: engine consumer read %d misplaced and %d ordinary checks, want %d misplaced and no ordinary checks",
				got, meter.ordinaryDeliveries.Load(), wantMisplaced)
		}
	}
	stop()
	if meter.tx.Load() <= beforeTx {
		t.Fatal("UNKNOWN: the SQL witness did not count a transaction for the applying feed")
	}
	if h, db := meter.misplacedHTTP.Load(), meter.misplacedSQL.Load(); h != 0 || db != 0 {
		t.Fatalf("ENGINE_CASE_FAIL misplaced-check-reads: misplaced check changes made %d Dispatch HTTP requests and %d database statements, want zero of both", h, db)
	}
	t.Logf("the engine consumer acknowledged %d misplaced check changes without a Dispatch HTTP request or database transaction", burst)
}

type e6BurstMeter struct {
	jetstream.Consumer
	ordinary, misplaced                     string
	inMisplaced                             atomic.Bool
	ordinaryDeliveries, misplacedDeliveries atomic.Int64
	http, misplacedHTTP, tx, misplacedSQL   atomic.Int64
}

func (m *e6BurstMeter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if m.inMisplaced.Load() {
		m.misplacedSQL.Add(1)
	}
	if strings.HasPrefix(strings.ToLower(q.SQL), "begin") {
		m.tx.Add(1)
	}
	return ctx
}

func (*e6BurstMeter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (m *e6BurstMeter) Messages(opts ...jetstream.PullMessagesOpt) (jetstream.MessagesContext, error) {
	messages, err := m.Consumer.Messages(opts...)
	if err != nil {
		return nil, err
	}
	return &e6BurstMessages{MessagesContext: messages, meter: m}, nil
}

type e6BurstMessages struct {
	jetstream.MessagesContext
	meter *e6BurstMeter
}

func (m *e6BurstMessages) Next(opts ...jetstream.NextOpt) (jetstream.Msg, error) {
	m.meter.inMisplaced.Store(false)
	msg, err := m.MessagesContext.Next(opts...)
	if err == nil {
		switch msg.Subject() {
		case m.meter.ordinary:
			m.meter.ordinaryDeliveries.Add(1)
		case m.meter.misplaced:
			m.meter.inMisplaced.Store(true)
			m.meter.misplacedDeliveries.Add(1)
		}
	}
	return msg, err
}

func awaitE6Consumer(t *testing.T, consumer jetstream.Consumer, floor uint64) {
	t.Helper()
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, fmt.Sprintf("engine consumer acknowledgement floor %d", floor), func() bool {
		info, err := consumer.Info(t.Context())
		return err == nil && (floor > 0 && info.AckFloor.Stream >= floor || floor == 0 && info.NumWaiting > 0)
	})
}

func publishE6CheckChanges(ctx context.Context, js jetstream.JetStream, subject string, count int) (uint64, error) {
	const batch = 256
	var pending [batch]jetstream.PubAckFuture
	payload := []byte(`{"type":"check.state_changed"}`)
	var sequence uint64
	for published := 0; published < count; {
		size := min(batch, count-published)
		for i := range size {
			future, err := js.PublishAsync(subject, payload, jetstream.WithStallWait(time.Second))
			if err != nil {
				return 0, fmt.Errorf("publish check change %d to %s: %w", published+i+1, subject, err)
			}
			pending[i] = future
		}
		for i, future := range pending[:size] {
			select {
			case ack := <-future.Ok():
				if ack == nil || ack.Duplicate {
					return 0, fmt.Errorf("check change %d was not added to %s", published+i+1, subject)
				}
				sequence = ack.Sequence
			case err := <-future.Err():
				return 0, fmt.Errorf("acknowledge check change %d on %s: %w", published+i+1, subject, err)
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}
		published += size
	}
	return sequence, nil
}

func publishE6Burst(t *testing.T, f *e6DaemonFeed, subject, issue, status string, after int64, count int) (uint64, int64) {
	t.Helper()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	js := f.r.nats.js
	if _, err := publishE6CheckChanges(ctx, js, subject, count/2); err != nil {
		t.Fatalf("UNKNOWN: could not publish the first half of the burst: %v", err)
	}
	started := time.Now()
	moveE6Issue(t, f.r.dispatch.base, issue, status)
	page, err := f.client.EngineEventsAfter(ctx, "LEGION", after)
	var event engineevent.IssueStatusChangedEngine
	if err != nil || len(page.Events) != 1 || json.Unmarshal(page.Events[0], &event) != nil ||
		event.Type != "issue.status_changed" || event.IssueKey != issue || event.Payload.NewStatus != status ||
		event.EventID == "" || event.EventSeq != after+1 || event.EventSeq != page.NextAfter {
		t.Fatalf("UNKNOWN: could not read the committed status change on %s: %+v (%v)", issue, page, err)
	}
	burstCtx, cancelBurst := context.WithCancel(ctx)
	type publication struct {
		floor uint64
		err   error
	}
	remaining := make(chan publication, 1)
	go func() {
		floor, err := publishE6CheckChanges(burstCtx, js, subject, count-count/2)
		remaining <- publication{floor, err}
	}()
	defer cancelBurst()
	deadline, cancel := context.WithDeadline(ctx, started.Add(10*time.Second))
	defer cancel()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	var elapsed time.Duration
	for elapsed == 0 {
		row, found, err := record.ReadEngineIssue(deadline, f.store.Pool(), issue)
		if err == nil && found && row.Status == status && row.AppliedEventSeq == event.EventSeq && row.Revision == event.Revision {
			elapsed = time.Since(started)
			break
		}
		if err != nil && deadline.Err() == nil {
			t.Fatalf("UNKNOWN: could not read the projected issue %s during %s: %v", issue, subject, err)
		}
		select {
		case <-tick.C:
		case <-deadline.Done():
			elapsed = time.Since(started)
		}
	}
	sent := testwait.Receive(t, "the burst publication to complete", remaining)
	if sent.err != nil {
		t.Fatalf("UNKNOWN: could not finish publishing the burst: %v", sent.err)
	}
	stream, err := js.Stream(ctx, engineFeedStream)
	if err != nil {
		t.Fatalf("UNKNOWN: could not read the notification stream: %v", err)
	}
	delivered, err := stream.GetLastMsgForSubject(ctx, "notifications.dispatch.engine.LEGION."+issue+".issue.status_changed")
	if err != nil {
		t.Fatalf("UNKNOWN: could not witness publication of %s: %v", event.EventID, err)
	}
	var hint engineFeedPosition
	payload, err := engineEventPayload(delivered.Data)
	if err != nil || json.Unmarshal(payload, &hint) != nil || hint.EventID != event.EventID || hint.EventSeq != event.EventSeq {
		t.Fatalf("UNKNOWN: the notification stream did not contain status event %s at %d: %v", event.EventID, event.EventSeq, err)
	}
	if elapsed >= 10*time.Second {
		t.Fatalf("ENGINE_CASE_FAIL burst-status-latency: status %s at sequence %d did not apply within 10s during %s", status, event.EventSeq, subject)
	}
	t.Logf("status %s at sequence %d applied in %s; the server acknowledged all %d check changes on %s", status, event.EventSeq, elapsed, count, subject)
	return sent.floor, event.EventSeq
}

func e6DaemonRequestAnswer(t *testing.T) {
	if os.Getenv(rigLeaveOutEnv) != "skip-request-ledger" {
		t.Run("keyed-status-and-stop", e6KeyedStatusAnswer)
	}
	if os.Getenv(rigLeaveOutEnv) == "omit-status-answer" {
		return
	}
	t.Run("authority-grant", e6AuthorityAnswer)
}

type e6StatusIssue struct {
	Key      string `json:"key"`
	Status   string `json:"status"`
	LastSeq  int64  `json:"last_seq"`
	RunEpoch int64  `json:"run_epoch"`
}

func e6KeyedStatusAnswer(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch()
	key := createScratchDispatchIssue(t, d.base)
	db, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	path := "/api/v1/issues/" + key
	read := func() e6StatusIssue {
		t.Helper()
		var row e6StatusIssue
		code, wire := dispatchAnswerAs(t, d.base, http.MethodGet, path, nil, asPerson)
		if err := json.Unmarshal(wire, &row); code != http.StatusOK || err != nil || row.Key != key || row.RunEpoch < 1 {
			t.Fatalf("UNKNOWN: could not read the status requester issue: HTTP %d %s (%v)", code, wire, err)
		}
		return row
	}
	write := func(id, status string, revision int64, identify func(*http.Request), lose bool) (int, string, []byte) {
		t.Helper()
		wire, err := json.Marshal(map[string]any{"status": status, "expected_sequence": revision})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := replyContext(t)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base+path+"/status-change", bytes.NewReader(wire))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", id)
		identify(req)
		client := scratchDispatchClient
		if lose {
			client = &http.Client{Transport: e6RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				res, err := http.DefaultTransport.RoundTrip(req)
				if err != nil || res.StatusCode != http.StatusOK {
					return res, err
				}
				_ = res.Body.Close()
				return nil, io.ErrUnexpectedEOF
			})}
		}
		res, err := client.Do(req)
		if err != nil {
			if lose && errors.Is(err, io.ErrUnexpectedEOF) {
				return 0, "", nil
			}
			t.Fatalf("UNKNOWN: status-change %s did not reach its HTTP handler: %v", id, err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatalf("UNKNOWN: could not read status-change %s: %v", id, err)
		}
		return res.StatusCode, res.Header.Get("Idempotency-Replayed"), body
	}
	lost := func(label, target string, before e6StatusIssue, epoch int64) e6StatusIssue {
		t.Helper()
		id := uuid.NewString()
		if code, _, body := write(id, target, before.LastSeq, signedInAsThePerson, true); code != 0 {
			t.Fatalf("UNKNOWN: first %s did not lose a committed answer: HTTP %d %s", label, code, body)
		}
		committed := read()
		if committed.Status != target || committed.RunEpoch != epoch || committed.LastSeq <= before.LastSeq {
			t.Fatalf("first %s made no matching change: before %+v, after %+v", label, before, committed)
		}
		var recovery any = nil
		if os.Getenv(rigLeaveOutEnv) == "omit-status-answer" {
			recovery = []byte(`{}`)
		}
		tag, err := db.Exec(t.Context(), `update request_keys set status=null, headers=null, response=null,
			leased_at=now()-interval '2 minutes', recovery=coalesce($2::jsonb,recovery)
			where idempotency_key=$1 and status=200 and recovery->>'finished'='true'`, id, recovery)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("UNKNOWN: could not interrupt %s after its committed recovery point: %v, %v", label, tag, err)
		}
		code, replayed, answer := write(id, target, before.LastSeq, signedInAsThePerson, false)
		var got struct {
			Issue   e6StatusIssue `json:"issue"`
			Changed []struct {
				Key  string `json:"key"`
				Prev int64  `json:"previous_last_seq"`
			} `json:"changed"`
		}
		if err := json.Unmarshal(answer, &got); code != http.StatusOK || replayed != "?1" || err != nil ||
			got.Issue != committed || len(got.Changed) != 1 || got.Changed[0].Key != key || got.Changed[0].Prev != before.LastSeq {
			t.Fatalf("ENGINE_CASE_FAIL omit-status-answer: the requester could not recover its status answer for %s: HTTP %d replay=%q %s (%v)", label, code, replayed, answer, err)
		}
		againCode, againReplay, again := write(id, target, before.LastSeq, signedInAsThePerson, false)
		if againCode != code || againReplay != "?1" || !bytes.Equal(answer, again) || read() != committed {
			t.Fatalf("repeating %s changed its answer or committed issue: HTTP %d %s", label, againCode, again)
		}
		return got.Issue
	}

	before := read()
	received := lost("status change", "todo", before, before.RunEpoch)
	stopped := lost("stop", "backlog", received, received.RunEpoch+1)

	architect := r.token("architect", "LEGION")
	code, body := dispatchAnswerWith(t, d.base, http.MethodPut, "/api/v2/issues/"+key+"/claim",
		map[string]any{"actor": map[string]string{"kind": "session", "id": r.caller(architect).Session}}, architect)
	if code != http.StatusOK {
		t.Fatalf("UNKNOWN: could not establish architect custody: HTTP %d %s", code, body)
	}
	beforeCompetingWrite := read()
	if beforeCompetingWrite.RunEpoch != stopped.RunEpoch {
		t.Fatalf("stop replay advanced the epoch again: %+v", beforeCompetingWrite)
	}
	code, body = dispatchAnswerAs(t, d.base, http.MethodPatch, path, map[string]string{"title": "Competing person update"}, asPerson)
	if code != http.StatusOK {
		t.Fatalf("UNKNOWN: could not commit competing write: HTTP %d %s", code, body)
	}
	afterCompetingWrite := read()
	if afterCompetingWrite.LastSeq <= beforeCompetingWrite.LastSeq {
		t.Fatalf("UNKNOWN: competing update did not advance the sequence: %+v", afterCompetingWrite)
	}
	code, _, body = write(uuid.NewString(), "todo", beforeCompetingWrite.LastSeq, architect, false)
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &refusal); code != http.StatusConflict || err != nil || refusal.Code != "ISSUE_CHANGED" ||
		read() != afterCompetingWrite {
		t.Fatalf("architect did not receive the stale-sequence refusal without effects: HTTP %d %s (%v)", code, body, err)
	}
	code, _, body = write(uuid.NewString(), "todo", afterCompetingWrite.LastSeq, signedInAsThePerson, false)
	if code != http.StatusOK {
		t.Fatalf("fresh decision after the refusal did not proceed: HTTP %d %s", code, body)
	}
	if row := read(); row.Status != "todo" || row.RunEpoch != stopped.RunEpoch {
		t.Fatalf("fresh decision after the stop left %+v, want todo at epoch %d", row, stopped.RunEpoch)
	}
}

func e6AuthorityAnswer(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch("DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_LOSE_ANSWER_KINDS=architect_authority")
	issue := createScratchDispatchIssue(t, d.base)
	dispatchDB, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer dispatchDB.Close(t.Context())
	if _, err := dispatchDB.Exec(t.Context(), `update issues set mode='a2',status='in_progress' where key=$1`, issue); err != nil {
		t.Fatal(err)
	}
	architect := r.token("architect", "LEGION")
	code, body := dispatchAnswerWith(t, d.base, http.MethodPut, "/api/v2/issues/"+issue+"/claim",
		map[string]any{"actor": map[string]string{"kind": "session", "id": r.caller(architect).Session}}, architect)
	if code != http.StatusOK {
		t.Fatalf("establish the architect's custody of %s: HTTP %d: %s", issue, code, body)
	}
	f := newE6DaemonFeed(t, r)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	if _, err := f.snapshotAtSavedWatermark(ctx); err != nil {
		t.Fatal(err)
	}
	current := f.view(issue)
	architectClaim := mustClaimToken(t, issue, claim.RoleArchitect)
	if err := f.store.PutClaim(ctx, supervise.Claim{Token: architectClaim, Project: "legion", Tree: issue, Issue: issue,
		Role: claim.RoleArchitect, State: supervise.StateReady, Generation: 1, ServingGeneration: 1,
		Session: r.caller(architect).Session}); err != nil {
		t.Fatalf("UNKNOWN: could not record the architect claim for the refusal: %v", err)
	}
	id := uuid.NewString()
	grant := engineevent.EngineArchitectAuthorityRequest{
		RequestID: id, RunEpoch: current.RunEpoch, ModeEpoch: current.ModeEpoch,
		ExpectedRevision: current.Revision, AuthorityEpoch: 1, SessionAttempt: uuid.NewString(),
	}
	legion := filepath.Join(t.TempDir(), "legion-enginefault")
	if _, err := compileLegion(legion, "enginefault"); err != nil {
		t.Fatal(err)
	}
	row := queueE6AuthorityRequest(t, f, legion, issue, grant)
	now := time.Now().UTC()
	f.w.now, f.w.outbox.now = func() time.Time { return now }, func() time.Time { return now }
	if err := f.w.outbox.runRow(ctx, row); err != nil {
		t.Fatal(err)
	}
	owed, found, err := record.ReadEngineRequest(ctx, f.w.pool, id)
	if err != nil || !found || owed.State != "owed" || owed.OutboxID != row.ID {
		t.Fatalf("lost authority answer left request %+v, found %t, error %v; want a pending outbox row", owed, found, err)
	}
	var durable string
	var committedRevision int64
	var committedResult []byte
	if err := dispatchDB.QueryRow(t.Context(), `select answer, current_revision, result from engine_requests where request_id=$1 and issue_key=$2`,
		id, issue).Scan(&durable, &committedRevision, &committedResult); err != nil || durable != "committed" {
		t.Fatalf("the first request did not commit before the reply was lost: %q, error %v", durable, err)
	}
	if os.Getenv(rigLeaveOutEnv) == "skip-request-ledger" {
		tag, err := dispatchDB.Exec(t.Context(), `delete from engine_requests where request_id=$1 and issue_key=$2`, id, issue)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("UNKNOWN: could not omit the first Dispatch ledger row: rows %d, error %v", tag.RowsAffected(), err)
		}
	}
	now = now.Add(time.Minute)
	f.w.outbox = &outbox{pool: f.w.pool, records: record.NewStore(), dispatch: f.client,
		dispatchProject: "LEGION", log: f.w.log, now: f.w.now}
	if err := f.w.outbox.runRow(ctx, row); err != nil {
		t.Fatal(err)
	}
	finished, found, err := record.ReadEngineRequest(ctx, f.w.pool, id)
	if err != nil || !found || finished.Answer.RequestID != id || !bytes.Equal(finished.Body, owed.Body) {
		t.Fatalf("UNKNOWN: could not read the requester's settled authority answer: %+v, found %t, error %v", finished, found, err)
	}
	var granted, original engineevent.EngineRequestArchitectAuthorityResult
	if err := json.Unmarshal(committedResult, &original); err != nil || original.AuthorityEpoch != 1 {
		t.Fatalf("UNKNOWN: could not read the original committed result: %s (%v)", committedResult, err)
	}
	if finished.State != "committed" || finished.Answer.CurrentRevision != committedRevision ||
		json.Unmarshal(finished.Answer.Result, &granted) != nil || granted != original {
		t.Fatalf("ENGINE_CASE_FAIL skip-request-ledger: the requester could not recover committed authority request %s at revision %d: %+v", id, committedRevision, finished.Answer)
	}
	var count int
	if err := dispatchDB.QueryRow(ctx, `select count(*) from events where issue_key=$1
		and type='request.answered' and engine_payload->'payload'->>'request_id'=$2`, issue, id).Scan(&count); err != nil {
		t.Fatalf("UNKNOWN: could not read the authority answer count for %s: %v", id, err)
	}
	if count != 1 {
		t.Fatalf("ENGINE_CASE_FAIL authority-answer-publication: Dispatch recorded %d engine-visible answers for request %s; want one", count, id)
	}
	stale := engineevent.EngineArchitectAuthorityRequest{RequestID: uuid.NewString(), RunEpoch: current.RunEpoch, ModeEpoch: current.ModeEpoch,
		ExpectedRevision: 0, AuthorityEpoch: 2, SessionAttempt: uuid.NewString()}
	staleRow := queueE6AuthorityRequest(t, f, legion, issue, stale)
	now = time.Now().UTC()
	if err := f.w.outbox.runRow(ctx, staleRow); err != nil {
		t.Fatal(err)
	}
	refusal, found, err := record.ReadEngineRequest(ctx, f.w.pool, stale.RequestID)
	if err != nil || !found || refusal.State != "refused" || refusal.Answer.Reason == nil || *refusal.Answer.Reason != "revision_moved" {
		t.Fatalf("stale request answer = %+v, %t, %v; want revision_moved", refusal, found, err)
	}
	var recipient *string
	if err := f.w.pool.QueryRow(ctx, `select count(*), min(payload->>'role') from outbox where issue=$1
		and kind='role_message' and strpos(payload->>'body',$2)>0`, issue, stale.RequestID).Scan(&count, &recipient); err != nil {
		t.Fatalf("UNKNOWN: could not read architect refusal notices: %v", err)
	}
	if count != 1 || recipient == nil || *recipient != string(architectClaim) {
		t.Fatalf("ENGINE_CASE_FAIL authority-refusal-recipient: got %d notices to %v, want one to %s", count, recipient, architectClaim)
	}
	t.Logf("tagged CLI request %s recovered authority epoch %d with one Dispatch answer; stale request %s queued one architect notice", id, granted.AuthorityEpoch, stale.RequestID)
}

func queueE6AuthorityRequest(t *testing.T, f *e6DaemonFeed, legion, issue string, in engineevent.EngineArchitectAuthorityRequest) record.OutboxRow {
	t.Helper()
	wire, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "request.json")
	writeProofFile(t, file, string(wire))
	cmd := exec.CommandContext(t.Context(), legion, "engine", "request", "--kind", "architect_authority",
		"--issue", issue, "--body-file", file, "--config", f.config)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("legion engine request: %v: %s", err, out)
	}
	var queued struct {
		RequestID string `json:"request_id"`
		OutboxID  int64  `json:"outbox_id"`
	}
	if err := json.Unmarshal(out, &queued); err != nil || queued.RequestID != in.RequestID || queued.OutboxID <= 0 {
		t.Fatalf("tagged request sender answer %s: %v", out, err)
	}
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	got, found, err := record.ReadEngineRequest(ctx, f.w.pool, in.RequestID)
	if err != nil || !found || got.OutboxID != queued.OutboxID || got.State != "owed" || !bytes.Equal(got.Body, wire) {
		t.Fatalf("tagged request sender did not save %s byte for byte: %+v, found %t, error %v", in.RequestID, got, found, err)
	}
	return record.OutboxRow{ID: queued.OutboxID, Issue: issue, Kind: record.OutboxKindEngineRequest}
}
