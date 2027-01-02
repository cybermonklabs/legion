//go:build natslive && testhooks

package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/followers"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/owner"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/service"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	loginAnswers = "test.login"
	asked        = "notifications.dispatch.issue.OPEN-1"
	livenessAge  = 20 * time.Second
	longest      = 10 * time.Minute
)

var (
	start    = time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	pace     = owner.Config{Beat: 200 * time.Millisecond, Look: 100 * time.Millisecond, Idle: 10 * time.Second}
	listed   = natsversion.HubBuild{Version: "2.15.4-test.1", GitCommit: "abc1234"}
	unlisted = natsversion.HubBuild{Version: "2.15.4-test.1", GitCommit: "def5678"}
	firstTag = natsversion.HubBuild{Version: "2.15.4-test.0", GitCommit: "0000001"}
	hubRule  = natsversion.HubRule{
		Patched: []natsversion.HubBuild{firstTag, listed},
		Marks:   []natsversion.HubBuildMark{{Build: listed, Members: []string{service.OldBlockGetFix}}},
		Hold:    []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut},
	}
)

func tokenUntil(t *testing.T, end time.Time) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "token")
	token := "e30." + base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, end.Unix())) + ".c2ln"
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

type side struct {
	*relay
	conn    *nats.Conn
	login   *testnats.UnansweredRelay
	expires atomic.Int64
	asks    atomic.Int64
	hold    atomic.Pointer[chan struct{}]
}

func newSide(t *testing.T) *side {
	t.Helper()
	_, url := testnats.StartConfig(t, "", []string{"-js"}, true)
	return newSideOn(t, url)
}

func newSideOn(t *testing.T, url string) *side {
	t.Helper()
	n := &side{conn: testnats.Connect(t, url), login: testnats.StartUnansweredRelayOn(t, url, natsgrant.LoginSubject)}
	t.Cleanup(n.conn.Close)
	n.expires.Store(int64(longest))
	n.login.Misdirect(0, math.MaxInt, loginAnswers)
	if _, err := n.conn.Subscribe(loginAnswers, func(question *nats.Msg) {
		n.asks.Add(1)
		if hold := n.hold.Swap(nil); hold != nil {
			<-*hold
		}
		_ = question.Respond(fmt.Appendf(nil, `{"data":{"expires":%d}}`, n.expires.Load()))
	}); err != nil {
		t.Fatal(err)
	}
	if err := n.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	n.relay = startRelay(t, n.login.URL())
	return n
}

func (n *side) createLogStores(t *testing.T) {
	t.Helper()
	testnats.CreateStreamOn(t, n.conn, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.dispatch.>"}, Storage: nats.MemoryStorage})
	n.createPrivateProjects(t)
}

func (n *side) createPrivateProjects(t *testing.T) {
	t.Helper()
	testnats.CreateStreamOn(t, n.conn, nats.StreamConfig{
		Name: "KV_" + topology.PrivateProjectsBucket, Subjects: []string{"$KV." + topology.PrivateProjectsBucket + ".>"}, Storage: nats.MemoryStorage, MaxMsgsPerSubject: 1,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "projects"},
	})
	n.statePrivateProjects(t, "SECRET")
}

