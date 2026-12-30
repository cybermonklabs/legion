package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type tokenIntake struct {
	t         *testing.T
	hub       *testnatscallout.Hub
	refuse    *atomic.Int64
	pause     time.Duration
	admin     jetstream.JetStream
	stream    jetstream.Stream
	tokenFile string
	logs      *lockedBuffer
	spec      ConsumerSpec
	pool      *pgxpool.Pool
	feed      *dispatchFeed
	facts     *tokenFacts

	mu       sync.Mutex
	projects map[feedRead]json.RawMessage
	last     int64
	sent     map[string]uint64
}

func newTokenIntake(t *testing.T, subjects ...string) *tokenIntake {
	t.Helper()
	refuse := &atomic.Int64{}
	hub := testnatscallout.Start(t, "daemon/-/*="+daemonGrantAccount, func(ctx context.Context, raw string) (string, bool, time.Time, time.Time, error) {
		if refuse.Load() > 0 {
			refuse.Add(-1)
			return "", false, time.Time{}, time.Time{}, errors.New("the key set of the token's issuer could not be read")
		}
		return readDaemonGrantToken(ctx, raw)
	})
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	stream, err := admin.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: notificationStream, Subjects: subjects})
	if err != nil {
		t.Fatalf("create the notification stream as the hub's admin: %v", err)
	}
	r := &tokenIntake{t: t, hub: hub, refuse: refuse, pause: settledReconnect, admin: admin, stream: stream, tokenFile: daemonGrantTokenFile(t), logs: &lockedBuffer{},
		pool: migratedPool(t), feed: newDispatchFeed(), facts: newTokenFacts(), projects: map[feedRead]json.RawMessage{}, last: 100, sent: map[string]uint64{}}
	r.spec = consumerSpec(r.logs)
	r.spec.Repositories = []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion"), ghrepo.MustParse("acme/widgets")}
	r.spec.ReadDispatchEvent = r.feed.read
	r.spec.ReadDispatchProjectEvent = func(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		event, stored := r.projects[feedRead{project, id}]
		return event, stored, nil
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the daemon's log:\n%s", r.logs)
		}
	})
	return r
}

func (r *tokenIntake) names() []string {
	return []string{dispatchConsumerName(r.spec.Project), githubConsumerName(r.spec.Project), WakeConsumerName(r.spec.Project)}
}

type tokenFacts struct {
	mu      sync.Mutex
	applied map[string]int
	gates   map[string]*factGate
}

type factGate struct {
	once          sync.Once
	entered, open chan struct{}
}

func newTokenFacts() *tokenFacts {
	return &tokenFacts{applied: map[string]int{}, gates: map[string]*factGate{}}
}

func (f *tokenFacts) hold(label string) *factGate {
	gate := &factGate{entered: make(chan struct{}), open: make(chan struct{})}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gates[label] = gate
	return gate
}

func (f *tokenFacts) Apply(ctx context.Context, _ pgx.Tx, fact Fact) (Result, error) {
	label := tokenFactLabel(fact)
	f.mu.Lock()
	gate := f.gates[label]
	f.mu.Unlock()
	if gate != nil {
		gate.once.Do(func() { close(gate.entered) })
		select {
		case <-gate.open:
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied[label]++
	return Result{}, nil
}

func (f *tokenFacts) counts() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.applied)
}

func tokenFactLabel(fact Fact) string {
	switch fact := fact.(type) {
	case DispatchIssue:
		return fmt.Sprintf("issue event %d", fact.Seq)
	case ProjectUpdated:
		return fmt.Sprintf("project event %d of %s", fact.Seq, fact.Project)
	case PullRequestOpened:
		return fmt.Sprintf("pull request %d", fact.Number)
	case ListenerWake:
		return fact.Report
	default:
		return fmt.Sprintf("%T", fact)
	}
}

type tokenEvent struct {
	label, consumer, subject string
	data                     []byte
}

func (r *tokenIntake) next() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last++
	return r.last
}

func (r *tokenIntake) issueEvent() tokenEvent {
	r.t.Helper()
	id := r.next()
	key := r.spec.Project + "-7"
	event := fmt.Sprintf(`{"id":%d,"issue_key":%q,"project":%q,"seq":%d,"notify":false,"type":"issue.updated","payload":{"key":%q,"status":"todo"}}`,
		id, key, r.spec.Project, id, key)
	return tokenEvent{label: fmt.Sprintf("issue event %d", id), consumer: dispatchConsumerName(r.spec.Project),
		subject: "notifications.dispatch.issue." + r.spec.Project + "." + key + ".issue.updated", data: r.feed.published(r.t, event)}
}

