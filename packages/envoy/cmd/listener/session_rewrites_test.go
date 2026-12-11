package main

// The rows of the rewrites a listener makes of a session's entry, unchanged, for a cause it met on
// a session another listener may answer (sessionRewrites): the rows of a filter write whose fence
// ends unconfirmed on one listener while another answers the session, and the rules of the
// rewrites themselves on a fake clock. The rows of a consumer another listener deletes and creates
// again are in consumer_repair_rewrite_test.go, on the helpers of this file.
//
// A rewrite changes no byte of the entry and moves its revision alone, so the answering listener's
// next compare-and-swap at the revision it keeps is lost and it registers the session in full. Each
// row reads what the rewrite did on the server, through a connection of its own, and reads its
// count on envoy_session_consumer_repair_rewrites_total against the compare-and-swaps the
// listener's session handle saw sent (bucketWriteProbe), so a write whose answer was lost after it
// landed is one attempt, not two.
//
// A row waits for a rewrite of the code under test only where the wait also ends once the rewrites
// hold nothing to wait for (awaitInBackground): a rewrite that is never asked for then fails the row
// on the assertion that reads it, rather than holding the row until the give-up.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The lines a rewrite writes at WARN, each naming the session: one for each attempt that fails,
// and one at the stop for each rewrite the stop ends unlanded or a cause after close asks for.
const (
	rewriteTriedAgainLine = "session entry rewrite failed; it is tried again"
	rewriteStoppedLine    = "session entry rewrite not made: the listener stopped"
)

// rewriteReadBound bounds each bucket read of a listener whose connections a row freezes: its
// interest registry's reads (store.WithRequestWait), the fence's among them, and its client's reads
// from a stream's leader (bus.WithBucketReadTimeout), a rewrite's among them. A read made through a
// frozen proxy then fails within it rather than waiting for the restore, which would deliver what
// the proxy held. It holds for every read of the rig from its setup on, so it is a second rather
// than less, which a loaded runner's setup reads still fit in.
const rewriteReadBound = time.Second

// rewriteRig is a listener of a rewrite row: a cause rig whose rewrites are wired as main wires
// them (sessionRewrites, on the real clock, counted on the rig's own
// envoy_session_consumer_repair_rewrites_total), whose session handle records each write it sends
// (sends), and, where the row asks, whose main client and interest registry each reach the server
// through a proxy of its own, so a row freezes the registry's reads without the client's writes, or
// both.
type rewriteRig struct {
	*causeRig
	rewrites *sessionRewrites
	sends    *bucketWriteProbe
	// client and interests are the proxies of the main client and of the interest registry's own
	// connection; nil on a rig the row does not proxy.
	client, interests *testnats.Proxy
}

func newRewriteRig(t *testing.T, url string, owns, proxied bool) *rewriteRig {
	t.Helper()
	return newRewriteRigWith(t, url, owns, proxied, causeRigConfig{})
}

// newRewriteRigWith is newRewriteRig with cfg asked of its cause rig beside what the rewrite rig
// sets itself: its session handle's wrapper, and where the row proxies it, its connections' proxies
// and read bounds.
func newRewriteRigWith(t *testing.T, url string, owns, proxied bool, cfg causeRigConfig) *rewriteRig {
	t.Helper()
	r := &rewriteRig{sends: &bucketWriteProbe{}}
	cfg.sessionOptions = append(cfg.sessionOptions, session.WithSessionBucketWrap(r.sends.wrap))
	if proxied {
		r.client, r.interests = testnats.StartProxy(t, url), testnats.StartProxy(t, url)
		cfg.clientURL, cfg.interestURL = r.client.URL(), r.interests.URL()
		cfg.clientOptions = []bus.ConnectOption{bus.WithBucketReadTimeout(rewriteReadBound)}
		cfg.storeOptions = []store.OpenOption{store.WithRequestWait(rewriteReadBound)}
	}
	r.causeRig = newCauseRig(t, url, owns, cfg)
	r.rewrites = wireSessionRewrites(t, r.causeRig)
	return r
}

// wireSessionRewrites gives rig's session delivery the rewrites main gives every listener
// (sessionRewrites, on the real clock, counted on the rig's own
// envoy_session_consumer_repair_rewrites_total), stopped, closed and awaited at the row's end as
// the ordered stop does, and answers them.
func wireSessionRewrites(t *testing.T, rig *causeRig) *sessionRewrites {
	t.Helper()
	rewrites := newSessionRewrites(rig.harness.sessions, clock.Real(), rig.deps.checkCounters.SessionConsumerRepairRewrites, rig.harness.config.logger)
	rig.deps.consumers.rewrites = rewrites
	t.Cleanup(func() {
		rewrites.stopping()
		rewrites.close()
		rewrites.await(testwait.Context(t))
	})
	return rewrites
}

// window opens a rewriteWindow on the rig's writes of keys.
func (r *rewriteRig) window(t *testing.T, keys ...string) *rewriteWindow {
	t.Helper()
	return newRewriteWindow(t, r.sends, r.met, keys...)
}

// warned counts the rig's WARN lines that begin with line and name sessionID.
func (r *rewriteRig) warned(line, sessionID string) int {
	return len(edgeSessionLogLines(r.harness.logs.String(), "WARN", line, sessionID))
}

// parts are the rig's parts the ordered stop takes (stopListener): server, which the row built over
// the rig's routes, the main client its session registry writes through, a role lane holding the
// forwards alone as an edge listener's does, the session delivery and the rewrites; every other
// part is left out, which each stop step accepts.
func (r *rewriteRig) parts(server *http.Server) listenerParts {
	return listenerParts{
		server:   server,
		client:   r.harness.client,
		lane:     roleLane{forwards: r.harness.config.roleForwards},
		delivery: r.deps.consumers,
		rewrites: r.rewrites,
	}
}

// rewriteWindow is what a row reads of a listener's rewrites from a point on: the compare-and-swaps
// of keys its session handle sent, how each ended, and the rise of its
// envoy_session_consumer_repair_rewrites_total beside them.
type rewriteWindow struct {
	sends   *bucketWriteProbe
	met     *metrics.Registry
	keys    []string
	from    int
	counted int64
}

func newRewriteWindow(t *testing.T, sends *bucketWriteProbe, met *metrics.Registry, keys ...string) *rewriteWindow {
	t.Helper()
	sends.mu.Lock()
	from := len(sends.attempts)
	sends.mu.Unlock()
	return &rewriteWindow{sends: sends, met: met, keys: keys, from: from, counted: repairRewritesCounted(t, met)}
}

func repairRewritesCounted(t *testing.T, met *metrics.Registry) int64 {
	t.Helper()
	return termCounter(t, met, "envoy_session_consumer_repair_rewrites_total", "")
}

// sent is the compare-and-swaps of the window's keys sent since it opened, those of key alone where
// key is named, and the count of each way they ended: "answered", "refused", "lost" for one that
// landed and whose answer did not come back, and "failed" for one that failed before it reached
// the server (bucketWriteProbe).
func (w *rewriteWindow) sent(key ...string) (int, map[string]int) {
	keys := w.keys
	if len(key) > 0 {
		keys = key
	}
	w.sends.mu.Lock()
	defer w.sends.mu.Unlock()
	outcomes := map[string]int{}
	sent := 0
	for _, attempt := range w.sends.attempts[w.from:] {
		if attempt.write.kind == "Update" && slices.Contains(keys, attempt.write.key) {
			sent++
			outcomes[attempt.outcome]++
		}
	}
	return sent, outcomes
}

// requireCounted fails the row unless the counter rose by exactly the compare-and-swaps the window
// saw sent, and at least least of them were sent.
func (w *rewriteWindow) requireCounted(t *testing.T, what string, least int) {
	t.Helper()
	sent, outcomes := w.sent()
	rise := repairRewritesCounted(t, w.met) - w.counted
	t.Logf("%s: %d compare-and-swaps of %v sent (%v); envoy_session_consumer_repair_rewrites_total +%d", what, sent, w.keys, outcomes, rise)
	if rise != int64(sent) {
		t.Errorf("%s: envoy_session_consumer_repair_rewrites_total rose by %d, want %d, one for each compare-and-swap sent (%v)", what, rise, sent, outcomes)
	}
	if sent < least {
		t.Errorf("%s: %d compare-and-swaps of %v were sent, want at least %d", what, sent, w.keys, least)
	}
}

