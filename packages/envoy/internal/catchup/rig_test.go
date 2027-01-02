//go:build natslive

package catchup_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
)

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }

const (
	serviceToken   = "a-service-token"
	presenceStream = "KV_" + native.PresenceBucket
)

var sessionContext = strings.Repeat("c4", 32)

type sessionID string

const (
	sessionA sessionID = "ses_a"
	sessionB sessionID = "ses_b"
)

func userEntry(name, password string, grant natsgrant.Permissions) string {
	list := func(subjects []string) string { return `[ "` + strings.Join(subjects, `", "`) + `" ]` }
	rules := func(allow, deny []string) string {
		if len(deny) == 0 {
			return "{ allow: " + list(allow) + " }"
		}
		return "{ allow: " + list(allow) + ", deny: " + list(deny) + " }"
	}
	return fmt.Sprintf("{ user: %q, password: %q, permissions: { publish: %s, subscribe: %s } }",
		name, password, rules(grant.Publish, grant.PublishDeny), rules(grant.Subscribe, grant.SubscribeDeny))
}

func sessionGrant(t *testing.T, sid sessionID) natsgrant.Permissions {
	t.Helper()
	replies, err := native.SessionServiceReplyPrefix(string(sid), sessionContext)
	require.NoError(t, err)
	return natsgrant.Permissions{Publish: []string{heartbeatSubject(t, sid)}, Subscribe: []string{replies + ".>"}}
}

func hubUsers(t *testing.T, answer natsgrant.Permissions) string {
	t.Helper()
	return usersText(answer, natsgrant.CatchupStore(), userEntry(string(sessionA), "session", sessionGrant(t, sessionA)), userEntry(string(sessionB), "session", sessionGrant(t, sessionB)))
}

func usersText(answer, store natsgrant.Permissions, others ...string) string {
	users := append([]string{
		`{ user: "admin", password: "admin" }`,
		userEntry(natsgrant.KindCatchupAnswer, serviceToken, answer),
		userEntry(natsgrant.KindCatchupStore, serviceToken, store),
	}, others...)
	return "accounts { $SYS: { users: [ { user: system, password: system } ] } }\n" +
		"authorization { users = [\n" + strings.Join(users, "\n") + "\n] }\nno_auth_user: admin\n"
}

type hub struct {
	url    string
	admin  *natsgo.Conn
	js     jetstream.JetStream
	stored natsgo.JetStreamContext
	kv     jetstream.KeyValue
	store  *testnats.Cluster
}

func startHub(t *testing.T) *hub {
	t.Helper()
	return startHubFor(t, hubUsers(t, natsgrant.CatchupAnswer()))
}

func startHubFor(t *testing.T, users string) *hub {
	t.Helper()
	return hubWithPresences(t, testnats.StartClusterConfig(t, 3, users))
}

func startHubOnDisk(t *testing.T, users string) *hub {
	t.Helper()
	cluster := testnats.StartClusterPart(t, 3, 3)
	for i := range cluster.Servers {
		cluster.RestartMember(t, i, users)
	}
	cluster.AwaitReady(t)
	return hubWithPresences(t, cluster)
}

func hubWithPresences(t *testing.T, cluster *testnats.Cluster) *hub {
	t.Helper()
	admin := testnats.Connect(t, cluster.URL())
	cluster.CreateStream(t, bucketStream(3))
	cluster.AwaitBucket(t, native.PresenceBucket)
	return hubOf(t, cluster, admin)
}

func bucketStream(replicas int) natsgo.StreamConfig {
	return natsgo.StreamConfig{
		Name: presenceStream, Subjects: []string{"$KV." + native.PresenceBucket + ".>"}, Storage: natsgo.FileStorage, Replicas: replicas,
		MaxMsgsPerSubject: 1, MaxAge: time.Hour, Discard: natsgo.DiscardNew, DenyDelete: true, AllowDirect: true,
	}
}

func hubOf(t *testing.T, cluster *testnats.Cluster, admin *natsgo.Conn) *hub {
	t.Helper()
	h := hubWithoutPresences(t, cluster, admin)
	var err error
	h.kv, err = h.js.KeyValue(testnats.Context(t), native.PresenceBucket)
	require.NoError(t, err)
	return h
}

func hubWithoutPresences(t *testing.T, cluster *testnats.Cluster, admin *natsgo.Conn) *hub {
	t.Helper()
	h := &hub{url: cluster.URL(), admin: admin, store: cluster}
	var err error
	h.js, err = jetstream.New(h.admin, testnats.RequestTimeout(t))
	require.NoError(t, err)
	h.stored, err = h.admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	return h
}