func (r *tokenIntake) projectEvent(project string) tokenEvent {
	r.t.Helper()
	return r.rankEvent(project, "project.updated", fmt.Sprintf(`{"key":%q}`, project))
}

func (r *tokenIntake) visibilityEvent() tokenEvent {
	r.t.Helper()
	return r.rankEvent(r.spec.Project, "project.access_changed", fmt.Sprintf(`{"project":%q,"change":"visibility","rank_revision":4}`, r.spec.Project))
}

func (r *tokenIntake) rankEvent(project, eventType, payload string) tokenEvent {
	r.t.Helper()
	id := r.next()
	event := fmt.Sprintf(`{"id":%d,"issue_key":null,"project":%q,"seq":%d,"type":%q,"payload":%s}`, id, project, id, eventType, payload)
	r.mu.Lock()
	r.projects[feedRead{project, id}] = json.RawMessage(event)
	r.mu.Unlock()
	return tokenEvent{label: fmt.Sprintf("project event %d of %s", id, project), consumer: dispatchConsumerName(r.spec.Project),
		subject: "notifications.dispatch.project." + project + "." + eventType, data: envelopeJSON(r.t, fmt.Sprintf("dispatch-%d", id), "dispatch", event)}
}

func (r *tokenIntake) githubEvent() tokenEvent {
	r.t.Helper()
	number := r.next()
	data := editedJSON(r.t, capturedGitHubEnvelope(r.t, "pr-opened.json"), func(envelope map[string]any) {
		payload, ok := envelope["payload"].(string)
		if !ok {
			r.t.Fatal("the captured pull request's envelope carries no payload string")
		}
		envelope["payload"] = string(editedJSON(r.t, []byte(payload), func(fields map[string]any) { fields["number"] = strconv.FormatInt(number, 10) }))
		id := fmt.Sprintf("delivery-%d", number)
		envelope["event_id"], envelope["source_event_id"], envelope["dedupe_key"] = id, id, "github."+id
	})
	return tokenEvent{label: fmt.Sprintf("pull request %d", number), consumer: githubConsumerName(r.spec.Project),
		subject: fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", number), data: data}
}

func (r *tokenIntake) wakeEvent() tokenEvent {
	r.t.Helper()
	label := fmt.Sprintf("wake %d", r.next())
	return tokenEvent{label: label, consumer: WakeConsumerName(r.spec.Project), subject: "notifications.legion.wake",
		data: envelopeJSON(r.t, label, "envoy", fmt.Sprintf(`{"kind":"listener_ready","at":%d}`, time.Now().UnixMilli()))}
}

func (r *tokenIntake) oneOfEach() []tokenEvent {
	r.t.Helper()
	return []tokenEvent{r.issueEvent(), r.projectEvent(r.spec.Project), r.githubEvent(), r.wakeEvent()}
}

func (r *tokenIntake) oneForEachConsumer() []tokenEvent {
	r.t.Helper()
	return []tokenEvent{r.issueEvent(), r.githubEvent(), r.wakeEvent()}
}

func (r *tokenIntake) private(events ...tokenEvent) []tokenEvent {
	private := slices.Clone(events)
	for i := range private {
		private[i].subject = "private." + r.spec.Project + "." + private[i].subject
	}
	return private
}

func (r *tokenIntake) publish(events ...tokenEvent) map[string]uint64 {
	r.t.Helper()
	last := map[string]uint64{}
	for _, event := range events {
		last[event.consumer] = publish(r.t, r.admin, event.subject, event.data).Sequence
		r.mu.Lock()
		r.sent[event.consumer]++
		r.mu.Unlock()
	}
	return last
}

type tokenDaemon struct {
	js        jetstream.JetStream
	consumers *Consumers
	cancel    context.CancelFunc
	done      chan error
	openedIn  time.Duration
}

func (r *tokenIntake) connect() jetstream.JetStream {
	r.t.Helper()
	conn, err := natsauth.ConnectService([]string{r.hub.URL()}, r.tokenFile, natsauth.ServiceTokenFileKey, r.t.Name(),
		nats.Timeout(10*time.Second), natsauth.LogEvents(r.spec.Logger), natsauth.ReconnectForever())
	if err != nil {
		r.t.Fatalf("connect the daemon through the auth service: %v\nthe auth service's log:\n%s", err, r.hub.ServiceLog())
	}
	r.t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		r.t.Fatalf("open JetStream on the daemon's connection: %v", err)
	}
	return js
}