// storedEntry is a session entry as the bucket holds it: its revision and its bytes.
type storedEntry struct {
	revision uint64
	value    []byte
}

// sessionStore reads and writes the session bucket on a connection of the row's own, past every
// listener's proxy and bucket wrapper.
type sessionStore struct {
	js natsgo.JetStreamContext
	kv natsgo.KeyValue
}

func openSessionStore(t *testing.T, url string) sessionStore {
	t.Helper()
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	return sessionStore{js: js, kv: kv}
}

func (s sessionStore) entry(t *testing.T, sessionID string) storedEntry {
	t.Helper()
	entry, err := s.kv.Get(sessionID)
	if err != nil {
		t.Fatalf("read the entry of %s: %v", sessionID, err)
	}
	return storedEntry{revision: entry.Revision(), value: slices.Clone(entry.Value())}
}

// writes is the last sequence of the session bucket's stream, which each write of the bucket moves
// by one; a row's session is the one session of its account.
func (s sessionStore) writes(t *testing.T) uint64 {
	t.Helper()
	info, err := s.js.StreamInfo("KV_" + bus.SessionBucket)
	if err != nil {
		t.Fatalf("read the session bucket's stream: %v", err)
	}
	return info.State.LastSeq
}

// requireRewritten fails the row unless the entry of sessionID stands at a revision past before's
// with before's bytes, as a rewrite that landed leaves it: its registration time and every key of
// it, those this build does not know among them, as they were.
func (s sessionStore) requireRewritten(t *testing.T, sessionID string, before storedEntry, what string) storedEntry {
	t.Helper()
	after := s.entry(t, sessionID)
	if after.revision <= before.revision {
		t.Errorf("%s: the entry of %s stands at revision %d, where it stood before: no rewrite landed", what, sessionID, after.revision)
	}
	if !bytes.Equal(after.value, before.value) {
		t.Errorf("%s: the entry of %s changed from %s to %s, want its bytes kept", what, sessionID, before.value, after.value)
	}
	return after
}

// openInterestBucket is a handle of the interest bucket on a connection of the row's own.
func openInterestBucket(t *testing.T, url string) natsgo.KeyValue {
	t.Helper()
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	return kv
}

// causePause holds a hook the first time it runs for one session, until the row releases it. A
// hook runs on whatever goroutine the code under test runs it on, so the pause calls nothing that
// ends the test: the row does what the moment needs on its own goroutine (a registration on the
// other listener, a freeze, a read) and then releases it. A hook that names no session calls it
// with "", which a pause made for "" takes.
type causePause struct {
	sessionID        string
	bound            context.Context
	reached, resumed chan struct{}
	reach, resume    sync.Once
}

func newCausePause(t *testing.T, sessionID string) *causePause {
	t.Helper()
	p := &causePause{sessionID: sessionID, bound: testwait.Context(t), reached: make(chan struct{}), resumed: make(chan struct{})}
	t.Cleanup(p.release)
	return p
}

// hold is the hook.
func (p *causePause) hold(sessionID string) {
	if sessionID != p.sessionID {
		return
	}
	first := false
	p.reach.Do(func() {
		close(p.reached)
		first = true
	})
	if !first {
		return
	}
	select {
	case <-p.resumed:
	case <-p.bound.Done():
	}
}

func (p *causePause) release() { p.resume.Do(func() { close(p.resumed) }) }

// reachedBefore waits until the hook holds, or until done closes because the work the hook is part
// of ended without it, and answers whether it holds.
func (p *causePause) reachedBefore(t *testing.T, what string, done <-chan struct{}) bool {
	t.Helper()
	return closedFirst(t, what, p.reached, done)
}

// closedFirst waits until want or done closes, and answers whether want did; want wins where both
// have.
func closedFirst(t *testing.T, what string, want, done <-chan struct{}) bool {
	t.Helper()
	var came bool
	testwait.Until(t, what, func() (string, bool) {
		select {
		case <-want:
			came = true
			return "it came", true
		default:
		}
		select {
		case <-done:
			return "the work it is part of returned first", true
		default:
		}
		return "neither has come", false
	})
	return came
}

// awaitInBackground runs the rewrites' await on a goroutine of its own, on the test's bound, and
// answers the channel its return closes: at once where the rewrites hold nothing, else once every
// rewrite they hold has ended. A row that waits for a rewrite's line or timer waits for that
// channel beside it, so a rewrite never asked for ends the wait.
func awaitInBackground(t *testing.T, rewrites *sessionRewrites) <-chan struct{} {
	t.Helper()
	ctx := testwait.Context(t)
	idle := make(chan struct{})
	go func() {
		defer close(idle)
		rewrites.await(ctx)
	}()
	return idle
}

// awaitWarnedOrIdle waits until warned counts more than before, or idle closes, and answers whether
// the count rose.
func awaitWarnedOrIdle(t *testing.T, what string, warned func() int, before int, idle <-chan struct{}) bool {
	t.Helper()
	var came bool
	testwait.Until(t, what, func() (string, bool) {
		if n := warned(); n > before {
			came = true
			return fmt.Sprintf("%d lines", n), true
		}
		select {
		case <-idle:
			return "the rewrites hold nothing", true
		default:
		}
		return "no line yet", false
	})
	return came || warned() > before
}

// armedOrIdle waits until n timers due at at are armed on fake, or idle closes, and answers whether
// the timers came.
func armedOrIdle(t *testing.T, what string, fake *clocktest.Fake, at time.Time, n int, idle <-chan struct{}) bool {
	t.Helper()
	var came bool
	testwait.Until(t, what, func() (string, bool) {
		armed := fake.Armed()
		if len(slices.DeleteFunc(slices.Clone(armed), func(due time.Time) bool { return !due.Equal(at) })) >= n {
			came = true
			return fmt.Sprintf("armed %v", armed), true
		}
		select {
		case <-idle:
			return fmt.Sprintf("the work returned, armed %v", armed), true
		default:
		}
		return fmt.Sprintf("armed %v", armed), false
	})
	return came
}

// routeCall is a request a row serves on a rig's routes on a goroutine of its own, so a hook can
// hold it: done closes once it is answered, and recorder holds the answer then.
type routeCall struct {
	done     chan struct{}
	recorder *httptest.ResponseRecorder
}

func sendAsync(rig *causeRig, method, path, body string) *routeCall {
	call := &routeCall{done: make(chan struct{})}
	go func() {
		defer close(call.done)
		call.recorder = rig.send(method, path, body, nil)
	}()
	return call
}

// httpCall is a request a row sends through a real HTTP server on a goroutine of its own: done
// closes once it is answered, and status and err hold its answer then.
type httpCall struct {
	done   chan struct{}
	status int
	err    error
}

func postThrough(server *httptest.Server, path, body string) *httpCall {
	call := &httpCall{done: make(chan struct{})}
	go func() {
		defer close(call.done)
		response, err := server.Client().Post(server.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			call.err = err
			return
		}
		_ = response.Body.Close()
		call.status = response.StatusCode
	}()
	return call
}

// The topics the rows of TestAnUnconfirmedFilterWriteOnAnotherListenerSendsTheNextHeartbeatToTheFullPath
// follow: kept stays in every row, dropped is the one an unsubscribe removes, added is the one the
// answering listener's newer row adds, and leaving is a GitHub repository's that the edge prune
// removes.
const (
	rewriteKept    = "notifications.team.rewrite-kept"
	rewriteDropped = "notifications.team.rewrite-dropped"
	rewriteAdded   = "notifications.team.rewrite-added"
)