// statePrivateProjects writes the whole list: each private project, and then the key without which no list counts.
func (n *side) statePrivateProjects(t *testing.T, private ...string) {
	t.Helper()
	for _, key := range append(private, bus.PrivateProjectsSyncedKey) {
		err := testwait.Until(t, "a leader of the private projects", func() (error, bool) {
			_, err := kvpublish.Update(testnats.Context(t), n.conn, "$KV."+topology.PrivateProjectsBucket+"."+key, []byte(start.Format(time.RFC3339)), 0)
			return err, !errors.Is(err, nats.ErrNoResponders)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func (n *side) createNativeStores(t *testing.T, age time.Duration) {
	t.Helper()
	stores := topology.Declared()
	mailboxes := stores[slices.IndexFunc(stores, func(s topology.Store) bool { return s.Name() == native.MailboxStream })].Config()
	mailboxes.Storage, mailboxes.Replicas, mailboxes.MaxBytes = nats.MemoryStorage, 1, -1
	testnats.CreateStreamOn(t, n.conn, mailboxes)
	testnats.CreateKeyValueOn(t, n.conn, &nats.KeyValueConfig{Bucket: native.FanoutBucket, History: 64, Storage: nats.MemoryStorage})
	testnats.CreateKeyValueOn(t, n.conn, &nats.KeyValueConfig{Bucket: topology.FanoutLivenessBucket, TTL: age, Storage: nats.MemoryStorage})
}

type rig struct {
	log, mailboxes *side
	draws          chan float64
	rule           natsversion.HubRule
}

func newRig(t *testing.T, sets int) *rig {
	t.Helper()
	return newRigAging(t, sets, livenessAge)
}

func newRigAging(t *testing.T, sets int, age time.Duration) *rig {
	t.Helper()
	r := &rig{log: newSide(t), draws: make(chan float64, 8), rule: hubRule}
	r.mailboxes = r.log
	if sets == 2 {
		r.mailboxes = newSide(t)
	}
	r.log.createLogStores(t)
	r.mailboxes.createNativeStores(t, age)
	return r
}

func (r *rig) sides() []*side {
	if r.log == r.mailboxes {
		return []*side{r.log}
	}
	return []*side{r.log, r.mailboxes}
}

func (r *rig) values(token string) service.Values {
	values := service.Values{LogURLs: []string{r.log.url}, TokenFile: token, QuietCopies: 1}
	if r.mailboxes != r.log {
		values.NativeURLs = []string{r.mailboxes.url}
	}
	return values
}

func (r *rig) readState(t *testing.T) *state.State {
	t.Helper()
	js, err := r.mailboxes.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := bus.OpenKeyValue(testwait.Context(t), r.mailboxes.conn, js, native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	return state.New(kv)
}

func (r *rig) place(t *testing.T, keys *state.State, slice int) (native.FanoutPlace, bool) {
	t.Helper()
	place, _, err := keys.ReadPlace(testwait.Context(t), slice)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatal(err)
	}
	return place, err == nil
}

func (r *rig) copies(t *testing.T) uint64 {
	t.Helper()
	js, err := r.mailboxes.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	return info.State.LastSeq
}

func (r *rig) ask(t *testing.T, want int, wait time.Duration) []string {
	t.Helper()
	var sessions []string
	for _, answer := range r.answers(t, native.FanoutRequester{Sees: native.FanoutSeesAll}, want, wait) {
		for _, follower := range answer.Followers {
			sessions = append(sessions, follower.Session)
		}
	}
	slices.Sort(sessions)
	return sessions
}

func (r *rig) answers(t *testing.T, requester native.FanoutRequester, want int, wait time.Duration) []native.FanoutAnswer {
	t.Helper()
	question, err := native.FanoutQuestion{V: native.FanoutQuestionVersion, Requester: requester, Topic: asked}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	inbox := natsgrant.FanoutDispatchAnswers + "." + strings.TrimPrefix(nats.NewInbox(), nats.InboxPrefix)
	sub, err := r.log.conn.SubscribeSync(inbox)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := r.log.conn.PublishRequest(natsgrant.FanoutAsk, inbox, question); err != nil {
		t.Fatal(err)
	}
	var answers []native.FanoutAnswer
	for end := time.Now().Add(wait); len(answers) < want; {
		reply, err := sub.NextMsg(time.Until(end))
		if err != nil {
			break
		}
		answer, err := native.DecodeFanoutAnswer(reply.Data)
		if err != nil {
			t.Fatal(err)
		}
		answers = append(answers, answer)
	}
	return answers
}

type program struct {
	*service.Service
	clock *clocktest.Fake
	stop  context.CancelFunc
	ended chan error

	mu     sync.Mutex
	slices map[int]*copier
	takes  int
	change func(*copier)
}

func (r *rig) start(t *testing.T, token string, changes ...func(*copier)) *program {
	t.Helper()
	p := &program{clock: clocktest.New(start), ended: make(chan error, 1), slices: map[int]*copier{}, change: func(c *copier) {
		for _, change := range changes {
			change(c)
		}
	}}
	logs := &logtest.Buffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the program said:\n%s", logs)
		}
	})
	p.Service = service.New(r.values(token), slog.New(slog.NewTextHandler(logs, nil)), p.clock, p.take)
	p.Hook(service.Hooks{Rule: r.rule, Pace: pace, Draw: func() float64 {
		select {
		case share := <-r.draws:
			return share
		default:
			return 1
		}
	}})
	var ctx context.Context
	ctx, p.stop = context.WithCancel(context.Background())
	over := make(chan struct{})
	go func() {
		defer close(over)
		p.ended <- p.Run(ctx)
	}()
	t.Cleanup(func() {
		p.stop()
		testwait.UntilPolling(t, 10*time.Millisecond, "the program to end after its test", func() (struct{}, bool) {
			p.clock.Advance(time.Second)
			select {
			case <-over:
				return struct{}{}, true
			default:
				return struct{}{}, false
			}
		})
	})
	return p
}

func (p *program) take(ctx context.Context, taken service.Taken) service.Slice {
	c := &copier{ctx: ctx, Taken: taken, on: taken.Stores}
	p.change(c)
	p.mu.Lock()
	p.slices[taken.Slice] = c
	p.takes++
	p.mu.Unlock()
	go c.run()
	return c
}

func (p *program) running() map[int]*copier {
	p.mu.Lock()
	defer p.mu.Unlock()
	running := maps.Clone(p.slices)
	maps.DeleteFunc(running, func(_ int, c *copier) bool { return c.ctx.Err() != nil })
	return running
}

func (p *program) taken() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.takes
}

