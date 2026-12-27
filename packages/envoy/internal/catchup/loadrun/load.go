//go:build catchupload

package loadrun

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type options struct {
	singlePage       bool
	holdCollection   bool
	sessionIDs       []string
	callout          *testnats.CatchupCallout
	configureReplica func(*catchup.Config)
}

type replica struct {
	id       int
	service  *catchup.Service
	http     *httptest.Server
	stopping bool
}

type client struct {
	conn              *natsgo.Conn
	sid, cid, subject string
	kind              string
	requestSubject    string
	streamID          string
	registration      bool
	registerMu        sync.Mutex
	used              bool
	changeSubject     string
	authority         native.ContextAuthority
}

type Load struct {
	Report         Report
	cluster        *testnats.CatchupCluster
	writer         *catchuptest.Writer
	operator       *natsgo.Conn
	clients        map[string][]*client
	mu             sync.Mutex
	replicas       []*replica
	open           map[context.Context]*openRows
	answers        map[int]*secondAnswers
	tokens         map[int]map[int]map[string]uint64
	rows           *rowQueue
	options        options
	fixtureStop    context.CancelFunc
	fixtureDone    <-chan struct{}
	beforeMeasured func(context.Context) func()
	recording      bool
	slotMu         sync.Mutex
	slotChanges    []SlotChange
	answering      *answeringStacks
}

func Start(t *testing.T, run Run, artifacts string) *Load {
	t.Helper()
	load := newLoad(t, run, options{})
	load.execute(t, artifacts)
	return load
}