var rewriteLeaving = contracts.GithubRepositoryPrefix("acme", "two") + ".>"

// TestAnUnconfirmedFilterWriteOnAnotherListenerSendsTheNextHeartbeatToTheFullPath runs two
// listeners on one server's account: the answering listener holds its machine's durable binding,
// relays the session's consumer and answers its heartbeats, and the writing listener makes a write
// of the session consumer's filter, built from an older interest row, that its fence cannot
// confirm, while the answering listener stores a newer row before that write lands. One row for
// each end the fence leaves unconfirmed - its read of the row failing after the write landed, the
// row moving past its passes, the session's lock not free after an earlier write that landed with
// its answer lost, and the unsubscribe's and the administrative route's refollow whose step did not
// answer - and four for the rewrite's own rules: a request cancelled before the rewrite could land,
// a rewrite whose first attempt failed, the ordered stop with a rewrite in its backoff, and a key
// value loop's pass that asks for one only once the stop waits for it.
//
// In each the writing listener rewrites the entry unchanged, its bytes kept and its revision moved,
// and counts each compare-and-swap it sends; the answering listener's next heartbeat takes the full
// path and leaves the consumer filtering on the newer row, a message stored on the topic that row
// added reaches the session, and the heartbeat after takes the unchanged path.
func TestAnUnconfirmedFilterWriteOnAnotherListenerSendsTheNextHeartbeatToTheFullPath(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"FenceReadFails", rewriteRowReadFails},
		{"RowMovesPastThePasses", rewriteRowOutOfPasses},
		{"LockNotFree", rewriteRowLockNotFree},
		{"UnsubscribeRefollowUnanswered", rewriteRowUnsubscribeUnanswered},
		{"AdministrativeRefollowUnanswered", rewriteRowAdminUnanswered},
		{"RequestCancelled", rewriteRowRequestCancelled},
		{"FirstAttemptFails", rewriteRowRetry},
		{"OrderedStop", rewriteRowOrderedStop},
		{"LateProducerAtTheStop", rewriteRowLateProducer},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

// filterRewriteRow is one row of that test: the answering listener (causeCase's a), which keeps s,
// and the writing listener, whose main client and interest registry each reach the server through
// a proxy of its own.
type filterRewriteRow struct {
	*causeCase
	writer  *rewriteRig
	s       *causeSession
	store   sessionStore
	standIn *sessionStandIn
	window  *rewriteWindow
	// newer is the topics of the newer row the answering listener stored, and before the entry as
	// that registration left it; stored says it did.
	newer  []string
	before storedEntry
	stored bool
}

func newFilterRewriteRow(t *testing.T, name string, topics ...string) *filterRewriteRow {
	t.Helper()
	c := newCauseCase(t, causeRigConfig{})
	writer := newRewriteRig(t, c.url, false, true)
	s := newCauseSession(t, "rewrite-"+name, topics...)
	c.keep(t, s)
	r := &filterRewriteRow{causeCase: c, writer: writer, s: s, store: openSessionStore(t, c.url), standIn: startSessionStandIn(t, c.url, s.id, answerDone)}
	testwait.Eventually(t, "the writing listener's copies to hold the entry and the interest row of "+s.id, func() bool {
		_, err := writer.harness.sessions.Get(s.id)
		_, cached := writer.harness.registry.Cached(s.id)
		return err == nil && cached
	})
	r.window = writer.window(t, s.id)
	return r
}

// storeNewer has the answering listener store the newer row - a full registration of the topics
// keep and rewriteAdded, which it then keeps - and reads the entry that registration wrote.
func (r *filterRewriteRow) storeNewer(t *testing.T, keep ...string) {
	t.Helper()
	topics := append(slices.Clone(keep), rewriteAdded)
	newer := r.s.body.with("topics", topics)
	r.wire.syncConsumer(t, r.writer.deps.consumers.consumers)
	r.registerBody(t, r.s, newer, "the answering listener's registration of a newer row, under the writing listener's filter write", wantFullPath)
	r.s.body, r.newer = newer, topics
	r.before = r.store.entry(t, r.s.id)
	r.stored = true
}

// awaitRewrites waits for the writing listener's rewrites to end: at once where they hold nothing.
func (r *filterRewriteRow) awaitRewrites(t *testing.T) {
	t.Helper()
	r.writer.rewrites.await(testwait.Context(t))
	r.wire.syncConsumer(t, r.writer.deps.consumers.consumers)
}

// requireRestored requires what every row requires once the writing listener's write has ended and
// its rewrites have ended.
func (r *filterRewriteRow) requireRestored(t *testing.T, cause string) {
	t.Helper()
	if !r.stored {
		t.Fatalf("the plant did not take: the answering listener stored no newer row of %s under the writing listener's write", r.s.id)
	}
	r.store.requireRewritten(t, r.s.id, r.before, "the writing listener's rewrite after "+cause)
	r.window.requireCounted(t, "the writing listener's rewrites after "+cause, 1)
	r.register(t, r.s, "the answering listener's heartbeat after "+cause, wantFullPath)
	want := bus.SessionConsumerFilters(append([]string{contracts.LegacyAgentSubject(r.s.id)}, r.newer...))
	if got := r.a.filters(t, r.s.id); !slices.Equal(got, want) {
		t.Errorf("after that heartbeat the consumer of %s filters on %v, want the newer row's %v", r.s.id, got, want)
	} else {
		item, _ := r.a.storeEvent(t, rewriteAdded)
		frame := r.standIn.receive(t, 1)[0]
		if frame.item.EventID != item.EventID || frame.item.Topic != rewriteAdded {
			t.Errorf("the session was handed %s on %s, want the message %s stored on %s", frame.item.EventID, frame.item.Topic, item.EventID, rewriteAdded)
		}
	}
	r.register(t, r.s, "the answering listener's heartbeat after that full registration", wantUnchangedPath)
}

// The fence's read of the row fails after the write landed: the writing listener's interest
// registry is frozen once the unsubscribe's refollow has written the older row's filter, as
// TestAWriteThatLandedWhoseReadOfTheBucketFailsNamesTheSessionTheRevisionAndTheError builds it,
// with the registry on a connection of its own so the rewrite's connection stays up.
func rewriteRowReadFails(t *testing.T) {
	r := newFilterRewriteRow(t, "read-fails", rewriteKept, rewriteDropped)
	var read, updated atomic.Bool
	// The unsubscribe is served on the test goroutine, so these hooks run on it.
	r.writer.hooks.afterStoredRowRead.set(func(string) {
		if read.CompareAndSwap(false, true) {
			r.storeNewer(t, rewriteKept)
		}
	})
	r.writer.hooks.afterFilterUpdate.set(func(string) {
		if updated.CompareAndSwap(false, true) {
			r.writer.interests.Freeze()
		}
	})
	unjudged := r.writer.logCount(causeFilterUnjudged, r.s.id)
	r.writer.postOK(t, "/v1/interests/unsubscribe", unsubscribeBody(t, r.s.id, rewriteDropped))
	r.writer.hooks.afterStoredRowRead.set(nil)
	r.writer.hooks.afterFilterUpdate.set(nil)
	requireCauseLogged(t, r.writer.causeRig, r.s, causeFilterUnjudged, unjudged)
	r.writer.interests.Restore()
	r.awaitRewrites(t)
	r.requireRestored(t, "a filter write whose fence could not read the row again")
}