func (h *hub) record(t *testing.T) presence.ServiceRecord {
	t.Helper()
	record, err := presence.ReadServiceRecord(testnats.Context(t), h.js, native.ReadServiceKey)
	require.NoError(t, err)
	return record
}

func (h *hub) awaitRecord(t *testing.T, what string, holds func(presence.ServiceRecord) bool) presence.ServiceRecord {
	t.Helper()
	return testwait.Until(t, what, func() (presence.ServiceRecord, bool) {
		record := h.record(t)
		return record, holds(record)
	})
}

func (h *hub) instances(t *testing.T, sid sessionID) []string {
	t.Helper()
	session, err := presence.ReadSession(testnats.Context(t), h.js, string(sid))
	require.NoError(t, err)
	instances := []string{}
	for _, entry := range session.Entries {
		instances = append(instances, entry.ClientInstanceID)
	}
	return instances
}

type waits struct {
	*clocktest.Fake
	limits atomic.Pointer[clock.Timeouts]
	waves  atomic.Pointer[chan func()]
	turn   atomic.Pointer[time.Time]
	turns  atomic.Int64
	woken  atomic.Pointer[func(now time.Time) time.Time]

	mu   sync.Mutex
	open map[*wait]time.Time
}

type wait struct {
	clock.Timer
	of      *waits
	lasts   time.Duration
	forNote bool
}

func (w *waits) Now() time.Time {
	now := w.Fake.Now()
	if woken := w.woken.Load(); woken != nil {
		return (*woken)(now)
	}
	return now
}

func (w *waits) sleep(t *testing.T, lasts time.Duration) {
	woken := func(now time.Time) time.Time { return clocktest.AfterSleep(t, now, lasts) }
	w.woken.Store(&woken)
}

func (w *waits) NewTimer(d time.Duration) clock.Timer {
	due := w.Fake.Now().Add(d)
	begun := &wait{w.Fake.NewTimer(d), w, d, strings.Contains(string(debug.Stack()), ").keepNoting(")}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.open[begun] = due
	return begun
}

// NewTimerAt keeps for when it was armed last, since a replica arms only its next turn in the queue so.
func (w *waits) NewTimerAt(at time.Time) clock.Timer {
	timer := w.Fake.NewTimerAt(at)
	w.turn.Store(&at)
	w.turns.Add(1)
	return timer
}

// AfterFunc ends a wave of writes in real time, or hands its end to the test that holds the waves.
func (w *waits) AfterFunc(d time.Duration, end func()) clock.Timer {
	if held := w.waves.Load(); held != nil {
		*held <- end
		return w.Fake.NewTimer(d)
	}
	return clock.Real().AfterFunc(d, end)
}

func (w *waits) holdWaves() <-chan func() {
	held := make(chan func(), writesAtOnce)
	w.waves.Store(&held)
	return held
}

func (w *waits) limitBy(c clock.Timeouts) { w.limits.Store(&c) }

func (w *waits) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if limits := w.limits.Load(); limits != nil {
		return (*limits).WithTimeout(ctx, d)
	}
	return w.Fake.WithTimeout(ctx, d)
}

func (w *wait) Stop() bool {
	w.of.mu.Lock()
	defer w.of.mu.Unlock()
	delete(w.of.open, w)
	return w.Timer.Stop()
}

func (w *waits) count(holds func(begun *wait, due time.Time) bool) (waits int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for begun, due := range w.open {
		if holds(begun, due) {
			waits++
		}
	}
	return waits
}

type replica struct {
	service *catchup.Service
	store   *testnats.Cluster
	clock   *clocktest.Fake
	list    *clocktest.Fake
	waits   *waits
	logs    *logtest.Buffer
	token   string
	end     context.CancelFunc
	ended   chan error
}

func runReplica(t *testing.T, url string) *replica {
	t.Helper()
	return runReplicaOn(t, url, clocktest.New(time.Now()))
}

func runReplicaOn(t *testing.T, url string, c *clocktest.Fake) *replica {
	t.Helper()
	return runReplicaWith(t, url, c, serviceToken)
}

func runReplicaWith(t *testing.T, url string, c *clocktest.Fake, token string) *replica {
	t.Helper()
	return runReplicaSet(t, c, catchup.Values{NATSURLs: strings.Split(url, ","), TokenFile: tokenFile(t, token)})
}

