package cistore

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/logtest"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnkeys"
)

// openUnderListenerGrant opens a CI store on a server that admits the webhook listener's hub grant
// (natsgrant.WebhookListener) and Dispatch's, as a listener with the GitHub webhook route opens it:
// Dispatch's user makes the bucket, as a hub's buckets are made before a listener starts, and the
// store connects as the listener's user. name names the two grants.
func openUnderListenerGrant(t *testing.T, name string) *Store {
	t.Helper()
	storeSeed, storePublic := testnkeys.User(t)
	adminSeed, adminPublic := testnkeys.User(t)
	listener := natsgrant.WebhookListener(name)
	dispatch := natsgrant.Dispatch(name + "-dispatch")
	_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: storePublic, Publish: listener.Publish, Subscribe: listener.Subscribe},
		testnats.StaticUser{NKey: adminPublic, Publish: dispatch.Publish, Subscribe: dispatch.Subscribe},
	), []string{"-js"}, false)

	// Each connect tries until the server answers, within the binary's deadline
	// (testnats.AwaitConnectSeed).
	admin, err := testnats.AwaitConnectSeed(t, uri, adminSeed)
	if err != nil {
		t.Fatalf("connect as Dispatch's user: %v", err)
	}
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("Dispatch's user's JetStream: %v", err)
	}
	if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Storage: natsgo.FileStorage, TTL: time.Hour}); err != nil {
		t.Fatalf("Dispatch's user makes the CI bucket: %v", err)
	}

	conn, err := testnats.AwaitConnectSeed(t, uri, storeSeed)
	if err != nil {
		t.Fatalf("connect as the webhook listener's user: %v", err)
	}
	t.Cleanup(conn.Close)
	s, err := Open(t.Context(), conn, logging.New("test"), WithReplicas(1), WithTTL(time.Hour), WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the CI store under the webhook listener's grant: %v", err)
	}
	t.Cleanup(s.StopWatch)
	return s
}

// A listener with the GitHub webhook route opens the CI store under its hub grant
// (natsgrant.WebhookListener), and the held line of a stuck head names what holds it, read whole:
// every read the line makes is one that grant holds. A read the grant refuses waits out its request
// and leaves a WARN from the row with record_unread, which this row fails.
func TestTheHeldLineUnderTheWebhookListenersGrantNamesWhatHoldsTheHead(t *testing.T) {
	s := openUnderListenerGrant(t, "cistore-grant")
	// The expiry sweep's read of the bucket's MaxAge is a STREAM.INFO the grant holds.
	if err := s.learnMaxAge(); err != nil {
		t.Fatalf("read the bucket's MaxAge under the webhook listener's grant: %v", err)
	}
	if got := s.maxAge.Load(); got != time.Hour.Milliseconds() {
		t.Fatalf("the store read a MaxAge of %d ms, want the bucket's hour", got)
	}

	h := head{owner: "example-org", repo: "example-repo", number: "80", sha: "dddddddddddddddddddddddddddddddddddddddd"}
	if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, "build", "904", "https://example.test/904", "in_progress", "", "2026-11-22T00:05:00Z"); err != nil {
		t.Fatalf("record the running check: %v", err)
	}
	quiet := time.Now().Add(-heldAfter - time.Minute).UnixMilli()
	if _, _, err := s.casState(h.key(), func(st *State) (bool, error) {
		st.LastEventAt = quiet
		return true, nil
	}); err != nil {
		t.Fatalf("set the head's last event past heldAfter: %v", err)
	}
	testwait.Until(t, "the copy's row of the quiet head", func() (cachedRecord, bool) {
		row, ok := s.cached(h.key())
		return row, ok && row.LastEventAt == quiet
	})

	logs := &logtest.Buffer{}
	runSummaryTick(s, &recPub{}, time.Second, logging.NewWithWriter("test", logs))
	lines := heldLines(logs)
	if len(lines) != 1 {
		t.Fatalf("logged %d held lines, want one:\n%s", len(lines), logs.String())
	}
	var line struct {
		SHA          string   `json:"sha"`
		Running      []string `json:"running"`
		RecordUnread string   `json:"record_unread"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &line); err != nil {
		t.Fatalf("decode the held line %q: %v", lines[0], err)
	}
	if line.SHA != h.sha || line.RecordUnread != "" || strings.Join(line.Running, ",") != "build:in_progress" {
		t.Fatalf("the held line is %s, want one read whole for %s naming build:in_progress", lines[0], h.sha)
	}
}

// A CI delivery that names no pull request goes onto the records of its commit under the webhook
// listener's own grant, which nothing new is granted for: the held write's reads and its
// compare-and-swap are the attributed write's, and its read of a missing record from the stream's
// leader (bus.KeyValue.GetFromLeader), which a copy behind the leader makes it take here, is a
// stream message get the grant holds. A refused call would fail the write within its wait.
func TestAHeldWriteUnderTheWebhookListenersGrantReachesTheRecordOfItsCommit(t *testing.T) {
	s := openUnderListenerGrant(t, "cistore-held-grant")
	if err := s.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("cache not ready: %v", err)
	}
	h := head{owner: "example-org", repo: "example-repo", number: "81", sha: heldCommit2}
	if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, "build", "905", "https://example.test/905", "completed", "success", "2026-11-22T00:05:00Z"); err != nil {
		t.Fatalf("record the pull request's run: %v", err)
	}
	waitCacheChecks(t, s, h.owner, h.repo, h.number, h.sha, 1)
	stale := &staleKV{KeyValue: s.watcher.KV().Legacy(), key: h.key()}
	useKV(t, s, stale)
	heads, err := s.RecordHeld(t.Context(), heldRun(h.owner, h.repo, h.sha))
	if err != nil || len(heads) != 1 || heads[0].Number != h.number {
		t.Fatalf("RecordHeld under the webhook listener's grant answered %+v, %v, want #%s written", heads, err, h.number)
	}
	if stale.reads.Load() == 0 {
		t.Fatal("the held write read nothing through the stale copy, so this row took no leader read")
	}
	if run, held := getState(t, s, h.owner, h.repo, h.number, h.sha).Checks["lint"]; !held || run.CheckRunID != 500 {
		t.Fatalf("the record of %s holds lint %+v under the grant, want the held run 500", h.key(), run)
	}
}