// The row moves under each of the fence's passes, the last time by the answering listener's newer
// row, so the write the fence ends on is the filter of the row that registration replaced.
func rewriteRowOutOfPasses(t *testing.T) {
	r := newFilterRewriteRow(t, "passes", rewriteKept)
	interests := openInterestBucket(t, r.url)
	var passes atomic.Int32
	// The filter write is made on the test goroutine, so this hook runs on it.
	r.writer.hooks.afterStoredRowRead.set(func(string) {
		switch pass := passes.Add(1); {
		case pass < filterFenceAttempts:
			if err := putStoredAgain(interests, r.s.id); err != nil {
				t.Errorf("move the interest row of %s under pass %d: %v", r.s.id, pass, err)
			}
		case pass == filterFenceAttempts:
			r.storeNewer(t, rewriteKept)
		}
	})
	exhausted := r.writer.logCount(fenceExhaustionLine, r.s.id)
	err := r.writer.deps.consumers.storedFilterWrite(testwait.Context(t), r.writer.harness.registry, r.s.id, filterAfterUnsubscribe)
	r.writer.hooks.afterStoredRowRead.set(nil)
	if !errors.Is(err, errFilterOlderRow) {
		t.Errorf("the filter write ended %v, want the older-row end of a row that moved past its passes", err)
	}
	requireCauseLogged(t, r.writer.causeRig, r.s, fenceExhaustionLine, exhausted)
	r.awaitRewrites(t)
	r.requireRestored(t, "a filter write whose row moved past the fence's passes")
}

// The session's lock is not free: an earlier filter write of the writing listener, built from the
// older row, holds it, and landed over the newer row's filter with its answer lost, so it judged
// nothing; the row lands that write through the listener's own consumer connection while it holds
// the lock as that write does. A filter write that then times out on the lock sends nothing of its
// own.
func rewriteRowLockNotFree(t *testing.T) {
	r := newFilterRewriteRow(t, "lock", rewriteKept)
	ctx := testwait.Context(t)
	delivery := r.writer.deps.consumers
	fake := clocktest.New(time.Now())
	delivery.clock = fake
	var unlock sync.Once
	held := delivery.locks.lock(r.s.id)
	t.Cleanup(func() { unlock.Do(held) })
	r.storeNewer(t, rewriteKept)
	if err := delivery.consumers.UpdateFilter(ctx, r.s.id, sessionConsumerFilter(r.s.id, []string{rewriteKept})); err != nil {
		t.Fatalf("land the earlier write's filter of the older row: %v", err)
	}
	refused := r.writer.logCount(lockNotFreeLine, r.s.id)
	done := make(chan error, 1)
	go func() {
		done <- delivery.storedFilterWrite(ctx, r.writer.harness.registry, r.s.id, filterAfterUnsubscribe)
	}()
	until := fake.Now().Add(sendRequestBound(sessionConsumerCallTimeout))
	fake.AwaitArmedAt(t, "the filter write's wait for the session's lock", until)
	fake.Set(until)
	if err := testwait.Receive(t, "the filter write's wait for the session's lock to end", done); err == nil {
		t.Errorf("the filter write of %s ended nil while the session's lock was held", r.s.id)
	}
	unlock.Do(held)
	requireCauseLogged(t, r.writer.causeRig, r.s, lockNotFreeLine, refused)
	r.awaitRewrites(t)
	r.requireRestored(t, "a filter write that found the session's lock taken")
}

// unansweredStep has the first pass of the writing listener's filter write meet a step that does
// not answer: once that pass has read the row, the answering listener stores the newer row, and the
// pass's update, built from the older row, lands with its answer lost - the row lands it through
// the listener's own consumer connection, and the listener's own call then fails unsent with the
// reconnect nats.go answers a request whose connection went (bus.ErrReconnecting). older is the
// older row's topics. The route that makes the write is served on the test goroutine, so the hook
// runs on it.
func (r *filterRewriteRow) unansweredStep(t *testing.T, older []string) {
	t.Helper()
	consumers := r.writer.deps.consumers.consumers
	var read atomic.Bool
	r.writer.hooks.afterStoredRowRead.set(func(string) {
		if !read.CompareAndSwap(false, true) {
			return
		}
		r.storeNewer(t, rewriteKept)
		if err := consumers.UpdateFilter(testwait.Context(t), r.s.id, sessionConsumerFilter(r.s.id, older)); err != nil {
			t.Errorf("land the older row's filter of %s: %v", r.s.id, err)
			return
		}
		consumers.SetInfoFault(func(consumer string) error {
			if consumer == r.s.consumer {
				return bus.ErrReconnecting
			}
			return nil
		})
	})
	t.Cleanup(func() {
		r.writer.hooks.afterStoredRowRead.set(nil)
		consumers.SetInfoFault(nil)
	})
}

// The unsubscribe's refollow whose step does not answer: the route answers 503.
func rewriteRowUnsubscribeUnanswered(t *testing.T) {
	r := newFilterRewriteRow(t, "unsubscribe-unanswered", rewriteKept, rewriteDropped)
	r.unansweredStep(t, []string{rewriteKept})
	recorder := r.writer.send(http.MethodPost, "/v1/interests/unsubscribe", unsubscribeBody(t, r.s.id, rewriteDropped), nil)
	r.writer.hooks.afterStoredRowRead.set(nil)
	r.writer.deps.consumers.consumers.SetInfoFault(nil)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("the plant did not take: the unsubscribe whose refollow did not answer was answered %d %s, want 503", recorder.Code, recorder.Body.String())
	}
	r.awaitRewrites(t)
	r.requireRestored(t, "an unsubscribe whose refollow did not answer")
}

// The administrative route's refollow whose step does not answer, after the route deleted the
// whole row: the route answers 503, and the older row is the one that holds no topic.
func rewriteRowAdminUnanswered(t *testing.T) {
	r := newFilterRewriteRow(t, "admin-unanswered", rewriteKept)
	r.unansweredStep(t, nil)
	recorder := r.writer.send(http.MethodDelete, "/v1/interests/"+r.s.id, "", nil)
	r.writer.hooks.afterStoredRowRead.set(nil)
	r.writer.deps.consumers.consumers.SetInfoFault(nil)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("the plant did not take: the administrative delete whose refollow did not answer was answered %d %s, want 503", recorder.Code, recorder.Body.String())
	}
	r.awaitRewrites(t)
	r.requireRestored(t, "an administrative delete whose refollow did not answer")
}

// freezeAfterUpdate freezes both of the writing listener's proxies once the first pass's update
// has returned: the interest registry's, so the fence's read fails, and the main client's, so the
// rewrite's first attempt fails before its read reaches the server.
func (r *filterRewriteRow) freezeAfterUpdate(t *testing.T) {
	t.Helper()
	var updated atomic.Bool
	r.writer.hooks.afterFilterUpdate.set(func(string) {
		if updated.CompareAndSwap(false, true) {
			r.writer.interests.Freeze()
			r.writer.client.Freeze()
		}
	})
	t.Cleanup(func() { r.writer.hooks.afterFilterUpdate.set(nil) })
}

// restoreProxies restores both of the writing listener's proxies.
func (r *filterRewriteRow) restoreProxies() {
	r.writer.client.Restore()
	r.writer.interests.Restore()
}