func newLoad(t *testing.T, run Run, opts options) *Load {
	t.Helper()
	if err := validateRun(run); err != nil {
		t.Fatal(err)
	}
	l := &Load{
		Report:  Report{Parameters: run, SinglePageRead: opts.singlePage, Unavailable: make(map[string]uint64), StoreRoomRequestedBytes: 32 << 20, StoreRoomBasis: "provisional preflight request; fixture storage has not been sampled"},
		clients: make(map[string][]*client),
		options: opts,
	}
	l.createRowFiles(t)
	l.answering = startAnsweringStacks(t, run.Name)
	sessions := append([]string(nil), opts.sessionIDs...)
	contextsPerSession := func(kind string) int {
		if kind == "register" {
			return catchuptest.ContextCap
		}
		return 1
	}
	for _, offer := range run.Offers {
		if offer.Kind == "daemon" {
			continue
		}
		per := contextsPerSession(offer.Kind)
		for i := range (offer.Contexts + per - 1) / per {
			sessions = append(sessions, fmt.Sprintf("ses_load_%s_%06d", offer.Kind, i))
		}
	}
	l.cluster = catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold: 30 * time.Minute, SessionIDs: sessions,
		DaemonTokens: []string{"infra"}, DispatchIdentities: []string{"load"},
		StoreRoom: 32 << 20, MemberProcesses: true, TokenLife: 3 * time.Hour,
		Callout: opts.callout,
	})
	catchuptest.CreateStores(t, l.cluster)
	l.writer = catchuptest.NewWriter(t, l.cluster)
	l.operator = l.cluster.Connect(t, 0, l.cluster.Operator, natsgo.Name(t.Name()+"-recorder"))
	l.Report.Members = l.cluster.MemberProcessInfo()
	for range run.Replicas {
		l.startReplica(t)
	}
	connections := map[string]*natsgo.Conn{}
	for _, offer := range run.Offers {
		per := contextsPerSession(offer.Kind)
		for i := range offer.Contexts {
			c := &client{kind: offer.Kind}
			if offer.Kind == "daemon" {
				c.sid, c.cid = "ses_load_daemon", strings.Repeat("0", 64)
				c.conn = l.cluster.Connect(t, i%3, l.cluster.Daemon(t, "infra"), natsgo.Name(t.Name()+"-daemon"))
				c.requestSubject = must(native.DaemonReadSubject("infra"))
				c.streamID = l.writer.MailboxIdentity()
				c.subject = must(native.SessionMailboxSubject(c.sid, c.cid))
			} else {
				c.sid = fmt.Sprintf("ses_load_%s_%06d", offer.Kind, i/per)
				projects := []string{catchuptest.CopyProject}
				if per > 1 {
					projects = append(projects, fmt.Sprintf("P%02d", i%per+1))
				}
				c.authority = native.NewContextAuthority("person", false, projects, "", 0)
				c.cid = must(native.ContextID(c.sid, c.authority))
				if connections[c.sid] == nil {
					connections[c.sid] = l.cluster.Connect(t, (i/per)%3, l.cluster.Session(t, c.sid, c.cid), natsgo.Name(t.Name()+"-"+c.sid))
				}
				c.conn = connections[c.sid]
				c.requestSubject = must(native.SessionServiceSubject("read", c.sid, c.cid))
				c.subject = fmt.Sprintf("notifications.team.load.%06d", i)
				c.streamID = l.writer.NotificationsIdentity()
				if offer.Kind == "register" {
					c.registration = true
					if i%per == 0 {
						slotKey := must(native.ContextSlotKey(c.sid))
						l.writer.WriteKey(slotKey, must(listenerwire.EncodeCatchup(listenerwire.CatchupSlotRecord{Slots: []listenerwire.CatchupSlot{}})), 0)
					}
				} else {
					watermarkAt := time.Now()
					l.writer.Register(catchuptest.Registration{
						SessionID: c.sid, ContextID: c.cid, Authority: c.authority,
						Watermark: listenerwire.CatchupHeadWatermark{
							MailboxStreamID:  l.writer.MailboxIdentity(),
							ContextWatermark: native.ContextWatermark{Seq: l.writer.MailboxTail(), At: watermarkAt},
						},
					})
					l.writer.Notification(c.subject, []byte(`{"load":true}`))
				}
			}
			l.clients[offer.Kind] = append(l.clients[offer.Kind], c)
		}
	}
	if len(l.clients["daemon"]) > 0 {
		c := l.clients["daemon"][0]
		l.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: c.cid})
	}
	return l
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func (l *Load) startReplica(t *testing.T) *replica {
	t.Helper()
	l.mu.Lock()
	id := len(l.replicas)
	l.mu.Unlock()
	r := &replica{id: id}
	r.service = catchuptest.NewWith(t, l.cluster, func(config *catchup.Config) {
		catchup.SetLoadGuardWriting(config, func(ctx context.Context, kind, subject string) {
			l.guardStarted(ctx, r, kind, subject)
		})
		catchup.SetLoadGuardReads(config, func(api bus.JetStreamAPI) bus.JetStreamAPI {
			api.Requests = guardRecorder{load: l, next: api.Requests}
			return api
		})
		catchup.SetLoadPagePassed(config, func(ctx context.Context, filter string, start uint64, number int, short bool) {
			l.pagePassed(ctx, r, filter, start, number, short)
		})
		if l.options.holdCollection {
			catchup.SetLoadCollectionEntering(config, func(ctx context.Context) { <-ctx.Done() })
		}
		if l.options.configureReplica != nil {
			l.options.configureReplica(config)
		}
		catchup.SetLoadClientDialed(config, func(client *bus.Client) { l.answering.watch(id, client.Connection()) })
	})
	l.slotMu.Lock()
	l.slotChanges = append(l.slotChanges, SlotChange{Replica: id, At: time.Now()})
	l.slotMu.Unlock()
	if err := catchup.SetLoadSlotsChanged(r.service, func(held int, at time.Time, order uint64) {
		l.slotMu.Lock()
		l.slotChanges = append(l.slotChanges, SlotChange{Replica: id, At: at, Held: held, Order: order})
		l.slotMu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}
	if err := catchup.SetLoadReadAdmitted(r.service, func(kind listenerwire.CatchupStoredReadKind, _ []int, at time.Time, _ uint64) {
		l.readAdmitted(id, string(kind), at)
	}); err != nil {
		t.Fatal(err)
	}
	catchup.SetLoadSinglePageRead(r.service, l.options.singlePage)
	r.http = httptest.NewServer(r.service.Handler())
	t.Cleanup(r.http.Close)
	catchuptest.StartService(t, l.cluster, r.service)
	l.awaitReady(t, r)
	l.mu.Lock()
	l.replicas = append(l.replicas, r)
	l.mu.Unlock()
	return r
}

func (l *Load) awaitReady(t *testing.T, r *replica) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("replica %d /readyz", r.id), func() (string, bool) {
		request, err := http.NewRequestWithContext(testnats.Context(t), http.MethodGet, r.http.URL+"/readyz", nil)
		if err != nil {
			return err.Error(), false
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return err.Error(), false
		}
		_ = response.Body.Close()
		return response.Status, response.StatusCode == http.StatusOK
	})
}

func (l *Load) awaitSlots(t *testing.T) {
	t.Helper()
	testwait.Until(t, "all 72 leased slots to be covered", func() (int, bool) {
		edge, err := l.sample(testnats.Context(t))
		if err != nil {
			return 0, false
		}
		total := 0
		for _, replica := range edge.Replicas {
			total += replica.Slots
		}
		return total, total == 72
	})
}