func runReplicaSet(t *testing.T, c *clocktest.Fake, settings catchup.Values) *replica {
	t.Helper()
	r := &replica{clock: c, list: clocktest.New(time.Now()), waits: &waits{Fake: c, open: map[*wait]time.Time{}}, logs: &logtest.Buffer{}, token: settings.TokenFile, ended: make(chan error, 1)}
	r.service = catchup.New(settings, slog.New(slog.NewJSONHandler(r.logs, nil)), r.waits)
	r.service.ListPrivateBy(r.list)
	ctx, end := context.WithCancel(context.Background())
	r.end = end
	go func() { r.ended <- r.service.Run(ctx) }()
	t.Cleanup(func() {
		end()
		testwait.ReceiveInCleanup(t, "the replica to end", r.ended)
		if t.Failed() {
			t.Logf("the replica's log:\n%s", r.logs)
		}
	})
	return r
}

func startReplica(t *testing.T, url string) *replica {
	t.Helper()
	r := runReplica(t, url)
	r.awaitReady(t, http.StatusOK)
	r.awaitAtRest(t)
	return r
}

func startAttending(t *testing.T, url string) *replica {
	t.Helper()
	r := startReplica(t, url)
	tryAgain(t, attendsAfter, r)
	return r
}

func (r *replica) awaitAtRest(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the replica to be at rest", func() (int, bool) {
		open := r.waits.count(func(*wait, time.Time) bool { return true })
		return open, open >= 3
	})
}

func (r *replica) advance(t *testing.T, by time.Duration) {
	t.Helper()
	for step := min(by, noteEvery); step > 0; step = min(by, noteEvery) {
		r.step(t, step)
		if by -= step; by > 0 {
			r.awaitAtRest(t)
		}
	}
}

func (r *replica) step(t *testing.T, by time.Duration) {
	t.Helper()
	due := map[*wait]bool{}
	until := r.clock.Now().Add(by)
	r.waits.count(func(begun *wait, at time.Time) bool {
		due[begun] = !at.After(until)
		return due[begun]
	})
	r.clock.Advance(by)
	testwait.Until(t, "the waits of the replica that are due to end", func() (int, bool) {
		left := r.waits.count(func(begun *wait, _ time.Time) bool { return due[begun] })
		return left, left == 0
	})
	r.awaitNextNote(t)
}

func (r *replica) awaitNextNote(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the replica to wait until it notes its clock again", func() (int, bool) {
		ahead := r.waits.count(func(begun *wait, due time.Time) bool { return begun.forNote && due.After(r.clock.Now()) })
		return ahead, ahead > 0
	})
}

func (r *replica) get(path string) (int, string) {
	recorder := httptest.NewRecorder()
	r.service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	return recorder.Code, recorder.Body.String()
}

func (r *replica) awaitReady(t *testing.T, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the replica's /readyz to answer %d", want), func() (string, bool) {
		select {
		case err := <-r.ended:
			t.Fatalf("the replica ended: %v\n%s", err, r.logs)
		default:
		}
		code, body := r.get("/readyz")
		return body, code == want
	})
}

func (r *replica) stop(t *testing.T) error {
	t.Helper()
	clients := r.service.Clients()
	r.end()
	err := testwait.Receive(t, "the replica to stop", r.ended)
	r.ended <- err
	if r.store != nil {
		testwait.Until(t, "no server to list a connection of the stopped replica", func() (left []catchup.Client, gone bool) {
			for _, server := range r.store.Servers {
				connz, err := server.Connz()
				if err != nil {
					continue
				}
				for _, conn := range connz.Conns {
					if client := (catchup.Client{Server: connz.ID, ID: conn.Cid}); slices.Contains(clients, client) {
						left = append(left, client)
					}
				}
			}
			return left, len(left) == 0
		})
	}
	return err
}

func (r *replica) metric(t *testing.T, series string) float64 {
	t.Helper()
	_, body := r.get("/metrics")
	found := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(series) + ` (\S+)$`).FindStringSubmatch(body)
	require.Len(t, found, 2, "no sample of %s in\n%s", series, body)
	value, err := strconv.ParseFloat(found[1], 64)
	require.NoError(t, err)
	return value
}

func (r *replica) awaitUnderWay(t *testing.T, writes int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d writes to be under way", writes), func() (float64, bool) {
		under := r.metric(t, "envoy_catchup_writes_under_way")
		return under, under == float64(writes)
	})
}

func awaitInWave(t *testing.T, heartbeats int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d heartbeats to wait for their wave", heartbeats), func() (waiting int, all bool) {
		for _, trace := range goroutinetest.Traces() {
			header, frames, _ := strings.Cut(trace, "\n")
			if strings.Contains(header, "[select") && strings.HasPrefix(frames, "github.com/sjawhar/envoy/internal/catchup.(*Service).serve(") {
				waiting++
			}
		}
		return waiting, waiting == heartbeats
	})
}