func (r *tokenIntake) open() *tokenDaemon {
	r.t.Helper()
	d := &tokenDaemon{js: r.connect()}
	started := time.Now()
	consumers, err := OpenConsumers(testwait.Context(r.t), d.js, testpg.ForProject(r.pool), r.spec)
	if err != nil {
		r.t.Fatalf("OpenConsumers with the daemon's token: %v", err)
	}
	d.consumers, d.openedIn = consumers, time.Since(started)
	return d
}

func (r *tokenIntake) run(d *tokenDaemon) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	d.cancel, d.done = cancel, make(chan error, 1)
	go func() { d.done <- d.consumers.Run(ctx, r.facts) }()
	r.t.Cleanup(func() { r.kill(d) })
}

func (r *tokenIntake) start() *tokenDaemon {
	r.t.Helper()
	d := r.open()
	r.run(d)
	return d
}

func (r *tokenIntake) kill(d *tokenDaemon) {
	if d.done == nil {
		return
	}
	d.js.Conn().Close()
	d.cancel()
	<-d.done
	d.done = nil
}

func (r *tokenIntake) settle() {
	r.t.Helper()
	r.awaitAcknowledged(r.publish(r.oneForEachConsumer()...))
}

func (r *tokenIntake) awaitAcknowledged(last map[string]uint64) {
	r.t.Helper()
	for name, sequence := range last {
		testwait.Eventually(r.t, fmt.Sprintf("%s acknowledging every event through stream sequence %d", name, sequence), func() bool {
			info, err := r.info(name)
			return err == nil && info.AckFloor.Stream >= sequence && info.NumAckPending == 0
		})
	}
}

func (r *tokenIntake) info(name string) (*jetstream.ConsumerInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	consumer, err := r.stream.Consumer(ctx, name)
	if err != nil {
		return nil, err
	}
	return consumer.CachedInfo(), nil
}

func (r *tokenIntake) requireAppliedOnce(what string, events ...tokenEvent) {
	r.t.Helper()
	counts := r.facts.counts()
	for _, event := range events {
		if counts[event.label] != 1 {
			r.t.Errorf("%s: %s, on %s, was applied %d times, want once", what, event.label, event.subject, counts[event.label])
		}
	}
}

func (r *tokenIntake) requireNeverApplied(what string, events ...tokenEvent) {
	r.t.Helper()
	counts := r.facts.counts()
	for _, event := range events {
		if counts[event.label] != 0 {
			r.t.Errorf("%s: %s, on %s, was applied %d times, want never", what, event.label, event.subject, counts[event.label])
		}
	}
}

func (r *tokenIntake) requireOnlyTheEarlierDeleteRefused(starts int) {
	r.t.Helper()
	if lines := daemonGrantRefusals(r.logs, r.hub, r.spec.Project); lines != "" {
		r.t.Errorf("the daemon's token was refused a permission beside the delete of the earlier consumer:\n%s", lines)
	}
	subject := consumerDeleteSubject(previousConsumerNames(r.spec.Project)[0])
	testwait.Eventually(r.t, fmt.Sprintf("the hub's %d refused deletes, one for each start", starts), func() bool {
		return countLines(r.hub.ServerLog(), "Publish Violation", subject) >= starts
	})
	if refused := countLines(r.hub.ServerLog(), "Publish Violation", subject); refused != starts {
		r.t.Errorf("the hub refused %d deletes of the earlier consumer over %d starts, want one for each start", refused, starts)
	}
	if warned := countLines(r.logs.String(), "level=WARN", "an earlier release's durable consumer's delete was not answered in time"); warned != starts {
		r.t.Errorf("the daemon warned %d times of the refused delete over %d starts, want once for each start", warned, starts)
	}
}

func countLines(log string, parts ...string) int {
	count := 0
	for line := range strings.SplitSeq(log, "\n") {
		if !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(line, part) }) {
			count++
		}
	}
	return count
}