func (l *Load) execute(t *testing.T, artifacts string) {
	t.Helper()
	l.awaitSlots(t)
	if l.Report.Parameters.WarmUp > 0 {
		l.offerFor(t, l.Report.Parameters.WarmUp, false)
	}
	l.awaitSlots(t)
	initial := must(l.sample(testnats.Context(t)))
	if l.Report.Parameters.Producers > 0 {
		l.Report.ProducerInput = "measured producer peak 29.96 stored publishes/s; ten-times peak rounded to 300/s; source: producer traffic measurement, section 1 and ten-times consequences"
	}
	began := readRuntime()
	l.Report.ProcessRuntime.Started = began.at
	l.mu.Lock()
	l.Report.Started = time.Now()
	l.recording = true
	l.Report.SlotsHeldAtStart = true
	l.mu.Unlock()
	l.Report.Seconds = nil
	sideContext, stopSide := context.WithCancel(testnats.Context(t))
	finishSide := func() {}
	if l.beforeMeasured != nil {
		finishSide = l.beforeMeasured(sideContext)
	}
	rolloutDone := make(chan struct{})
	if l.Report.Parameters.Rollout {
		go func() {
			defer close(rolloutDone)
			l.rollout(t)
			l.Report.RolloutCompletedAt = time.Now()
		}()
	} else {
		close(rolloutDone)
	}
	measurementStop := make(chan time.Time, 1)
	measurementDone := make(chan struct{})
	go func() {
		defer close(measurementDone)
		previous, observed := initial, began
		stopAt := l.Report.Started.Add(l.Report.Parameters.Duration)
		stopping := !l.Report.Parameters.Rollout
		for i := 0; ; i++ {
			boundary := l.Report.Started.Add(time.Duration(i+1) * time.Second)
			if !waitUntil(t.Context(), boundary) {
				return
			}
			next := readRuntime()
			l.Report.ProcessRuntime.observe(i, observed, next)
			observed = next
			edge, err := l.sample(testnats.Context(t))
			if err != nil {
				t.Errorf("sample second %d: %v", i, err)
				return
			}
			second := Second{Index: i, Start: previous, End: edge, Kinds: make(map[string]Counts), UnavailableReasons: make(map[string]uint64)}
			for _, offer := range l.Report.Parameters.Offers {
				second.Kinds[offer.Kind] = Counts{Reasons: make(map[string]uint64)}
			}
			l.Report.Seconds = append(l.Report.Seconds, second)
			l.Report.MeasuredUntil = boundary
			previous = edge
			select {
			case stopAt = <-measurementStop:
				stopping = true
			default:
			}
			if stopping && !boundary.Before(stopAt) {
				return
			}
		}
	}()
	l.offerFor(t, l.Report.Parameters.Duration, true)
	<-rolloutDone
	stopSide()
	finishSide()
	if l.fixtureStop != nil {
		l.fixtureStop()
		<-l.fixtureDone
	}
	if l.Report.Parameters.Rollout {
		stopAt := l.Report.RolloutCompletedAt.Add(time.Second)
		if offeredUntil := l.Report.Started.Add(l.Report.Parameters.Duration); stopAt.Before(offeredUntil) {
			stopAt = offeredUntil
		}
		measurementStop <- stopAt
	}
	<-measurementDone
	final := must(l.sample(testnats.Context(t)))
	lastSecond := &l.Report.Seconds[len(l.Report.Seconds)-1]
	lastSecond.End = final
	l.answering.stop()
	l.finish(t)
	if err := l.Artifact(artifacts); err != nil {
		t.Error(err)
	}
}

func (l *Load) rollout(t *testing.T) {
	steps := l.Report.Parameters.RolloutSteps
	if steps == 0 {
		steps = l.Report.Parameters.Replicas
	}
	for i := range steps {
		event := Replacement{Old: i, Started: time.Now(), OverlapAttemptLimit: rolloutOverlapAttemptLimit}
		successor := l.startReplica(t)
		event.Successor, event.Ready = successor.id, time.Now()
		l.mu.Lock()
		eventIndex := len(l.Report.Replacements)
		l.Report.Replacements = append(l.Report.Replacements, event)
		l.mu.Unlock()
		testwait.Until(t, "all rate slots to be covered by the old replicas and the ready successor", func() (string, bool) {
			edge, err := l.sample(testnats.Context(t))
			if err != nil {
				return err.Error(), false
			}
			holders, total := 0, 0
			for _, replica := range edge.Replicas {
				if replica.Slots > 0 {
					holders++
				}
				total += replica.Slots
			}
			return fmt.Sprintf("%d holders, %d slots", holders, total), holders == l.Report.Parameters.Replicas+1 && total == 72
		})
		for {
			from := time.Now()
			boundary := time.Since(l.Report.Started)/time.Second + 2
			completed := waitUntil(testnats.Context(t), l.Report.Started.Add(boundary*time.Second))
			until := time.Now()
			l.slotMu.Lock()
			changes := l.slotChanges
			l.slotMu.Unlock()
			accepted, err := event.recordOverlap(changes, l.Report.Parameters.Replicas, from, until)
			l.mu.Lock()
			l.Report.Replacements[eventIndex] = event
			l.mu.Unlock()
			if err != nil {
				t.Error(err)
				return
			}
			if !completed {
				return
			}
			if accepted {
				break
			}
		}
		l.mu.Lock()
		old := l.replicas[i]
		l.mu.Unlock()
		event.OldStopStarted = time.Now()
		l.mu.Lock()
		old.stopping = true
		l.Report.Replacements[eventIndex] = event
		l.mu.Unlock()
		ctx, cancel := context.WithTimeout(testnats.Context(t), 30*time.Second)
		err := old.service.Stop(ctx)
		cancel()
		if err != nil {
			t.Errorf("stop rollout replica %d: %v", old.id, err)
			return
		}
		event.OldStopped = time.Now()
		l.mu.Lock()
		l.Report.Replacements[eventIndex] = event
		l.mu.Unlock()
		l.awaitSlots(t)
	}
}

func waitUntil(ctx context.Context, at time.Time) bool {
	if delay := time.Until(at); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return false
		}
	}
	return ctx.Err() == nil
}