// The request that made the unconfirmed write is cancelled while the writing listener's bucket
// connection is frozen, and the connection is restored with the listener running: the rewrite
// lands after it, on the listener's own context.
func rewriteRowRequestCancelled(t *testing.T) {
	r := newFilterRewriteRow(t, "request", rewriteKept, rewriteDropped)
	var read atomic.Bool
	// The unsubscribe is served on the test goroutine, so this hook runs on it.
	r.writer.hooks.afterStoredRowRead.set(func(string) {
		if read.CompareAndSwap(false, true) {
			r.storeNewer(t, rewriteKept)
		}
	})
	r.freezeAfterUpdate(t)
	unjudged := r.writer.logCount(causeFilterUnjudged, r.s.id)
	requestCtx, cancel := context.WithCancel(testwait.Context(t))
	request := httptest.NewRequest(http.MethodPost, "/v1/interests/unsubscribe", strings.NewReader(unsubscribeBody(t, r.s.id, rewriteDropped))).WithContext(requestCtx)
	recorder := httptest.NewRecorder()
	r.writer.mux.ServeHTTP(recorder, request)
	cancel()
	r.writer.hooks.afterStoredRowRead.set(nil)
	if recorder.Code != http.StatusOK {
		t.Errorf("the unsubscribe was answered %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	requireCauseLogged(t, r.writer.causeRig, r.s, causeFilterUnjudged, unjudged)
	r.restoreProxies()
	r.awaitRewrites(t)
	r.requireRestored(t, "a filter write whose request was cancelled before its rewrite could land")
}

// The rewrite's first attempt fails while the request that asked for it is held open before it
// answers; the row restores both connections once that attempt's line is written, and the rewrite
// lands on a later attempt before the request is let go.
func rewriteRowRetry(t *testing.T) {
	r := newFilterRewriteRow(t, "retry", rewriteKept, rewriteDropped)
	rowRead, answer := newCausePause(t, ""), newCausePause(t, r.s.id)
	r.writer.hooks.afterStoredRowRead.set(rowRead.hold)
	t.Cleanup(func() { r.writer.hooks.afterStoredRowRead.set(nil) })
	r.freezeAfterUpdate(t)
	r.writer.deps.beforeUnsubscribeAnswer = answer.hold
	unjudged := r.writer.logCount(causeFilterUnjudged, r.s.id)
	call := sendAsync(r.writer.causeRig, http.MethodPost, "/v1/interests/unsubscribe", unsubscribeBody(t, r.s.id, rewriteDropped))
	if !rowRead.reachedBefore(t, "the refollow to read the row before its update", call.done) {
		t.Fatalf("the plant did not take: the unsubscribe of %s made no filter write", r.s.id)
	}
	r.storeNewer(t, rewriteKept)
	rowRead.release()
	if !answer.reachedBefore(t, "the unsubscribe to stand before it answers", call.done) {
		t.Fatalf("the unsubscribe of %s answered without its hold", r.s.id)
	}
	requireCauseLogged(t, r.writer.causeRig, r.s, causeFilterUnjudged, unjudged)
	idle := awaitInBackground(t, r.writer.rewrites)
	warned := func() int { return r.writer.warned(rewriteTriedAgainLine, r.s.id) }
	if !awaitWarnedOrIdle(t, "the rewrite's failed attempt to write its line", warned, 0, idle) {
		t.Errorf("no attempt of the writing listener's rewrite of %s failed with the line %q while its connections were frozen: its rewrites held nothing", r.s.id, rewriteTriedAgainLine)
	}
	r.restoreProxies()
	testwait.Receive(t, "the writing listener's rewrites to end once its connections are back", idle)
	answer.release()
	testwait.Receive(t, "the unsubscribe to answer", call.done)
	if call.recorder.Code != http.StatusOK {
		t.Errorf("the unsubscribe was answered %d %s, want 200", call.recorder.Code, call.recorder.Body.String())
	}
	r.wire.syncConsumer(t, r.writer.deps.consumers.consumers)
	r.requireRestored(t, "a rewrite whose first attempt failed")
}

// The ordered stop runs in-process on the writing listener's parts while its rewrite waits in its
// backoff, after the attempt that failed while both connections were frozen: the stop is begun, the
// connections are restored, and the rewrite lands before the main client's drain.
func rewriteRowOrderedStop(t *testing.T) {
	r := newFilterRewriteRow(t, "stop", rewriteKept, rewriteDropped)
	server := httptest.NewServer(r.writer.mux)
	t.Cleanup(server.Close)
	rowRead, answer := newCausePause(t, ""), newCausePause(t, r.s.id)
	r.writer.hooks.afterStoredRowRead.set(rowRead.hold)
	t.Cleanup(func() { r.writer.hooks.afterStoredRowRead.set(nil) })
	r.freezeAfterUpdate(t)
	r.writer.deps.beforeUnsubscribeAnswer = answer.hold
	unjudged := r.writer.logCount(causeFilterUnjudged, r.s.id)
	call := postThrough(server, "/v1/interests/unsubscribe", unsubscribeBody(t, r.s.id, rewriteDropped))
	if !rowRead.reachedBefore(t, "the refollow to read the row before its update", call.done) {
		t.Fatalf("the plant did not take: the unsubscribe of %s made no filter write", r.s.id)
	}
	r.storeNewer(t, rewriteKept)
	rowRead.release()
	if !answer.reachedBefore(t, "the unsubscribe to stand before it answers", call.done) {
		t.Fatalf("the unsubscribe of %s answered without its hold", r.s.id)
	}
	requireCauseLogged(t, r.writer.causeRig, r.s, causeFilterUnjudged, unjudged)
	idle := awaitInBackground(t, r.writer.rewrites)
	warned := func() int { return r.writer.warned(rewriteTriedAgainLine, r.s.id) }
	if !awaitWarnedOrIdle(t, "the rewrite's failed attempt to write its line", warned, 0, idle) {
		t.Errorf("no attempt of the writing listener's rewrite of %s failed with the line %q while its connections were frozen: its rewrites held nothing", r.s.id, rewriteTriedAgainLine)
	}
	// The unsubscribe makes no NATS call after its refollow, and the server's shutdown waits for it.
	answer.release()
	testwait.Receive(t, "the unsubscribe to answer", call.done)
	if call.err != nil || call.status != http.StatusOK {
		t.Errorf("the unsubscribe was answered %d (%v), want 200", call.status, call.err)
	}
	// No consumer call follows the refollow; fence it before the stop drains that connection.
	r.wire.syncConsumer(t, r.writer.deps.consumers.consumers)
	drained := make(chan struct{})
	r.writer.harness.client.AddDrainHook(func(context.Context) {
		defer close(drained)
		entry, err := r.store.kv.Get(r.s.id)
		if err != nil {
			t.Errorf("read the entry at the main client's drain: %v", err)
			return
		}
		if entry.Revision() <= r.before.revision {
			t.Errorf("the main client's drain began with %s still at revision %d: its pending rewrite had not finished", r.s.id, entry.Revision())
		}
	})
	stopped := make(chan struct{})
	failedBeforeStop := warned()
	meter := testwait.StartStallMeter(t)
	began := time.Now()
	go func() {
		defer close(stopped)
		stopListener(r.writer.harness.config.logger, r.writer.parts(server.Config), listenerLoops{})
	}()
	// With the connection still frozen, a correct stop interrupts the backoff and makes a
	// further failed attempt before draining. A drain-first stop instead reaches the hook
	// above with the old revision. Restore only once one of those outcomes is observed.
	testwait.Until(t, "the stop to retry the pending rewrite or prematurely drain its client", func() (int, bool) {
		n := warned()
		if n > failedBeforeStop {
			return n, true
		}
		select {
		case <-drained:
			return n, true
		default:
			return n, false
		}
	})
	r.restoreProxies()
	testwait.EndsByItsDeadline(t, meter, "the writing listener's ordered stop", began, stopBudget, stopped)
	if n := r.writer.warned(rewriteStoppedLine, r.s.id); n != 0 {
		t.Errorf("the stop wrote %d lines %q for %s, want none: the rewrite was to land before the main client's drain", n, rewriteStoppedLine, r.s.id)
	}
	r.requireRestored(t, "a rewrite in its backoff when the ordered stop began")
}

// A pass of a key-value loop is still in flight when the ordered stop begins: the edge prune's
// refollow, on a context the stop's loops.stop cancels as main's kvLoopsCtx is, which the row holds
// once its update has returned until the stop waits for the key-value loops' passes
// (beforeKVLoopsWait). Its fence's read then fails on the ended context, and the rewrite it asks
// for lands before the main client's drain. Both listeners stand on one machine; the writing one
// admitted the session, and its repository answer names none of the session's GitHub repositories.
func rewriteRowLateProducer(t *testing.T) {
	url := testnats.URL(t)
	writer := newRewriteRig(t, url, false, true)
	edge := newEdgeRigServingOn(t, []string{"PRIV"}, writer.relayRig)
	edge.relays.setOwned(false)
	const kept = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	s := newCauseSession(t, "rewrite-late", kept, rewriteLeaving)
	token := edge.personToken(s.id, "PRIV")
	if response := edge.call(t, http.MethodPost, token, "/v1/interests/subscribe", s.encoded(t, s.body)); response.Code != http.StatusOK {
		t.Fatalf("admit the session on the edge listener: %d %s", response.Code, response.Body.String())
	}
	s.caller = &ciphertoken.Caller{Session: s.id, Person: "outside@example.com", ProjectScope: ciphertoken.ProjectScopePerson, Projects: []string{"PRIV"}}
	c := newCauseCaseOn(t, url, causeRigConfig{})
	c.keep(t, s)
	r := &filterRewriteRow{causeCase: c, writer: writer, s: s, store: openSessionStore(t, url), standIn: startSessionStandIn(t, url, s.id, answerDone)}
	r.window = writer.window(t, s.id)
	// Complete the reader's initial pass, then read the answer that drops acme/two. Its next
	// prune is the in-flight pass controlled below, not the reader's refresh loop.
	edge.tick(t)
	edge.repositories.answer("PRIV", "acme/pub")
	edge.tick(t)
	testwait.Eventually(t, "the edge's interest copy to hold the admitted session", func() bool {
		_, found := writer.harness.registry.Cached(s.id)
		return found
	})
	server := httptest.NewServer(r.writer.mux)
	t.Cleanup(server.Close)
	rowRead, updated := newCausePause(t, ""), newCausePause(t, "")
	r.writer.hooks.afterStoredRowRead.set(rowRead.hold)
	r.writer.hooks.afterFilterUpdate.set(updated.hold)
	t.Cleanup(func() {
		r.writer.hooks.afterStoredRowRead.set(nil)
		r.writer.hooks.afterFilterUpdate.set(nil)
	})
	unjudged := r.writer.logCount(causeFilterUnjudged, r.s.id)
	passCtx, cancelPass := context.WithCancel(context.Background())
	t.Cleanup(cancelPass)
	passDone := make(chan struct{})
	go func() {
		defer close(passDone)
		pruneEdgeInterests(passCtx, r.writer.deps, "test-machine")
	}()
	if !rowRead.reachedBefore(t, "the prune's refollow to read the row before its update", passDone) {
		t.Fatalf("the plant did not take: the edge prune made no filter write of %s", r.s.id)
	}
	r.storeNewer(t, kept, rewriteLeaving)
	rowRead.release()
	if !updated.reachedBefore(t, "the prune's refollow to stand once its update returned", passDone) {
		t.Fatalf("the prune's refollow of %s ended without its hold", r.s.id)
	}
	// The update returned before this hold. Fence it while B's consumer connection is still open.
	r.wire.syncConsumer(t, r.writer.deps.consumers.consumers)
	waits := make(chan struct{})
	var waiting sync.Once
	loops := listenerLoops{
		stop:              cancelPass,
		kvLoopsDone:       []<-chan struct{}{passDone},
		beforeKVLoopsWait: func() { waiting.Do(func() { close(waits) }) },
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stopListener(r.writer.harness.config.logger, r.writer.parts(server.Config), loops)
	}()
	testwait.Receive(t, "the ordered stop to wait for the key-value loops' passes", waits)
	updated.release()
	testwait.Receive(t, "the writing listener's ordered stop to return", stopped)
	requireCauseLogged(t, r.writer.causeRig, r.s, causeFilterUnjudged, unjudged)
	r.requireRestored(t, "a key-value loop's filter write that ended unconfirmed while the ordered stop waited for it")
}

// TestSessionRewritesFoldTryAgainAndStopWithTheListener holds the rules of the rewrites a listener
// keeps (sessionRewrites), each row on a session registry of its own and a fake clock it moves: a
// cause while a write is in flight queues one more write, and causes while a rewrite has not sent
// fold into one write; a refused or unanswered write is tried again after 1, 2 and 4 seconds, each
// failed attempt writing its line with the session's id; an entry that is gone ends the rewrite
// with no write; stopping cuts every wait short and tries again with none, and a cause after it is
// taken until close; await returns once every rewrite has ended, or at its bound with the stop's
// line for each rewrite left; a cause before close is taken while await waits, and one after close
// is turned away with that line; and a rewrite that ended leaves nothing behind it, so the next
// cause of its session sends a write of its own. Each row reads the writes sent, how they ended and
// what the bucket holds, and the counter against the writes sent.
func TestSessionRewritesFoldTryAgainAndStopWithTheListener(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"CausesBeforeTheFirstSendFold", rewritesRowBeforeFirstSend},
		{"CausesDuringAWriteQueueOneMore", rewritesRowInFlight},
		{"CausesBeforeTheNextWriteFold", rewritesRowFoldPending},
		{"TriedAgainAfterOneTwoAndFourSeconds", rewritesRowBackoff},
		{"EntryGoneEndsWithNoWrite", rewritesRowGone},
		{"StoppingCutsEveryWaitShort", rewritesRowStopping},
		{"AwaitBoundAndClose", rewritesRowAwaitAndClose},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

// rewritesRig is a sessionRewrites over a session registry of its own: its waits on a fake clock
// the row moves, each compare-and-swap of its session handle seen by sends and counted on its own
// envoy_session_consumer_repair_rewrites_total, and its lines in the harness's log. raw is the
// session bucket on the same connection, past the handle's wrapper.
type rewritesRig struct {
	harness  listenerDeliveryHarness
	clock    *clocktest.Fake
	sends    *bucketWriteProbe
	met      *metrics.Registry
	raw      natsgo.KeyValue
	rewrites *sessionRewrites
}

func newRewritesRig(t *testing.T) *rewritesRig {
	t.Helper()
	return newRewritesRigOn(t, setupPublishTestClient(t))
}

func newRewritesRigOn(t *testing.T, client *bus.Client) *rewritesRig {
	t.Helper()
	r := &rewritesRig{clock: clocktest.New(time.Now()), sends: &bucketWriteProbe{}, met: metrics.New()}
	r.harness = newListenerDeliveryHarnessOn(t, client, session.WithSessionBucketWrap(r.sends.wrap))
	raw, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	r.raw = raw
	r.rewrites = newSessionRewrites(r.harness.sessions, r.clock, newProductionCheckCounters(r.met).SessionConsumerRepairRewrites, r.harness.config.logger)
	t.Cleanup(func() {
		r.rewrites.stopping()
		r.rewrites.close()
		r.rewrites.await(testwait.Context(t))
	})
	return r
}

// session names a session of the row's.
func (r *rewritesRig) session(name string) string { return "ses_rewrites_" + name + "_" + id.New() }

// entry writes a writer's entry of sessionID through the raw handle - its registration time an hour
// before the fake's moment and a key this build does not know beside its own - and answers it as
// the bucket holds it.
func (r *rewritesRig) entry(t *testing.T, sessionID string) storedEntry {
	t.Helper()
	value := fmt.Appendf(nil, `{"session_id":%q,"machine_id":"test-machine","updated_at":%d,"projects":null,"rewrite_row_unknown":{"kept":true}}`,
		sessionID, r.clock.Now().Add(-time.Hour).UnixMilli())
	revision, err := r.raw.Put(sessionID, value)
	if err != nil {
		t.Fatalf("write the entry of %s: %v", sessionID, err)
	}
	return storedEntry{revision: revision, value: value}
}

func (r *rewritesRig) stored(t *testing.T, sessionID string) storedEntry {
	t.Helper()
	entry, err := r.raw.Get(sessionID)
	if err != nil {
		t.Fatalf("read the entry of %s: %v", sessionID, err)
	}
	return storedEntry{revision: entry.Revision(), value: slices.Clone(entry.Value())}
}

func (r *rewritesRig) window(t *testing.T, keys ...string) *rewriteWindow {
	t.Helper()
	return newRewriteWindow(t, r.sends, r.met, keys...)
}

func (r *rewritesRig) warned(line, sessionID string) int {
	return len(edgeSessionLogLines(r.harness.logs.String(), "WARN", line, sessionID))
}

// requireLanded fails the row unless the entry of sessionID holds before's bytes at a revision
// written since.
func (r *rewritesRig) requireLanded(t *testing.T, sessionID string, before storedEntry, what string) {
	t.Helper()
	after := r.stored(t, sessionID)
	if after.revision <= before.revision {
		t.Errorf("%s: the entry of %s stands at revision %d, where it stood before: no rewrite landed", what, sessionID, after.revision)
	}
	if !bytes.Equal(after.value, before.value) {
		t.Errorf("%s: the entry of %s changed from %s to %s, want its bytes, its registration time and its unknown key kept", what, sessionID, before.value, after.value)
	}
}

// requireOutcomes fails the row unless sent and outcomes are want's: the writes of a window, and
// how many of them ended each way.
func requireOutcomes(t *testing.T, what string, sent int, outcomes map[string]int, want map[string]int) {
	t.Helper()
	total := 0
	for _, n := range want {
		total += n
	}
	clean := map[string]int{}
	for outcome, n := range outcomes {
		if n > 0 {
			clean[outcome] = n
		}
	}
	if sent != total || !maps.Equal(clean, want) {
		t.Errorf("%s: %d compare-and-swaps sent, ending %v; want %d, ending %v", what, sent, clean, total, want)
	}
}

// A failed leader read sends no compare-and-swap. Causes that arrive during its backoff are all
// covered by the first write once the connection returns.
func rewritesRowBeforeFirstSend(t *testing.T) {
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	client := relayRigClient(t, proxy.URL(), bus.WithBucketReadTimeout(rewriteReadBound))
	r := newRewritesRigOn(t, client)
	sessionID := r.session("before-first-send")
	before := r.entry(t, sessionID)
	w := r.window(t, sessionID)
	proxy.Freeze()
	r.rewrites.ask(sessionID)
	idle := awaitInBackground(t, r.rewrites)
	if !armedOrIdle(t, "the retry after a leader read that sent no write", r.clock, r.clock.Now().Add(time.Second), 1, idle) {
		t.Errorf("the rewrite of %s armed no retry after its leader read failed", sessionID)
	}
	if sent, outcomes := w.sent(); sent != 0 {
		t.Errorf("the frozen leader read sent %d compare-and-swaps (%v), want none", sent, outcomes)
	}
	r.rewrites.ask(sessionID)
	r.rewrites.ask(sessionID)
	proxy.Restore()
	r.clock.Advance(time.Second)
	testwait.Receive(t, "the folded causes to finish their first write", idle)
	sent, outcomes := w.sent()
	requireOutcomes(t, "causes before the first send", sent, outcomes, map[string]int{"answered": 1})
	w.requireCounted(t, "causes before the first send", 1)
	r.requireLanded(t, sessionID, before, "causes before the first send")
}

// A cause that comes while a write is in flight queues one more write, and two such causes queue
// one between them: the first compare-and-swap is held before it is sent while they come.
func rewritesRowInFlight(t *testing.T) {
	r := newRewritesRig(t)
	sessionID := r.session("in-flight")
	before := r.entry(t, sessionID)
	w := r.window(t, sessionID)
	inFlight := newCausePause(t, sessionID)
	var first atomic.Bool
	r.sends.beforeUpdate = func(key string) {
		if key == sessionID && first.CompareAndSwap(false, true) {
			inFlight.hold(key)
		}
	}
	r.rewrites.ask(sessionID)
	idle := awaitInBackground(t, r.rewrites)
	if inFlight.reachedBefore(t, "the rewrite's first compare-and-swap to stand before it is sent", idle) {
		r.rewrites.ask(sessionID)
		r.rewrites.ask(sessionID)
		inFlight.release()
	} else {
		t.Errorf("the rewrites sent no compare-and-swap of %s for the cause asked", sessionID)
	}
	testwait.Receive(t, "await to return once the rewrites of "+sessionID+" have landed", idle)
	sent, outcomes := w.sent()
	requireOutcomes(t, "a rewrite with two causes during its write", sent, outcomes, map[string]int{"answered": 2})
	w.requireCounted(t, "a rewrite with two causes during its write", 2)
	r.requireLanded(t, sessionID, before, "a rewrite with two causes during its write")
}

// Causes that come while a rewrite waits to try again, after a refused write, fold into the one
// write its retry sends.
func rewritesRowFoldPending(t *testing.T) {
	r := newRewritesRig(t)
	sessionID := r.session("fold")
	before := r.entry(t, sessionID)
	w := r.window(t, sessionID)
	var first atomic.Bool
	r.sends.beforeUpdate = func(key string) {
		if key == sessionID && first.CompareAndSwap(false, true) {
			if err := putStoredAgain(r.raw, sessionID); err != nil {
				t.Errorf("move the entry of %s under the first compare-and-swap: %v", sessionID, err)
			}
		}
	}
	start := r.clock.Now()
	r.rewrites.ask(sessionID)
	idle := awaitInBackground(t, r.rewrites)
	if armedOrIdle(t, "the retry a second after the refused write", r.clock, start.Add(time.Second), 1, idle) {
		r.rewrites.ask(sessionID)
		r.rewrites.ask(sessionID)
		r.clock.Set(start.Add(time.Second))
	} else {
		t.Errorf("the rewrite of %s armed no retry a second after its refused write", sessionID)
	}
	testwait.Receive(t, "await to return once the rewrite of "+sessionID+" has landed", idle)
	sent, outcomes := w.sent()
	requireOutcomes(t, "a rewrite with two causes while it waited to try again", sent, outcomes, map[string]int{"refused": 1, "answered": 1})
	w.requireCounted(t, "a rewrite with two causes while it waited to try again", 2)
	r.requireLanded(t, sessionID, before, "a rewrite with two causes while it waited to try again")
}

// A refused write, one whose answer was lost after it landed, and a refused write again are each
// tried again, after 1, 2 and 4 seconds, and the fourth lands; each failed attempt writes its line
// naming the session, and none is sent before its time. Once it has landed, the next cause of the
// session sends a write of its own.
func rewritesRowBackoff(t *testing.T) {
	r := newRewritesRig(t)
	sessionID := r.session("backoff")
	before := r.entry(t, sessionID)
	w := r.window(t, sessionID)
	var attempts atomic.Int32
	r.sends.beforeUpdate = func(key string) {
		if key != sessionID {
			return
		}
		switch attempts.Add(1) {
		case 1, 3:
			if err := putStoredAgain(r.raw, sessionID); err != nil {
				t.Errorf("move the entry of %s under a compare-and-swap: %v", sessionID, err)
			}
		}
	}
	r.sends.answer = func(write observedBucketWrite) error {
		if write.kind == "Update" && write.key == sessionID && attempts.Load() == 2 {
			return natsgo.ErrTimeout
		}
		return nil
	}
	r.rewrites.ask(sessionID)
	idle := awaitInBackground(t, r.rewrites)
	for failed, wait := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		at := r.clock.Now().Add(wait)
		if !armedOrIdle(t, fmt.Sprintf("the retry %s after failed attempt %d", wait, failed+1), r.clock, at, 1, idle) {
			t.Errorf("the rewrite of %s armed no retry %s after failed attempt %d", sessionID, wait, failed+1)
			break
		}
		if sent, outcomes := w.sent(); sent != failed+1 {
			t.Errorf("before its retry %s on, the rewrite of %s had sent %d compare-and-swaps (%v), want %d", wait, sessionID, sent, outcomes, failed+1)
		}
		r.clock.Set(at)
	}
	testwait.Receive(t, "await to return once the rewrite of "+sessionID+" has landed", idle)
	sent, outcomes := w.sent()
	requireOutcomes(t, "a rewrite tried again after 1, 2 and 4 seconds", sent, outcomes, map[string]int{"refused": 2, "lost": 1, "answered": 1})
	w.requireCounted(t, "a rewrite tried again after 1, 2 and 4 seconds", 4)
	if n := r.warned(rewriteTriedAgainLine, sessionID); n != 3 {
		t.Errorf("the rewrite of %s wrote %d lines %q naming it, want 3, one for each failed attempt", sessionID, n, rewriteTriedAgainLine)
	}
	r.requireLanded(t, sessionID, before, "a rewrite tried again after 1, 2 and 4 seconds")

	landed := r.stored(t, sessionID)
	next := r.window(t, sessionID)
	r.rewrites.ask(sessionID)
	r.rewrites.await(testwait.Context(t))
	sent, outcomes = next.sent()
	requireOutcomes(t, "a cause after the rewrite landed", sent, outcomes, map[string]int{"answered": 1})
	r.requireLanded(t, sessionID, landed, "a cause after the rewrite landed")
}

// An entry that is gone - a key with no message, and a key whose last message is a delete marker -
// ends the rewrite with no write and no line of a failed attempt. Once the entry stands, the next
// cause of the session sends a write of its own.
func rewritesRowGone(t *testing.T) {
	r := newRewritesRig(t)
	never, deleted := r.session("never"), r.session("deleted")
	r.entry(t, deleted)
	if err := r.raw.Delete(deleted); err != nil {
		t.Fatalf("delete the entry of %s: %v", deleted, err)
	}
	w := r.window(t, never, deleted)
	r.rewrites.ask(never)
	r.rewrites.ask(deleted)
	r.rewrites.await(testwait.Context(t))
	sent, outcomes := w.sent()
	requireOutcomes(t, "rewrites of entries that are gone", sent, outcomes, map[string]int{})
	w.requireCounted(t, "rewrites of entries that are gone", 0)
	for _, sessionID := range []string{never, deleted} {
		if n := r.warned(rewriteTriedAgainLine, sessionID); n != 0 {
			t.Errorf("the rewrite of %s, whose entry is gone, wrote %d lines %q", sessionID, n, rewriteTriedAgainLine)
		}
	}

	before := r.entry(t, never)
	next := r.window(t, never)
	r.rewrites.ask(never)
	r.rewrites.await(testwait.Context(t))
	sent, outcomes = next.sent()
	requireOutcomes(t, "a cause once the entry stands", sent, outcomes, map[string]int{"answered": 1})
	next.requireCounted(t, "a cause once the entry stands", 1)
	r.requireLanded(t, never, before, "a cause once the entry stands")
}

// stopping cuts the waits of two rewrites short and tries each at once, with the fake clock never
// moved: one lands, and the other, refused twice more, is tried again each time with no wait. A
// cause after stopping and before close is taken.
func rewritesRowStopping(t *testing.T) {
	r := newRewritesRig(t)
	first, second := r.session("stopping-first"), r.session("stopping-second")
	firstBefore, secondBefore := r.entry(t, first), r.entry(t, second)
	w := r.window(t, first, second)
	var firstAttempts, secondAttempts atomic.Int32
	r.sends.beforeUpdate = func(key string) {
		refuse := key == first && firstAttempts.Add(1) == 1 || key == second && secondAttempts.Add(1) <= 3
		if refuse {
			if err := putStoredAgain(r.raw, key); err != nil {
				t.Errorf("move the entry of %s under a compare-and-swap: %v", key, err)
			}
		}
	}
	start := r.clock.Now()
	r.rewrites.ask(first)
	r.rewrites.ask(second)
	idle := awaitInBackground(t, r.rewrites)
	if !armedOrIdle(t, "both rewrites' retries a second after their refused writes", r.clock, start.Add(time.Second), 2, idle) {
		t.Errorf("the rewrites of %s and %s did not both wait to try again after their refused writes", first, second)
	}
	r.rewrites.stopping()
	testwait.Receive(t, "await to return once both rewrites have landed with the fake clock unmoved", idle)
	sent, outcomes := w.sent(first)
	requireOutcomes(t, "the rewrite of the first session", sent, outcomes, map[string]int{"refused": 1, "answered": 1})
	sent, outcomes = w.sent(second)
	requireOutcomes(t, "the rewrite of the second session", sent, outcomes, map[string]int{"refused": 3, "answered": 1})
	w.requireCounted(t, "the rewrites stopping cut short", 6)
	if armed := r.clock.Armed(); len(armed) != 0 {
		t.Errorf("waits armed on the rewrites' clock once stopping had them all land: %v", armed)
	}
	r.requireLanded(t, first, firstBefore, "the rewrite of the first session")
	r.requireLanded(t, second, secondBefore, "the rewrite of the second session")

	third := r.session("stopping-third")
	thirdBefore := r.entry(t, third)
	next := r.window(t, third)
	r.rewrites.ask(third)
	r.rewrites.await(testwait.Context(t))
	sent, outcomes = next.sent()
	requireOutcomes(t, "a cause after stopping and before close", sent, outcomes, map[string]int{"answered": 1})
	next.requireCounted(t, "a cause after stopping and before close", 1)
	r.requireLanded(t, third, thirdBefore, "a cause after stopping and before close")
}

// await ends at its bound while a rewrite keeps failing, writing the stop's line for it; a cause
// that comes while await waits, before close, is taken and lands; and a cause after close is turned
// away with the stop's line and sends nothing.
func rewritesRowAwaitAndClose(t *testing.T) {
	r := newRewritesRig(t)
	failing, otherFailing, taken, late := r.session("failing"), r.session("other-failing"), r.session("taken"), r.session("late")
	r.entry(t, failing)
	r.entry(t, otherFailing)
	r.sends.beforeSend = func(kind, key string) error {
		if kind == "Update" && (key == failing || key == otherFailing) {
			return errors.New("a compare-and-swap the row fails before it reaches the server")
		}
		return nil
	}
	w := r.window(t, failing, otherFailing, taken, late)
	r.rewrites.ask(failing)
	r.rewrites.ask(otherFailing)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	awaited := make(chan struct{})
	go func() {
		defer close(awaited)
		r.rewrites.await(ctx)
	}()
	failed := func() int { return r.warned(rewriteTriedAgainLine, failing) }
	if !awaitWarnedOrIdle(t, "the failing rewrite's first failed attempt", failed, 0, awaited) {
		t.Errorf("the rewrite of %s, whose every write fails, wrote no line %q while await waited", failing, rewriteTriedAgainLine)
	}
	otherFailed := func() int { return r.warned(rewriteTriedAgainLine, otherFailing) }
	if !awaitWarnedOrIdle(t, "the other failing rewrite's first failed attempt", otherFailed, 0, awaited) {
		t.Errorf("the rewrite of %s wrote no failed-attempt warning while await waited", otherFailing)
	}
	takenBefore := r.entry(t, taken)
	r.rewrites.ask(taken)
	landed := func() bool {
		_, outcomes := w.sent(taken)
		return outcomes["answered"] > 0
	}
	testwait.Until(t, "the cause asked while await waits to land, or await to return", func() (string, bool) {
		if landed() {
			return "landed", true
		}
		select {
		case <-awaited:
			return "await returned", true
		default:
		}
		return "neither", false
	})
	r.rewrites.close()
	r.entry(t, late)
	r.rewrites.ask(late)
	cancel()
	testwait.Receive(t, "await to return at its bound", awaited)

	sent, outcomes := w.sent(taken)
	requireOutcomes(t, "the cause asked while await waited", sent, outcomes, map[string]int{"answered": 1})
	r.requireLanded(t, taken, takenBefore, "the cause asked while await waited")
	if sent, _ := w.sent(failing); sent == 0 {
		t.Errorf("the rewrite of %s sent no compare-and-swap", failing)
	}
	if sent, outcomes := w.sent(late); sent != 0 {
		t.Errorf("the cause of %s asked after close sent %d compare-and-swaps (%v), want none", late, sent, outcomes)
	}
	w.requireCounted(t, "the rewrites await and close ended", 3)
	for _, want := range []struct {
		sessionID string
		lines     int
	}{{failing, 1}, {otherFailing, 1}, {taken, 0}, {late, 1}} {
		if n := r.warned(rewriteStoppedLine, want.sessionID); n != want.lines {
			t.Errorf("the rewrites wrote %d lines %q naming %s, want %d", n, rewriteStoppedLine, want.sessionID, want.lines)
		}
	}
}