var release3410GitHubKinds = []string{
	"comment", "default_branch", "github_app_authorization", "installation", "installation_repositories", "issue", "job", "mention",
	"merge_group", "pr", "push", "repository", "review", "sub_issue", "workflow",
}

func release3410Consumers(ackWait time.Duration) []jetstream.ConsumerConfig {
	var github []string
	for _, repository := range []string{"sjawhar.legion", "acme.widgets"} {
		for _, kind := range release3410GitHubKinds {
			github = append(github, "notifications.github."+repository+"."+kind, "notifications.github."+repository+"."+kind+".>")
		}
		github = append(github, "notifications.github."+repository+".stream.>")
	}
	durable := func(name string, filters ...string) jetstream.ConsumerConfig {
		config := jetstream.ConsumerConfig{Durable: name, AckPolicy: jetstream.AckExplicitPolicy, AckWait: ackWait, DeliverPolicy: jetstream.DeliverNewPolicy}
		if len(filters) == 1 {
			config.FilterSubject = filters[0]
		} else {
			config.FilterSubjects = filters
		}
		return config
	}
	return []jetstream.ConsumerConfig{
		durable("legion-go-CAPTURE-dispatch", "notifications.dispatch.issue.>", "notifications.dispatch.project.CAPTURE.project.updated",
			"notifications.dispatch.project.CAPTURE.project.access_changed"),
		durable("legion-go-CAPTURE-github", github...),
		durable("legion-go-CAPTURE-wake", "notifications.legion.wake"),
		durable("legion-go-CAPTURE-dispatch-server", "notifications.dispatch.server.started"),
	}
}

func (r *tokenIntake) leaveAtRelease3410(passed ...tokenEvent) (acknowledged, delivered, waiting []tokenEvent) {
	r.t.Helper()
	ctx := testwait.Context(r.t)
	consumers := map[string]jetstream.Consumer{}
	for _, config := range release3410Consumers(r.spec.AckWait) {
		consumer, err := r.stream.CreateConsumer(ctx, config)
		if err != nil {
			r.t.Fatalf("create %s as release 34.1.0 leaves it: %v", config.Durable, err)
		}
		consumers[config.Durable] = consumer
	}
	acknowledged = r.oneForEachConsumer()
	delivered = r.oneForEachConsumer()
	waiting = append(r.oneOfEach(), r.oneOfEach()...)
	r.publish(passed...)
	r.publish(acknowledged...)
	r.publish(delivered...)
	r.publish(waiting...)
	for _, event := range acknowledged {
		batch, err := consumers[event.consumer].Fetch(1, jetstream.FetchMaxWait(testwait.Remaining(r.t)))
		if err != nil {
			r.t.Fatalf("take the first delivery of %s: %v", event.consumer, err)
		}
		message := testwait.Receive(r.t, "the first delivery of "+event.consumer, batch.Messages())
		if message == nil {
			r.t.Fatalf("take the first delivery of %s: none came: %v", event.consumer, batch.Error())
		}
		if err := message.DoubleAck(ctx); err != nil {
			r.t.Fatalf("acknowledge the first delivery of %s: %v", event.consumer, err)
		}
	}
	for _, event := range delivered {
		takeDelivery(r.t, consumers[event.consumer])
	}
	return acknowledged, delivered, waiting
}

type consumerPlace struct {
	created           time.Time
	acknowledged      uint64
	delivered         uint64
	unacknowledged    int
	waiting           uint64
	deliver           jetstream.DeliverPolicy
	consumerDelivered uint64
}

func (r *tokenIntake) places() map[string]consumerPlace {
	r.t.Helper()
	places := map[string]consumerPlace{}
	for _, name := range r.names() {
		info := consumerInfo(r.t, r.stream, name)
		places[name] = consumerPlace{created: info.Created, acknowledged: info.AckFloor.Stream, delivered: info.Delivered.Stream,
			unacknowledged: info.NumAckPending, waiting: info.NumPending, deliver: info.Config.DeliverPolicy, consumerDelivered: info.Delivered.Consumer}
	}
	return places
}