var waitsForAnEvent = regexp.MustCompile(`^goroutine \d+ \[(select|chan receive|sync\.WaitGroup\.Wait)`)

func awaitIdle(t *testing.T) {
	t.Helper()
	testwait.Until(t, "each goroutine of the replicas to wait for an event", func() (busy []string, none bool) {
		for _, trace := range goroutinetest.Traces() {
			header, frames, _ := strings.Cut(trace, "\n")
			if strings.Contains(frames, "github.com/sjawhar/envoy/internal/catchup.") && !waitsForAnEvent.MatchString(header) {
				busy = append(busy, header)
			}
		}
		return busy, len(busy) == 0
	})
}

func requireAllStand(t *testing.T, answers []<-chan asked) {
	t.Helper()
	for _, answered := range answers {
		got := testwait.Receive(t, "the answer of a heartbeat", answered)
		require.NoError(t, got.err)
		require.Equal(t, native.HeartbeatPresenceStands, got.answer.Presence)
	}
}

func (r *replica) awaitLine(t *testing.T, what, event, detail string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		lines := r.logs.Lines(event)
		return lines, strings.Contains(lines, detail)
	})
}

func (r *replica) outcomes(t *testing.T, outcome string) float64 {
	t.Helper()
	return r.metric(t, fmt.Sprintf("envoy_catchup_heartbeats_total{outcome=%q}", outcome))
}

func connectAs(t *testing.T, url string, options ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, url, "", options...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func (r *replica) lastTry(t *testing.T) (last string, at float64) {
	t.Helper()
	for _, outcome := range []string{"written", "other_faster", "held_back", "failed"} {
		if tried := r.metric(t, fmt.Sprintf("envoy_catchup_own_record_try_timestamp_seconds{outcome=%q}", outcome)); tried > at {
			last, at = outcome, tried
		}
	}
	return last, at
}

func letPass(t *testing.T, by time.Duration, replicas ...*replica) {
	t.Helper()
	for _, r := range replicas {
		r.awaitAtRest(t)
		r.advance(t, by)
	}
}

func tryAgain(t *testing.T, after time.Duration, replicas ...*replica) {
	t.Helper()
	before := make([]float64, len(replicas))
	for i, r := range replicas {
		_, before[i] = r.lastTry(t)
		r.awaitAtRest(t)
	}
	for _, r := range replicas {
		r.advance(t, after)
	}
	for i, r := range replicas {
		testwait.Until(t, "the replica's next try to end", func() (float64, bool) {
			_, at := r.lastTry(t)
			return at, at > before[i]
		})
		r.awaitAtRest(t)
	}
}

func (r *replica) awaitLastTry(t *testing.T, want string) {
	t.Helper()
	testwait.Until(t, "the replica's last try to write the record to be "+want, func() (string, bool) {
		last, _ := r.lastTry(t)
		return last, last == want
	})
}

func (r *replica) awaitOutcomes(t *testing.T, outcome string, want float64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%g heartbeats to be counted as %s", want, outcome), func() (float64, bool) {
		counted := r.outcomes(t, outcome)
		return counted, counted == want
	})
}

type client struct {
	sid     sessionID
	conn    *natsgo.Conn
	inbox   *natsgo.Subscription
	replies string

	mu       sync.Mutex
	waiting  map[string]chan *natsgo.Msg
	answered map[string]int
}

func signIn(t *testing.T, url string, sid sessionID) *client {
	t.Helper()
	replies, err := native.SessionServiceReplyPrefix(string(sid), sessionContext)
	require.NoError(t, err)
	c := &client{sid: sid, replies: replies + ".", waiting: map[string]chan *natsgo.Msg{}, answered: map[string]int{}}
	c.conn = connectAs(t, url, natsgo.UserInfo(string(sid), "session"),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			if errors.Is(err, natsgo.ErrPermissionViolation) {
				t.Errorf("%s: %v", sid, err)
			}
		}))
	c.inbox, err = c.conn.Subscribe(c.replies+"*", c.receive)
	require.NoError(t, err)
	require.NoError(t, c.conn.FlushWithContext(testnats.Context(t)))
	return c
}

func (c *client) receive(msg *natsgo.Msg) {
	id := strings.TrimPrefix(msg.Subject, c.replies)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.answered[id]++
	if waiting := c.waiting[id]; waiting != nil {
		delete(c.waiting, id)
		waiting <- msg
	}
}

