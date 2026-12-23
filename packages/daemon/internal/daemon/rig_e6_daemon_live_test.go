//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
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

type e6IdentityTransport func(*http.Request)

func (identify e6IdentityTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	identify(r)
	return http.DefaultTransport.RoundTrip(r)
}

type e6DaemonFeed struct {
	r      *engineContractRig
	client *dispatch.HTTPClient
	w      *workflowRuntime
	config string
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
		log: quietLogger(), dispatch: client}
	w.outbox = &outbox{pool: w.pool, records: w.records, dispatch: client, dispatchProject: "LEGION", log: w.log, now: time.Now}
	return &e6DaemonFeed{r: r, client: client, w: w, config: cfg}
}

func (f *e6DaemonFeed) start() func() {
	t := f.r.t
	t.Helper()
	if err := f.w.readEngineSnapshotAtBoot(pg.Worker(t.Context(), pg.ClassFacts)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- f.w.runEngineFeed(pg.Worker(ctx, pg.ClassFacts)) }()
	stop := sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("engine feed: %v", err)
		}
	})
	t.Cleanup(stop)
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
		t.Fatalf("daemon did not recover the stopped epoch: %d to %d", first.RunEpoch, resumed.RunEpoch)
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
			t.Fatalf("held publication %s appeared %d times, want one", event.EventID, count)
		}
	}
	if row := f.view(key); row.RunEpoch != resumed.RunEpoch || row.Revision != resumed.Revision {
		t.Fatalf("pre-watermark delivery changed the snapshot: before %+v, after %+v", resumed, row)
	}
	stop()

	t.Setenv("LEGION_ENGINEFAULT_DROP_EVENTS", "issue.status_changed:1")
	if os.Getenv(rigLeaveOutEnv) == "skip-snapshot-after-gap" {
		t.Setenv("LEGION_ENGINEFAULT_POINT", "skip-snapshot-after-gap")
		if !enginefault.SkipSnapshotAfterGap() {
			t.Fatal("UNKNOWN: the replay control requires a driver built with enginefault")
		}
	}
	f.start()
	f.await(key, "todo", resumed.AppliedEventSeq)
	move(key, "backlog")
	move(other, "todo")
	final, err := f.client.Snapshot(t.Context(), "LEGION")
	if err != nil || final.Watermark <= resumed.AppliedEventSeq+1 {
		t.Fatalf("the planted gap did not create two committed facts: %+v, %v", final, err)
	}
	f.await(other, "todo", final.Watermark)
	if row := f.view(key); row.Status != "backlog" || row.RunEpoch != resumed.RunEpoch+1 || row.AppliedEventSeq != final.Watermark {
		t.Fatalf("FAIL: after a dropped stop, the daemon read %s epoch %d at %d; want backlog epoch %d at %d", row.Status, row.RunEpoch, row.AppliedEventSeq, resumed.RunEpoch+1, final.Watermark)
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
	f := newE6DaemonFeed(t, r)
	initial, err := f.w.loadEngineSnapshot(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	f.start()
	const burst = 35_256
	ordinary := "notifications.dispatch.issue.LEGION." + busy + ".check.state_changed"
	misplaced := "notifications.dispatch.engine.LEGION." + busy + ".check.state_changed"
	unrelated := "notifications.dispatch.engine.LEGION." + other + ".issue.eligibility_changed"
	for i, subject := range []string{ordinary, misplaced} {
		if i == 1 {
			initial++
		}
		err = publishE6Burst(t, r.nats.js, subject, unrelated, other, initial+1, burst, f.w.pool)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func publishE6Burst(t *testing.T, js jetstream.JetStream, subject, unrelated, issue string, seq int64, count int, pool *store.Pool) error {
	t.Helper()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	payload := []byte(`{"type":"check.state_changed"}`)
	for range count / 2 {
		if _, err := js.PublishAsync(subject, payload, jetstream.WithStallWait(time.Second)); err != nil {
			return err
		}
	}
	wire := fmt.Appendf(nil, `{"type":"issue.eligibility_changed","event_id":"burst-%d","event_seq":%d,"project":"LEGION","issue_key":%q,"revision":%d,"run_epoch":1,"mode":"a1","mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":{"eligible":true,"eligibility_revision":%d}}`, seq, seq, issue, seq, seq)
	started := time.Now()
	if _, err := js.Publish(ctx, unrelated, wire); err != nil {
		return err
	}
	published := make(chan error, 1)
	go func() {
		for range count / 2 {
			if _, err := js.PublishAsync(subject, payload, jetstream.WithStallWait(time.Second)); err != nil {
				published <- err
				return
			}
		}
		select {
		case <-js.PublishAsyncComplete():
			published <- nil
		case <-ctx.Done():
			published <- ctx.Err()
		}
	}()
	timer, cancel := context.WithDeadline(ctx, started.Add(10*time.Second))
	defer cancel()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		row, found, err := record.ReadEngineIssue(timer, pool, issue)
		if err != nil {
			return fmt.Errorf("FAIL: eligibility during %d %s deliveries: %w", count, subject, err)
		}
		if found && row.Eligible && row.EligibilityRevision == seq {
			t.Logf("eligibility at sequence %d moved in %s during %d %s deliveries", seq, time.Since(started), count, subject)
			return testwait.Receive(t, "the burst publication to complete", published)
		}
		select {
		case <-tick.C:
		case <-timer.Done():
			return fmt.Errorf("FAIL: eligibility at sequence %d did not move within 10s during %s", seq, subject)
		}
	}
}

func e6DaemonRequestAnswer(t *testing.T) {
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
	if err := f.w.readEngineSnapshotAtBoot(ctx); err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken("legion", issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	f.w.now, f.w.outbox.now = func() time.Time { return now }, func() time.Time { return now }
	c := supervise.Claim{Token: token, Role: claim.RoleArchitect, Issue: issue, Tree: issue, Generation: 1}
	if _, err := f.w.prepareEngineLaunch(ctx, c); err == nil {
		t.Fatal("the dropped Dispatch answer let the architect start")
	}
	var id, state string
	if err := f.w.pool.QueryRow(ctx, `select request_id::text,state from engine_requests where issue_key=$1 and kind='architect_authority'`,
		issue).Scan(&id, &state); err != nil || state != "owed" {
		t.Fatalf("lost authority answer left request %s in %q: %v", id, state, err)
	}
	now = now.Add(time.Minute)
	f.w.outbox = &outbox{pool: f.w.pool, records: record.NewStore(), dispatch: f.client,
		dispatchProject: "LEGION", log: f.w.log, now: f.w.now}
	start, err := f.w.prepareEngineLaunch(ctx, c)
	if err != nil || start.AuthorityEpoch != 1 || record.ArchitectAuthorityRequestID(start.AttemptID) != id {
		t.Fatalf("retry did not recover the same authority grant: %+v, error %v; want request %s", start, err, id)
	}
	var count int
	if err := dispatchDB.QueryRow(ctx, `select count(*) from events where issue_key=$1
		and type='request.answered' and engine_payload->'payload'->>'request_id'=$2`, issue, id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("Dispatch recorded %d answers for %s: %v; want one", count, id, err)
	}
	stale := engineevent.EngineArchitectAuthorityRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1,
		ExpectedRevision: 0, AuthorityEpoch: 2, SessionAttempt: uuid.NewString()}
	wire, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, f.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.QueueEngineRequest(ctx, tx, f.w.records, record.EngineRequest{
			ID: stale.RequestID, Issue: issue, Kind: "architect_authority", RunEpoch: 1, ModeEpoch: 1, Body: wire}, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.w.outbox.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	refusal, found, err := record.ReadEngineRequest(ctx, f.w.pool, stale.RequestID)
	if err != nil || !found || refusal.State != "refused" || refusal.Answer.Reason == nil || *refusal.Answer.Reason != "revision_moved" {
		t.Fatalf("stale request answer = %+v, %t, %v; want revision_moved", refusal, found, err)
	}
	if err := f.w.pool.QueryRow(ctx, `select count(*) from outbox where issue=$1 and kind='role_message'
		and payload->>'role'='architect' and strpos(payload->>'body',$2)>0`, issue, stale.RequestID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("architect refusal notices = %d, %v; want one", count, err)
	}
}