//nolint:paralleltest // it bounds the start on the wall clock (previousConsumerDeleteBound, deleteBoundMargin), which the load of tests beside it can cross.
func TestAStartOnTheServiceTokenKeepsThePlacesOfRelease3410(t *testing.T) {
	r := newTokenIntake(t, "notifications.>", "private.>")
	acknowledged, delivered, waiting := r.leaveAtRelease3410()
	before := r.places()
	for name, place := range before {
		if place.unacknowledged != 1 || place.waiting < 2 || place.acknowledged == 0 {
			t.Fatalf("%s before the start = %+v, want an acknowledged event, one delivered and not acknowledged, and at least two waiting", name, place)
		}
	}

	d := r.open()
	if d.openedIn < previousConsumerDeleteBound || d.openedIn >= previousConsumerDeleteBound+deleteBoundMargin {
		t.Errorf("the start took %s, want at least its refused delete's bound, %s, and less than %s more", d.openedIn, previousConsumerDeleteBound, deleteBoundMargin)
	}
	for name, place := range r.places() {
		if place != before[name] {
			t.Errorf("%s after the start = %+v, want its place kept: %+v", name, place, before[name])
		}
	}
	r.run(d)
	r.settle()
	r.requireNeverApplied("acknowledged before the start", acknowledged...)
	r.requireAppliedOnce("delivered and not acknowledged before the start", delivered...)
	r.requireAppliedOnce("waiting before the start", waiting...)
	r.requireOnlyTheEarlierDeleteRefused(1)
	earlier := previousConsumerNames(r.spec.Project)[0]
	if _, err := r.info(earlier); err != nil {
		t.Errorf("%s, whose delete the hub refused, cannot be read: %v", earlier, err)
	}
}

func TestAStartOnTheServiceTokenAppliesThePrivateEventsThatWaitOverRelease3410(t *testing.T) {
	t.Parallel()
	r := newTokenIntake(t, "notifications.>", "private.>")
	passed := r.private(r.issueEvent(), r.projectEvent(r.spec.Project), r.visibilityEvent(), r.wakeEvent())
	_, delivered, waiting := r.leaveAtRelease3410(passed...)
	private := r.private(r.issueEvent(), r.projectEvent(r.spec.Project), r.visibilityEvent(), r.wakeEvent())
	r.publish(private...)
	r.start()
	r.settle()
	r.requireAppliedOnce("delivered and not acknowledged before the start", delivered...)
	r.requireAppliedOnce("waiting before the start", waiting...)
	r.requireAppliedOnce("the private events waiting before the start", private...)
	for _, event := range passed {
		t.Logf("stored before the last event the earlier reader took: %s, %s, applied %d times", event.subject, event.label, r.facts.counts()[event.label])
	}
	r.requireOnlyTheEarlierDeleteRefused(1)
}