func (c *client) heard(t *testing.T) (answers int) {
	t.Helper()
	require.NoError(t, c.conn.FlushWithContext(testnats.Context(t)))
	testwait.Until(t, "the session to read each answer that has reached it", func() (int, bool) {
		unread, _, err := c.inbox.Pending()
		return unread, err == nil && unread == 0
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, times := range c.answered {
		answers += times
	}
	return answers
}

func (c *client) post(t *testing.T, id string, body []byte) (<-chan *natsgo.Msg, error) {
	answer := make(chan *natsgo.Msg, 1)
	c.mu.Lock()
	c.waiting[id] = answer
	c.mu.Unlock()
	return answer, c.conn.Publish(heartbeatSubject(t, c.sid), body)
}

func (h *hub) signIn(t *testing.T, sid sessionID) *client {
	t.Helper()
	return signInKnown(t, h.url, sid)
}

func signInKnown(t *testing.T, url string, sid sessionID) *client {
	t.Helper()
	c := signIn(t, url, sid)
	testwait.Until(t, "the session's server to know of the replica", func() (error, bool) {
		id := newRequestID()
		answer, err := c.post(t, id, fmt.Appendf(nil, `{"request_id":%q}`, id))
		if err != nil {
			return err, false
		}
		select {
		case <-answer:
			return nil, true
		case <-time.After(time.Second):
			c.mu.Lock()
			defer c.mu.Unlock()
			delete(c.waiting, id)
			return natsgo.ErrTimeout, false
		}
	})
	return c
}

func heartbeatSubject(t *testing.T, sid sessionID) string {
	t.Helper()
	subject, err := native.SessionServiceSubject(native.HeartbeatVerb, string(sid), sessionContext)
	require.NoError(t, err)
	return subject
}

func presenceOf(sid sessionID, instance string) native.Presence {
	return native.Presence{SessionID: string(sid), ClientInstanceID: instance, Plugin: "@sjawhar/pi-envoy", PluginVersion: "0.42.0", Host: "devbox", Dir: "/work", Title: "A title"}
}

func newRequestID() string {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return hex.EncodeToString(id)
}

func (c *client) ask(t *testing.T, request native.HeartbeatRequest) native.HeartbeatAnswer {
	t.Helper()
	request.RequestID = newRequestID()
	body, err := native.EncodeHeartbeatRequest(request)
	require.NoError(t, err)
	return c.send(t, request.RequestID, body)
}

func (c *client) beat(t *testing.T, instance string) native.HeartbeatAnswer {
	t.Helper()
	record := presenceOf(c.sid, instance)
	return c.ask(t, native.HeartbeatRequest{Presence: &record})
}

func (c *client) postBeat(t *testing.T, instance string) (id string, answer <-chan *natsgo.Msg, err error) {
	t.Helper()
	record := presenceOf(c.sid, instance)
	id = newRequestID()
	record.Title = id
	body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: id, Presence: &record})
	if err != nil {
		return id, nil, err
	}
	answer, err = c.post(t, id, body)
	return id, answer, err
}

func (c *client) tryBeat(t *testing.T, ctx context.Context, instance string) (native.HeartbeatAnswer, error) {
	t.Helper()
	id, answer, err := c.postBeat(t, instance)
	if err != nil {
		return native.HeartbeatAnswer{}, err
	}
	select {
	case msg := <-answer:
		return native.DecodeHeartbeatAnswer(msg.Data)
	case <-ctx.Done():
		return native.HeartbeatAnswer{}, fmt.Errorf("no answer to the request %s: %w", id, ctx.Err())
	}
}

func (c *client) send(t *testing.T, id string, body []byte) native.HeartbeatAnswer {
	t.Helper()
	answered, err := c.post(t, id, body)
	require.NoError(t, err)
	answer, err := native.DecodeHeartbeatAnswer(testwait.Receive(t, "the answer to the request "+id, answered).Data)
	require.NoError(t, err)
	require.Equal(t, id, answer.RequestID)
	return answer
}

func requireUnavailable(t *testing.T, answer native.HeartbeatAnswer) {
	t.Helper()
	require.NotNil(t, answer.Refusal, "the answer is %+v", answer)
	require.Equal(t, native.HeartbeatRefusalUnavailable, answer.Refusal.Code)
	require.GreaterOrEqual(t, answer.Refusal.RetryAfterMs, uint64(1000))
	require.LessOrEqual(t, answer.Refusal.RetryAfterMs, uint64(5000))
}