func (p *program) readiness() (int, string) {
	recorder := httptest.NewRecorder()
	p.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return recorder.Code, recorder.Body.String()
}

func (p *program) ready() bool {
	status, _ := p.readiness()
	return status == http.StatusOK
}

func (p *program) counted(series string) float64 {
	recorder := httptest.NewRecorder()
	p.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return servedValue(recorder.Body.String(), series)
}

func servedValue(answer, series string) float64 {
	for line := range strings.Lines(answer) {
		if rest, ok := strings.CutPrefix(line, series+" "); ok {
			value, err := strconv.ParseFloat(strings.TrimSpace(rest), 64)
			if err == nil {
				return value
			}
		}
	}
	return math.NaN()
}

const hubRefusals = `envoy_fanout_openings_refused_total{login="fanout",reason="hub"}`

func (p *program) awaitServing(t *testing.T, slices int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the program to be ready with %d slices that copy", slices), func() (string, bool) {
		status, body := p.readiness()
		copying := 0
		for _, c := range p.running() {
			if c.copied() > 0 {
				copying++
			}
		}
		return fmt.Sprintf("%d %s, %d slices", status, strings.TrimSpace(body), copying), status == http.StatusOK && copying == slices
	})
}

func (p *program) at(t *testing.T, since time.Duration) {
	t.Helper()
	if d := start.Add(since).Sub(p.clock.Now()); d > 0 {
		p.clock.Advance(d)
	}
}

func (p *program) stores(t *testing.T) *service.Stores {
	t.Helper()
	var all []*service.Stores
	for _, c := range p.running() {
		if on := c.stores(); !slices.Contains(all, on) {
			all = append(all, on)
		}
	}
	if len(all) != 1 {
		t.Fatalf("the slices work on %d generations of connections, want 1", len(all))
	}
	return all[0]
}

type copier struct {
	service.Taken
	ctx  context.Context
	hang func(ctx context.Context)
	many int
	deaf bool

	mu      sync.Mutex
	on      *service.Stores
	stand   *native.FanoutStop
	settled bool
	placed  bool
	moves   int
	open    int
	stored  uint64
}

func sessionOf(slice int) string { return "ses_slice" + strconv.Itoa(slice) }