func TestTheIntakeOnTheServiceTokenAppliesWhatWaitedThroughAnOutage(t *testing.T) {
	t.Parallel()
	for _, form := range []string{"public", "private"} {
		for _, outage := range []struct {
			name   string
			starts int
			over   func(r *tokenIntake, d *tokenDaemon, gates []*factGate, publishLate func())
		}{
			{"a restart of the daemon", 2, func(r *tokenIntake, d *tokenDaemon, gates []*factGate, publishLate func()) {
				r.kill(d)
				publishLate()
				release(gates)
				r.start()
			}},
			{"a restart of the server", 0, func(r *tokenIntake, d *tokenDaemon, gates []*factGate, publishLate func()) {
				reconnected := d.js.Conn().Stats().Reconnects
				r.hub.StopServer(r.t)
				r.hub.StartServer(r.t)
				publishLate()
				release(gates)
				r.awaitReconnect(d, reconnected)
			}},
			{"a reconnect that the auth service refuses three times", 1, func(r *tokenIntake, d *tokenDaemon, gates []*factGate, publishLate func()) {
				reconnected, asked := d.js.Conn().Stats().Reconnects, len(r.hub.Tokens())
				r.refuse.Store(3)
				if err := d.js.Conn().ForceReconnect(); err != nil {
					r.t.Fatalf("break the daemon's connection: %v", err)
				}
				publishLate()
				release(gates)
				r.awaitReconnect(d, reconnected)
				if made := len(r.hub.Tokens()) - asked; made != 4 || r.refuse.Load() != 0 {
					r.t.Errorf("the daemon showed its token %d times with %d refusals left, want four times: three refused, then the one admitted", made, r.refuse.Load())
				}
			}},
			{"a restart of the server with no auth service at first", 0, func(r *tokenIntake, d *tokenDaemon, gates []*factGate, publishLate func()) {
				reconnected := d.js.Conn().Stats().Reconnects
				r.hub.StopService()
				r.hub.StopServer(r.t)
				r.hub.StartServer(r.t)
				publishLate()
				release(gates)
				if d.js.Conn().IsConnected() {
					r.t.Error("the daemon is connected while no auth service admits it")
				}
				r.hub.StartService(r.t)
				r.awaitReconnect(d, reconnected)
			}},
			{"breaks of its connection while the server runs", 1, func(r *tokenIntake, d *tokenDaemon, gates []*factGate, publishLate func()) {
				r.breakConnection(d)
				publishLate()
				r.breakConnection(d)
				release(gates)
			}},
		} {
			t.Run(form+" events over "+outage.name, func(t *testing.T) {
				t.Parallel()
				r := newTokenIntake(t, "notifications.>", "private.>")
				in := func(events ...tokenEvent) []tokenEvent {
					if form == "private" {
						return r.private(events...)
					}
					return events
				}
				d := r.start()
				applied := r.oneOfEach()
				r.publish(applied...)
				r.settle()
				r.requireAppliedOnce("applied before the outage", applied...)

				delivered := append(in(r.issueEvent()), append([]tokenEvent{r.githubEvent()}, in(r.wakeEvent())...)...)
				var gates []*factGate
				for _, event := range delivered {
					gates = append(gates, r.facts.hold(event.label))
				}
				r.publish(delivered...)
				r.requireDeliveredAndHeld(gates)
				waiting := append(in(r.issueEvent(), r.projectEvent(r.spec.Project), r.visibilityEvent(), r.wakeEvent()), r.githubEvent())
				r.publish(waiting...)
				r.requireOneInHandAndOthersWaiting()
				late := append(in(r.issueEvent(), r.wakeEvent()), r.githubEvent())
				outage.over(r, d, gates, func() { r.publish(late...) })
				r.settle()
				r.requireAppliedOnce("applied before the outage", applied...)
				r.requireAppliedOnce("delivered and not acknowledged at the outage", delivered...)
				r.requireAppliedOnce("waiting through the outage", waiting...)
				r.requireAppliedOnce("stored during the outage", late...)
				if outage.starts > 0 {
					r.requireOnlyTheEarlierDeleteRefused(outage.starts)
				}
				if lines := daemonGrantRefusals(r.logs, r.hub, r.spec.Project); lines != "" {
					t.Errorf("the daemon's token was refused a permission beside the delete of the earlier consumer:\n%s", lines)
				}
			})
		}
	}
}

func (r *tokenIntake) requireDeliveredAndHeld(gates []*factGate) {
	r.t.Helper()
	var missing []string
	held := testwait.Holds(20*time.Second, 50*time.Millisecond, func() bool {
		missing = nil
		if !slices.ContainsFunc(gates, func(gate *factGate) bool {
			select {
			case <-gate.entered:
				return true
			default:
				return false
			}
		}) {
			missing = append(missing, "a handler that holds one of the events")
		}
		for _, name := range r.names() {
			if info, err := r.info(name); err != nil || info.NumAckPending == 0 {
				missing = append(missing, name+" with a delivery it has not acknowledged")
			}
		}
		return len(missing) == 0
	})
	if !held {
		r.t.Errorf("before the outage, missing: %s", strings.Join(missing, "; "))
	}
}

func release(gates []*factGate) {
	for _, gate := range gates {
		close(gate.open)
	}
}

func (r *tokenIntake) breakConnection(d *tokenDaemon) {
	r.t.Helper()
	reconnected := d.js.Conn().Stats().Reconnects
	if err := d.js.Conn().ForceReconnect(); err != nil {
		r.t.Fatalf("break the daemon's connection: %v", err)
	}
	r.awaitReconnect(d, reconnected)
	time.Sleep(r.pause)
}

func (r *tokenIntake) requireOneInHandAndOthersWaiting() {
	r.t.Helper()
	var missing []string
	if !testwait.Holds(20*time.Second, 50*time.Millisecond, func() bool {
		missing = nil
		for _, name := range r.names() {
			info, err := r.info(name)
			switch {
			case err != nil:
				missing = append(missing, fmt.Sprintf("%s could not be read: %v", name, err))
			case info.NumAckPending != 1 || info.NumPending == 0:
				missing = append(missing, fmt.Sprintf("%s has %d in hand and %d waiting", name, info.NumAckPending, info.NumPending))
			}
		}
		return len(missing) == 0
	}) {
		r.t.Errorf("when the connection breaks, each reader must have one event in hand and at least one waiting: %s", strings.Join(missing, "; "))
	}
}

func (r *tokenIntake) most(span time.Duration, read func(*jetstream.ConsumerInfo) int) map[string]int {
	r.t.Helper()
	most := map[string]int{}
	for end := time.Now().Add(span); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		for _, name := range r.names() {
			info, err := r.info(name)
			if err != nil {
				r.t.Fatalf("read %s: %v", name, err)
			}
			most[name] = max(most[name], read(info))
		}
	}
	return most
}

func (r *tokenIntake) requireOneInHand(when string) {
	r.t.Helper()
	most := r.most(3*time.Second, func(info *jetstream.ConsumerInfo) int { return info.NumAckPending })
	r.t.Logf("events in hand %s: %v", when, most)
	for name, count := range most {
		if count > 1 {
			r.t.Errorf("%s: %s had %d events in hand at one time, want one", when, name, count)
		}
	}
}

func (r *tokenIntake) requireOneOpenPull(when string) {
	r.t.Helper()
	open := func(info *jetstream.ConsumerInfo) int { return info.NumWaiting }
	testwait.Holds(pullExpiry+5*time.Second, 100*time.Millisecond, func() bool {
		for _, name := range r.names() {
			if info, err := r.info(name); err != nil || open(info) != 1 {
				return false
			}
		}
		return true
	})
	most := r.most(pullExpiry+5*time.Second, open)
	r.t.Logf("open pulls %s: %v", when, most)
	for name, count := range most {
		if count != 1 {
			r.t.Errorf("%s: %s had %d pulls open at the hub, want one", when, name, count)
		}
	}
}

func (r *tokenIntake) awaitReconnect(d *tokenDaemon, before uint64) {
	r.t.Helper()
	testwait.Eventually(r.t, "the daemon's connection to the hub after the outage", func() bool {
		return d.js.Conn().IsConnected() && d.js.Conn().Stats().Reconnects > before
	})
}

func TestTheIntakeOnTheServiceTokenAddsAndRemovesProjectsWhileEventsWait(t *testing.T) {
	t.Parallel()
	for _, form := range []string{"public", "private"} {
		t.Run("its own events in the "+form+" form", func(t *testing.T) {
			t.Parallel()
			r := newTokenIntake(t, "notifications.>", "private.>")
			own := func() []tokenEvent {
				events := []tokenEvent{r.issueEvent(), r.projectEvent(r.spec.Project), r.wakeEvent()}
				if form == "private" {
					return r.private(events...)
				}
				return events
			}
			d := r.start()
			before := r.projectEvent("OTHER")
			r.publish(before)

			change := func(what string, projects ...string) {
				t.Helper()
				held := r.issueEvent()
				gate := r.facts.hold(held.label)
				r.publish(held)
				testwait.Receive(t, "the issue event held while the projects change", gate.entered)
				waiting := own()
				r.publish(waiting...)
				place := r.places()[dispatchConsumerName(r.spec.Project)]
				if err := d.consumers.SetRankProjects(testwait.Context(t), projects); err != nil {
					t.Fatalf("%s with the daemon's token: %v", what, err)
				}
				changed := r.places()[dispatchConsumerName(r.spec.Project)]
				if changed.created != place.created || changed.acknowledged != place.acknowledged || changed.delivered < place.delivered || changed.unacknowledged < place.unacknowledged {
					t.Errorf("%s moved the Dispatch consumer from %+v to %+v, want its place kept", what, place, changed)
				}
				close(gate.open)
				r.settle()
				r.requireAppliedOnce(what+": the held event", held)
				r.requireAppliedOnce(what+": the project's own events that waited", waiting...)
				later := own()
				r.publish(later...)
				r.settle()
				r.requireAppliedOnce(what+": the project's own events after it", later...)
			}

			change("adding OTHER", "OTHER")
			heard := r.projectEvent("OTHER")
			r.publish(heard)
			r.settle()
			r.requireNeverApplied("OTHER's event before it was added", before)
			r.requireAppliedOnce("OTHER's event while it was added", heard)

			change("removing OTHER")
			after := r.projectEvent("OTHER")
			r.publish(after)
			r.settle()
			r.requireNeverApplied("OTHER's event after it was removed", after)
			r.requireOnlyTheEarlierDeleteRefused(1)
		})
	}
}