func (c *copier) run() {
	for c.ctx.Err() == nil {
		c.mu.Lock()
		on, works := c.on, c.stand == nil && !c.settled && c.on.Valid()
		if works {
			c.open++
		}
		c.mu.Unlock()
		if works {
			c.copy(on)
			c.mu.Lock()
			c.open--
			c.mu.Unlock()
		}
		testwait.Pause(20 * time.Millisecond)
	}
}

func (c *copier) copy(on *service.Stores) {
	if _, held := c.Claim(); !held {
		return
	}
	limit := 5 * time.Second
	if c.many > 0 {
		limit = time.Hour
	}
	var writes sync.WaitGroup
	var answered atomic.Uint64
	for range max(c.many, 1) {
		writes.Go(func() {
			ctx, cancel := context.WithTimeout(on.Context(), limit)
			defer cancel()
			if _, err := on.Mailboxes.Write.Publish(ctx, native.SessionMailboxPrefix+sessionOf(c.Slice), []byte("copy")); err == nil {
				answered.Add(1)
			}
		})
	}
	writes.Wait()
	c.mu.Lock()
	c.stored += answered.Load()
	goes := c.on == on && c.stand == nil && !c.settled && c.many == 0
	c.mu.Unlock()
	if goes {
		_ = c.writePlace(c.ctx, on, nil)
	}
}

func (c *copier) writePlace(ctx context.Context, on *service.Stores, stop *native.FanoutStop) error {
	claim, held := c.Claim()
	if !held {
		return owner.ErrNotHeld
	}
	c.mu.Lock()
	stored := c.stored
	c.mu.Unlock()
	place := native.FanoutPlace{LogID: "log", LogSeq: stored, MailboxID: "mailboxes", MailboxSeq: stored, Began: &native.FanoutBegan{LogID: "log"}, Stopped: stop}
	if stored > 0 {
		place.LogAt = start.UnixNano()
	}
	answer, err := on.State.WritePlace(ctx, c.Slice, place, claim)
	if err == nil && answer.Outcome != state.Stored {
		err = fmt.Errorf("the place of slice %d was refused at %d", c.Slice, answer.Seq)
	}
	return err
}

func (c *copier) stores() *service.Stores {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.on
}

func (c *copier) copied() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stored
}

func (c *copier) settles() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settled
}

func (c *copier) places() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.placed
}

func (c *copier) moved() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.moves
}

func (c *copier) Move(on *service.Stores) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.on, c.stand = on, nil
	c.moves++
}

func (c *copier) Stand(stop native.FanoutStop) {
	c.mu.Lock()
	c.stand = &stop
	on := c.on
	c.mu.Unlock()
	go func() {
		c.awaitAnswers(c.ctx)
		_ = c.writePlace(c.ctx, on, &stop)
	}()
}

func (c *copier) awaitAnswers(ctx context.Context) {
	for ctx.Err() == nil {
		c.mu.Lock()
		open := c.open
		c.mu.Unlock()
		if open == 0 && !c.deaf {
			return
		}
		testwait.Pause(5 * time.Millisecond)
	}
}

func (c *copier) Settle(ctx context.Context) {
	c.mu.Lock()
	c.settled = true
	c.mu.Unlock()
	c.awaitAnswers(ctx)
}

func (c *copier) StorePlace(ctx context.Context) error {
	if c.hang != nil {
		c.hang(ctx)
	}
	err := c.writePlace(ctx, c.stores(), nil)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settled, c.placed = err == nil, err == nil
	return err
}

func (c *copier) Listed() bool { return true }

func (c *copier) Followers(topic string) followers.Reading {
	return followers.Reading{LogID: "log", LogSeq: 1, Followers: []followers.Follower{{Session: sessionOf(c.Slice), Topics: []string{topic}, Projects: []string{"OPEN"}}}}
}

func everySession() []string {
	var sessions []string
	for slice := range native.FanoutSlices {
		sessions = append(sessions, sessionOf(slice))
	}
	slices.Sort(sessions)
	return sessions
}