func TestAStartOnTheServiceTokenOverAStreamWithoutPrivateSubjects(t *testing.T) {
	t.Parallel()
	r := newTokenIntake(t, "notifications.>")
	_, delivered, waiting := r.leaveAtRelease3410()
	before := r.places()
	d := r.open()
	for name, place := range r.places() {
		if place != before[name] {
			t.Errorf("%s after the start = %+v, want its place kept: %+v", name, place, before[name])
		}
	}
	r.run(d)
	r.settle()
	r.requireAppliedOnce("delivered and not acknowledged before the start", delivered...)
	r.requireAppliedOnce("waiting before the start", waiting...)
	r.requireOnlyTheEarlierDeleteRefused(1)
	for _, name := range r.names() {
		config := consumerInfo(t, r.stream, name).Config
		t.Logf("the start goes on over a stream that stores no private subject: %s has the filters %q", name, append(config.FilterSubjects, config.FilterSubject))
	}

	config := r.stream.CachedInfo().Config
	config.Subjects = append(config.Subjects, "private.>")
	if _, err := r.admin.UpdateStream(testwait.Context(t), config); err != nil {
		t.Fatalf("make the stream store private subjects while the daemon runs: %v", err)
	}
	private := r.private(r.issueEvent(), r.projectEvent(r.spec.Project), r.visibilityEvent(), r.wakeEvent())
	r.publish(private...)
	r.settle()
	r.requireAppliedOnce("the private events sent once the stream stores them, with no restart of the daemon", private...)
}

const (
	pullExpiry       = 30 * time.Second
	settledReconnect = 2 * time.Second
)

func TestBreaksOfTheConnectionAloneLeaveEachReaderOnePullAndOneEventInHand(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name    string
		private bool
		pause   time.Duration
	}{{"public events", false, settledReconnect}, {"private events", true, settledReconnect}, {"private events with no pause between the breaks", true, 0}} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			r := newTokenIntake(t, "notifications.>", "private.>")
			r.pause = form.pause
			r.spec.AckWait = 30 * time.Second
			each := func() []tokenEvent {
				if form.private {
					return append(r.private(r.issueEvent(), r.wakeEvent()), r.githubEvent())
				}
				return r.oneForEachConsumer()
			}
			d := r.start()
			first := each()
			r.publish(first...)
			r.settle()
			r.requireOneOpenPull("before a break")
			for range 4 {
				r.breakConnection(d)
			}
			r.requireOneOpenPull("after four breaks with nothing waiting")

			held := each()
			var gates []*factGate
			for _, event := range held {
				gates = append(gates, r.facts.hold(event.label))
			}
			r.publish(held...)
			r.requireDeliveredAndHeld(gates)
			var waiting []tokenEvent
			for range 5 {
				waiting = append(waiting, each()...)
			}
			r.publish(waiting...)
			r.requireOneInHand("with five more waiting on each reader after the breaks")
			for range 3 {
				r.breakConnection(d)
			}
			r.requireOneInHand("after three more breaks with one event in hand and five waiting")
			release(gates)
			released := time.Now()
			r.settle()
			took := time.Since(released).Round(time.Millisecond)
			t.Logf("every event was acknowledged %s after the handlers went on", took)
			if took >= r.spec.AckWait/3 {
				t.Errorf("the events took %s to be acknowledged after the handlers went on: one waited for its acknowledge time, %s, to run out", took, r.spec.AckWait)
			}
			r.requireAppliedOnce("applied before the breaks", first...)
			r.requireAppliedOnce("in hand at the breaks", held...)
			r.requireAppliedOnce("waiting at the breaks", waiting...)
			for _, name := range r.names() {
				info, err := r.info(name)
				if err != nil {
					t.Fatalf("read %s: %v", name, err)
				}
				r.mu.Lock()
				sent := r.sent[name]
				r.mu.Unlock()
				t.Logf("%s delivered %d times for %d events", name, info.Delivered.Consumer, sent)
				if info.Delivered.Consumer != sent {
					t.Errorf("%s delivered %d times for %d events, want each event delivered once", name, info.Delivered.Consumer, sent)
				}
			}
			r.requireOneOpenPull("after the waiting events were applied")
		})
	}
}
