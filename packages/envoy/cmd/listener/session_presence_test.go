package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	olderInstance = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	newerInstance = "0b7a4c1e9d3f5a2b0b7a4c1e9d3f5a2b"

	presenceSubjects = "$KV." + native.PresenceBucket + "."

	presenceUnwrittenLine = "listener could not write a session's presence record; if this lasts, check that the bucket exists and that this user may write it"
	presenceWritesLine    = "listener writes presence records again"
	presenceUnstoppedLine = "listener could not delete a stopped process's presence record; the process reads as live until the record ages"
)

type presenceRecords struct {
	js  natsgo.JetStreamContext
	kv  natsgo.KeyValue
	met *metrics.Registry
}

func presenceWithoutBucket(rig *sessionConsumerRig, js natsgo.JetStreamContext) *presenceRecords {
	records := &presenceRecords{js: js, met: metrics.New()}
	rig.deps.presence = &presenceWriter{client: rig.harness.client, clock: rig.deps.clk(), logger: rig.harness.config.logger, writes: newPresenceWrites(records.met)}
	return records
}

func keepPresence(t *testing.T, rig *sessionConsumerRig) *presenceRecords {
	t.Helper()
	records := presenceWithoutBucket(rig, rig.harness.client.JS())
	records.makeBucket(t)
	return records
}

func (r *presenceRecords) makeBucket(t *testing.T) {
	t.Helper()
	kv, err := r.js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: native.PresenceBucket})
	if err != nil {
		t.Fatalf("make the presence bucket: %v", err)
	}
	r.kv = kv
}

func (r *presenceRecords) read(t *testing.T, sessionID, instance string) (native.Presence, bool) {
	t.Helper()
	key, err := native.PresenceKey(sessionID, instance)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := r.kv.Get(key)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return native.Presence{}, false
	}
	if err != nil {
		t.Fatalf("read the presence record %s: %v", key, err)
	}
	record, err := native.DecodePresence(entry.Value())
	if err != nil {
		t.Fatalf("decode the presence record %s: %v: %s", key, err, entry.Value())
	}
	return record, true
}

func (r *presenceRecords) storedAt(t *testing.T, sessionID, instance string) time.Time {
	t.Helper()
	key, err := native.PresenceKey(sessionID, instance)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := r.kv.Get(key)
	if err != nil {
		t.Fatalf("read the presence record %s: %v", key, err)
	}
	return entry.Created()
}

func (r *presenceRecords) requireHeld(t *testing.T, sessionID, when string, want map[string]bool) {
	t.Helper()
	for instance, wanted := range want {
		if _, held := r.read(t, sessionID, instance); held != wanted {
			t.Errorf("%s the bucket holds the record of process %q of %s: %t, want %t", when, instance, sessionID, held, wanted)
		}
	}
}

func (r *presenceRecords) requireOutcomes(t *testing.T, when string, written, failed, unkeyable int64) {
	t.Helper()
	for outcome, want := range map[string]int64{presenceWritten: written, presenceFailed: failed, presenceUnkeyable: unkeyable} {
		if got := termCounter(t, r.met, presenceWritesMetric, `{outcome="`+outcome+`"}`); got != want {
			t.Errorf("%s %s counts %d %s, want %d", when, presenceWritesMetric, got, outcome, want)
		}
	}
}

type presenceHookClock struct {
	clock.Clock
	beforePut, beforeStop func()
}

func (c presenceHookClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	if c.beforePut != nil {
		c.beforePut()
	}
	return c.Clock.WithDeadline(ctx, at)
}

func (c presenceHookClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if c.beforeStop != nil {
		c.beforeStop()
	}
	return c.Clock.WithTimeout(ctx, d)
}

func grantOf(p natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: slices.Clone(p.Publish), Deny: slices.Clone(p.PublishDeny)},
		Subscribe: testnats.GrantRules{Allow: slices.Clone(p.Subscribe), Deny: slices.Clone(p.SubscribeDeny)},
	}
}

type presenceHub struct {
	*testnats.Granted
	seed, public string
	js           natsgo.JetStreamContext
}

func startPresenceHub(t *testing.T, grant testnats.Grant) *presenceHub {
	t.Helper()
	seed, public := testnats.User(t)
	hub := &presenceHub{Granted: testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant}), seed: seed, public: public}
	js, err := testnats.Connect(t, hub.AdminURL).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	hub.js = js
	return hub
}

func (h *presenceHub) asListener() bus.ConnectOption {
	return bus.WithEnvironment(testnats.SeedOnly(h.seed))
}

func (h *presenceHub) rig(t *testing.T, client *bus.Client, options []bus.ConnectOption, sessionOptions ...session.SessionRegistryOption) *sessionConsumerRig {
	t.Helper()
	return newSessionConsumerRigOnHarness(t, newListenerDeliveryHarnessOn(t, client, sessionOptions...), h.AdminURL, h.URL(), nil, options)
}

type presenceCase struct {
	*causeCase
	*presenceRecords
	hub *presenceHub
}

func newPresenceCase(t *testing.T, grant testnats.Grant, cfg causeRigConfig, recorded ...string) *presenceCase {
	t.Helper()
	hub := startPresenceHub(t, grant)
	cfg.clientURL, cfg.clientOptions = hub.URL(), []bus.ConnectOption{hub.asListener()}
	cfg.deliveryURL, cfg.deliveryOptions = cfg.clientURL, cfg.clientOptions
	c := newCauseCaseOn(t, hub.AdminURL, cfg, append([]string{"$JS.API.>"}, recorded...)...)
	return &presenceCase{causeCase: c, presenceRecords: presenceWithoutBucket(c.a.sessionConsumerRig, hub.js), hub: hub}
}

func (p *presenceCase) puts(t *testing.T) []string {
	t.Helper()
	p.wire.syncRig(t, p.a.sessionConsumerRig)
	var instances []string
	for at, subject := range p.wire.log {
		if !strings.HasPrefix(subject, presenceSubjects) {
			continue
		}
		record, err := native.DecodePresence(p.wire.data[at])
		if err != nil {
			t.Fatalf("decode the record put to %s: %v", subject, err)
		}
		if want, err := native.PresenceKeySubject(record.SessionID, record.ClientInstanceID); err != nil || subject != want {
			t.Errorf("the record of %s, process %q, was put to %s, want %s (%v)", record.SessionID, record.ClientInstanceID, subject, want, err)
		}
		instances = append(instances, record.SessionID+" "+record.ClientInstanceID)
	}
	return instances
}

func (p *presenceCase) registerWhileThePutWaits(t *testing.T, s *causeSession, what string, want causeWant, during func()) {
	t.Helper()
	routes := p.a.deps.clock.(*causeRouteClock)
	registerOnWire(t, p.wire, p.a.sessionConsumerRig, p.a.met, s, what, want, func() *httptest.ResponseRecorder {
		ends := routes.Now().Add(400 * time.Millisecond)
		call := sendAsync(p.a, http.MethodPost, "/v1/interests/subscribe", s.encoded(t, s.body))
		routes.AwaitArmedAt(t, "the limit of the presence put", ends)
		if during != nil {
			during()
		}
		routes.Set(ends)
		testwait.Receive(t, what+" to be answered", call.done)
		return call.recorder
	})
}

func TestARegistrationWritesOnePresenceRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"(1) a full, an unchanged and a fallen-back registration, and titles past the record's bounds", presenceRowRegistrations},
		{"(2) no bucket", presenceRowNoBucket},
		{"(3) no right to write", presenceRowNoRight},
		{"(4) one session's put gets no answer", presenceRowOneUnanswered},
		{"(5) no time left, and a client that hangs up", presenceRowWindow},
		{"(6) the older of two processes stops, and the newer in a second run", presenceRowStops},
		{"(7) an edge session renewed through an outage", presenceRowOutage},
		{"(8) each grant of a listener", presenceRowGrants},
		{"(9) a record with keys the codec does not know", presenceRowUnknownKeys},
		{"(10) NATS reconnects and the handshake hangs", presenceRowHeldHandshake},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func presenceRowRegistrations(t *testing.T) {
	reads := &knownLeaderReads{}
	p := newPresenceCase(t, grantOf(natsgrant.Listener("test-machine")), causeRigConfig{knownOptions: []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(reads.wrap)}}, presenceSubjects+">")
	reads.open(t, p.hub.AdminURL)
	p.makeBucket(t)
	s := newCauseSession(t, "presence", "notifications.team.presence")
	s.body = s.body.with("client_instance_id", " "+olderInstance+" ").with("title", "a present session")
	var want []string
	var last time.Time
	register := func(what string, path causeWant) {
		t.Helper()
		p.register(t, s, what, path)
		if record, held := p.read(t, s.id, olderInstance); !held || record.MachineID != "test-machine" || record.Title != "a present session" || record.Dir != "/work/causes" {
			t.Errorf("at the 200 of %s the record of its process is %+v (held %t), want its machine, title and directory", what, record, held)
		}
		at := p.storedAt(t, s.id, olderInstance)
		if !at.After(last) {
			t.Errorf("at the 200 of %s the record was stored at %s, want later than the one before, %s", what, at, last)
		}
		last = at
		want = append(want, s.id+" "+olderInstance)
		if got := p.puts(t); !slices.Equal(got, want) {
			t.Errorf("after %s the recorder holds the records of %q, want %d: %q", what, got, len(want), want)
		}
	}
	register("the full registration", wantFullPath)
	awaitPulled(t, p.a.consumers, []string{s.id})
	register("the registration with nothing changed", wantUnchangedPath)

	var fenced atomic.Bool
	reads.arm(s.id, func(_ context.Context, n int) error {
		if n == 2 && fenced.CompareAndSwap(false, true) {
			return errors.New("the fence's leader read did not answer")
		}
		return nil
	}, nil)
	_, before := p.a.registrations(t)
	register("the unchanged registration that fell back to the full path", wantFullPath)
	reads.disarm()
	if _, unchanged := p.a.registrations(t); !fenced.Load() || unchanged-before != 1 {
		t.Fatalf("the plant did not take: the registration's fence failed %t after %d unchanged writes, want one write and then the full path", fenced.Load(), unchanged-before)
	}
	p.requireOutcomes(t, "after three registrations", 3, 0, 0)

	long := strings.Repeat("a", native.PresenceTitleMaxBytes)
	for _, title := range []struct{ what, sent, held string }{
		{"title of 1,025 bytes", long + "a", long},
		{"title cut inside a character", long[1:] + "é", long[1:]},
		{"title with a line break", "first\nsecond", "first second"},
	} {
		titled := newCauseSession(t, "title")
		titled.body = titled.body.with("client_instance_id", olderInstance).with("title", title.sent)
		p.register(t, titled, "a registration with a "+title.what, wantFullPath)
		if record, held := p.read(t, titled.id, olderInstance); !held || record.Title != title.held {
			t.Errorf("a registration with a %s left a record (held %t) of title %q, want %q", title.what, held, record.Title, title.held)
		}
	}
}

func presenceRowNoBucket(t *testing.T) {
	p := newPresenceCase(t, grantOf(natsgrant.Listener("test-machine")), causeRigConfig{})
	unwrittenThenWritten(t, p, func(s *causeSession, what string, want causeWant) { p.register(t, s, what, want) }, func() { p.makeBucket(t) })
}

func presenceRowNoRight(t *testing.T) {
	grant := grantOf(natsgrant.Listener("test-machine"))
	grant.Publish.Allow = slices.DeleteFunc(grant.Publish.Allow, func(subject string) bool { return slices.Contains(natsgrant.Presence(), subject) })
	p := newPresenceCase(t, grant, causeRigConfig{})
	p.makeBucket(t)
	unwrittenThenWritten(t, p, func(s *causeSession, what string, want causeWant) {
		p.registerWhileThePutWaits(t, s, what, want, nil)
	}, func() {
		p.hub.Regrant(t, testnats.GrantedUser{Public: p.hub.public, Grant: grantOf(natsgrant.Listener("test-machine"))})
	})
}

func unwrittenThenWritten(t *testing.T, p *presenceCase, fail func(s *causeSession, what string, want causeWant), repair func()) {
	t.Helper()
	routes := p.a.deps.clock.(*causeRouteClock)
	s := newCauseSession(t, "unwritten", "notifications.team.unwritten")
	requireLines := func(when string, warnings, ends int) {
		t.Helper()
		logs := p.a.harness.logs.String()
		if got := len(linesIn(logs, presenceUnwrittenLine, map[string]any{"level": "WARN", "bucket": "KV_" + native.PresenceBucket})); got != warnings {
			t.Errorf("%s the listener has logged %d warnings, want %d", when, got, warnings)
		}
		if got := len(linesIn(logs, presenceWritesLine, map[string]any{"level": "INFO"})); got != ends {
			t.Errorf("%s the listener has logged %d end lines, want %d", when, got, ends)
		}
	}
	fail(s, "the first registration", wantFullPath)
	requireLines("after the first failed put", 1, 0)
	awaitPulled(t, p.a.consumers, []string{s.id})
	fail(s, "a heartbeat at once", wantUnchangedPath)
	routes.Advance(59 * time.Second)
	fail(s, "a heartbeat 59 s on", wantUnchangedPath)
	requireLines("within a minute of the warning", 1, 0)
	routes.Advance(time.Second)
	fail(s, "a heartbeat a minute on", wantUnchangedPath)
	requireLines("a minute after the warning", 2, 0)

	repair()
	p.register(t, s, "the heartbeat after the repair", wantUnchangedPath)
	p.requireHeld(t, s.id, "after the repair", map[string]bool{"": true})
	p.register(t, s, "the heartbeat after that", wantUnchangedPath)
	requireLines("after two written records", 2, 1)
	p.requireOutcomes(t, "after four failed and two written puts", 2, 4, 0)
}

func presenceRowOneUnanswered(t *testing.T) {
	refused, other := newCauseSession(t, "refused", "notifications.team.refused"), newCauseSession(t, "other", "notifications.team.other")
	grant := grantOf(natsgrant.Listener("test-machine"))
	grant.Publish.Deny = append(grant.Publish.Deny, presenceSubjects+refused.id+".*")
	p := newPresenceCase(t, grant, causeRigConfig{}, presenceSubjects+">")
	p.makeBucket(t)
	var want []string
	registerOther := func(when string) {
		t.Helper()
		if answer := p.a.send(http.MethodPost, "/v1/interests/subscribe", other.encoded(t, other.body), nil); answer.Code != http.StatusOK {
			t.Fatalf("the other session's registration %s answered %d %s", when, answer.Code, answer.Body.String())
		}
		want = append(want, other.id+" ")
		if got := p.puts(t); !slices.Equal(got, want) {
			t.Errorf("after the other session's registration %s the recorder holds the records of %q, want %q", when, got, want)
		}
	}
	p.registerWhileThePutWaits(t, refused, "the registration whose put gets no answer", causeWant{status: http.StatusOK}, func() {
		registerOther("while that put waits")
	})
	registerOther("just after that put ended")
	p.requireHeld(t, refused.id, "after its registration", map[string]bool{"": false})
	p.requireOutcomes(t, "after one unanswered put", 2, 1, 0)
}

func presenceRowWindow(t *testing.T) {
	unanswered, hungUp := newCauseSession(t, "window", "notifications.team.window"), newCauseSession(t, "hang_up", "notifications.team.window")
	grant := grantOf(natsgrant.Listener("test-machine"))
	grant.Publish.Deny = append(grant.Publish.Deny, presenceSubjects+unanswered.id+".*")
	p := newPresenceCase(t, grant, causeRigConfig{})
	p.makeBucket(t)
	bounds := newRouteBounds(p.a.deps)
	p.a.deps.presence.clock = bounds
	budgetEnds := bounds.Now().Add(p.a.deps.registrationBudgetOr())
	recorded, last := budgetEnds.Add(knownRecordWriteBound()-time.Millisecond), budgetEnds.Add(1250*time.Millisecond)
	if last.Sub(bounds.Now()) >= contracts.ListenerCallTimeout {
		t.Fatalf("the last answer comes %s after the registration began, past the %s its client waits", last.Sub(bounds.Now()), contracts.ListenerCallTimeout)
	}
	p.a.deps.consumers.beforeAnswer = func() { bounds.Set(budgetEnds) }
	p.a.known.SetRegistrationWriteFault(func(context.Context, string, []byte) error {
		bounds.Set(recorded)
		return nil
	})
	mark := bounds.mark()
	call := sendAsync(p.a, http.MethodPost, "/v1/interests/subscribe", unanswered.encoded(t, unanswered.body))
	put := testwait.Until(t, "the presence put to take its limit after the known-session write ended", func() (routeBound, bool) {
		for _, bound := range bounds.since(mark) {
			if bound.armed.Equal(recorded) {
				return bound, true
			}
		}
		return routeBound{}, false
	})
	t.Logf("CAUSE taken: armed %s after the budget's end, due %s after it, by\n%s", put.armed.Sub(budgetEnds), put.due.Sub(budgetEnds), put.by)
	bounds.Set(put.due)
	time.Sleep(3 * time.Second)
	for n, bound := range bounds.since(mark) {
		if !bound.armed.Before(recorded) {
			t.Logf("CAUSE limit %d: armed %s, due %s after the budget's end, by\n%s", n, bound.armed.Sub(budgetEnds), bound.due.Sub(budgetEnds), bound.by)
		}
	}
	testwait.Receive(t, "the registration whose put gets no answer to be answered", call.done)
	if call.recorder.Code != http.StatusOK || put.due.After(last) {
		t.Errorf("the registration whose earlier steps used its time was answered %d %s after its budget ended, want 200 by %s", call.recorder.Code, put.due.Sub(budgetEnds), last.Sub(budgetEnds))
	}
	p.requireOutcomes(t, "after the put with no answer", 0, 1, 0)
	p.a.deps.consumers.beforeAnswer = nil
	p.a.known.SetRegistrationWriteFault(nil)

	ctx, hangUp := context.WithCancel(t.Context())
	defer hangUp()
	p.a.deps.presence.clock = presenceHookClock{Clock: bounds, beforePut: hangUp}
	p.a.sendWithContext(ctx, http.MethodPost, "/v1/interests/subscribe", hungUp.encoded(t, hungUp.body), nil)
	if ctx.Err() == nil {
		t.Fatal("the plant did not take: the registration started no presence put")
	}
	p.requireHeld(t, hungUp.id, "after its client hung up", map[string]bool{"": true})
}

func presenceRowStops(t *testing.T) {
	hub := startPresenceHub(t, grantOf(natsgrant.Listener("test-machine")))
	rig := hub.rig(t, relayRigClient(t, hub.URL(), hub.asListener()), []bus.ConnectOption{hub.asListener()})
	records := presenceWithoutBucket(rig, hub.js)
	records.makeBucket(t)
	for sessionID, stopped := range map[string]string{"ses_presence_older_stops": olderInstance, "ses_presence_newer_stops": newerInstance} {
		for _, instance := range []string{olderInstance, newerInstance} {
			rig.post(t, "/v1/interests/subscribe", instanceRegistration(t, sessionID, "epoch-1", instance))
		}
		records.requireHeld(t, sessionID, "after both registrations", map[string]bool{olderInstance: true, newerInstance: true})
		if deleted := stopAnswer(t, stopSession(t, rig.mux, sessionID, "client_instance_id="+stopped)).Deleted; deleted == nil || *deleted != (stopped == newerInstance) {
			t.Errorf("the stop of %s answered deleted %v, want %t: the entry names the newer process", sessionID, deleted, stopped == newerInstance)
		}
		records.requireHeld(t, sessionID, "at the stop's answer", map[string]bool{olderInstance: stopped != olderInstance, newerInstance: stopped != newerInstance})
	}
}

func presenceRowOutage(t *testing.T) {
	const pub = "notifications.github.acme.pub.>"
	projects := []string{"PRIV"}
	permissions, err := natsgrant.Edge("test-machine", projects)
	if err != nil {
		t.Fatal(err)
	}
	edge, err := newEdgeGrant("test-machine", projects, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	hub := startPresenceHub(t, grantOf(permissions))
	bustest.ProvisionURL(t, hub.AdminURL, 1)
	owner, err := bus.ConnectOwningStream([]string{hub.AdminURL}, bus.WithReplicas(1), answeredRequests(t))
	if err != nil {
		t.Fatalf("make the stream as the admin: %v", err)
	}
	t.Cleanup(owner.Close)
	if _, err := legionagents.Open(t.Context(), owner.Conn, legionagents.WithReplicas(1)); err != nil {
		t.Fatalf("make the agent bucket, which an edge listener finds, as the admin: %v", err)
	}
	options := append(edge.connectOptions(), hub.asListener())
	client, err := bus.Connect([]string{hub.URL()}, append([]bus.ConnectOption{answeredRequests(t)}, options...)...)
	if err != nil {
		t.Fatalf("connect the edge listener: %v", err)
	}
	t.Cleanup(client.Close)
	entries := &bucketWriteProbe{}
	relay := relayRigOver(t, hub.rig(t, client, options, session.WithSessionBucketWrap(entries.wrap)), hub.AdminURL, relayPauseFirst, relayPauseMax, edge)
	rig := newEdgeRigServingOn(t, projects, relay)
	records := presenceWithoutBucket(rig.sessionConsumerRig, hub.js)
	records.makeBucket(t)
	kv, err := hub.js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	var lose atomic.Pointer[func()]
	entries.beforeUpdate = func(string) {
		if fn := lose.Swap(nil); fn != nil {
			(*fn)()
		}
	}
	cases := []struct {
		sessionID, what string
		elsewhere       bool
		lose            func(sessionID string) error
		written         bool
	}{
		{sessionID: "ses_presence_renewed", what: "a renewal that lands", written: true},
		{sessionID: "ses_presence_renewed_again", what: "a renewal whose first write loses and whose second lands",
			lose: func(sessionID string) error { return putStoredAgain(kv, sessionID) }, written: true},
		{sessionID: "ses_presence_elsewhere", what: "a renewal of another listener's entry", elsewhere: true},
		{sessionID: "ses_presence_deleted", what: "a renewal whose first write loses to the entry's delete",
			lose: func(sessionID string) error { return kv.Delete(sessionID) }},
	}
	register := func(sessionID, instance string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, http.MethodPost, rig.personToken(sessionID, "PRIV"), "/v1/interests/subscribe", instanceRegistration(t, sessionID, "epoch-1", instance, pub))
	}
	for _, c := range cases {
		requireStatus(t, register(c.sessionID, olderInstance), http.StatusOK, "the registration of "+c.sessionID)
		if c.elsewhere {
			rig.placeElsewhere(t, c.sessionID, "PRIV")
		}
	}
	unread := newEdgeRepositories("http://broker.example", listenerBrokerAccount(edgeAccountToken), rig.projects, newEdgeWithheldCounter(metrics.New()), logging.New("test"))
	unread.client = &http.Client{Transport: edgeBrokerTransport(func(*http.Request) (*http.Response, error) { return nil, errors.New("the broker is down") })}
	rig.deps.repositories = unread
	for _, c := range cases {
		conflicts := entries.conflicts.Load()
		if c.lose != nil {
			fn := func() {
				if err := c.lose(c.sessionID); err != nil {
					t.Errorf("write the entry of %s under its renewal: %v", c.sessionID, err)
				}
			}
			lose.Store(&fn)
		}
		requireEdgeRefusal(t, register(c.sessionID, newerInstance), http.StatusServiceUnavailable, "repositories_unknown", "the heartbeat of "+c.sessionID+" in the outage")
		if c.lose != nil && entries.conflicts.Load() != conflicts+1 {
			t.Fatalf("the plant did not take: %s lost %d writes, want one", c.what, entries.conflicts.Load()-conflicts)
		}
		records.requireHeld(t, c.sessionID, "after "+c.what, map[string]bool{olderInstance: true, newerInstance: c.written})
	}
	records.requireOutcomes(t, "after four registrations and two landed renewals", 6, 0, 0)
}

func presenceRowGrants(t *testing.T) {
	const machine = "test-machine"
	edge, err := natsgrant.Edge(machine, []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	users := []struct {
		name    string
		grant   natsgrant.Permissions
		options []bus.ConnectOption
		writes  bool
	}{
		{name: "Listener", grant: natsgrant.Listener(machine), writes: true},
		{name: "ListenerHost", grant: natsgrant.ListenerHost(machine), writes: true},
		{name: "WebhookListener", grant: natsgrant.WebhookListener(machine), writes: true},
		{name: "WebhookListenerHost", grant: natsgrant.WebhookListenerHost(machine), writes: true},
		{name: "Edge", grant: edge, options: []bus.ConnectOption{bus.WithInboxPrefix(natsgrant.EdgeInboxPrefix(machine)), bus.WithStreamMessageReads()}, writes: true},
		{name: "Host", grant: natsgrant.Host(machine)},
		{name: "Dispatch", grant: natsgrant.Dispatch(machine)},
	}
	seeds, granted := make([]string, len(users)), make([]testnats.GrantedUser, len(users))
	for i, user := range users {
		seed, public := testnats.User(t)
		seeds[i], granted[i] = seed, testnats.GrantedUser{Public: public, Grant: grantOf(user.grant)}
	}
	server := testnats.StartGranted(t, granted...)
	js, err := testnats.Connect(t, server.AdminURL).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	records := &presenceRecords{js: js, met: metrics.New()}
	records.makeBucket(t)
	writes := newPresenceWrites(records.met)
	for i, user := range users {
		t.Run(user.name, func(t *testing.T) {
			logs := &cmdtest.LockedBuffer{}
			client, err := bus.Connect([]string{server.URL()}, append([]bus.ConnectOption{
				bus.WithName(user.name), bus.WithEnvironment(testnats.SeedOnly(seeds[i])), bus.WithLogger(logging.NewWithWriter("test", io.Discard).Slog()),
			}, user.options...)...)
			if err != nil {
				t.Fatalf("connect under the grant: %v", err)
			}
			t.Cleanup(client.Close)
			create := "$JS.API.STREAM.CREATE.KV_" + native.PresenceBucket
			if err := client.Connection().Publish(create, nil); err != nil {
				t.Fatal(err)
			}
			if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			if err := client.Connection().LastError(); !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), create) {
				t.Errorf("a create of the bucket's stream drew %v, want the server's refusal", err)
			}

			limits := clocktest.New(time.Now())
			writer := &presenceWriter{client: client, clock: limits, logger: logging.NewWithWriter("test", logs), writes: writes}
			sessionID := "ses_presence_" + user.name
			put, err := native.PresenceKeySubject(sessionID, olderInstance)
			if err != nil {
				t.Fatal(err)
			}
			refused := func() bool {
				err := client.Connection().LastError()
				return errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), put)
			}
			answered := make(chan error, 1)
			go func() {
				answered <- writer.write(t.Context(), session.SessionEntry{SessionID: sessionID, MachineID: machine}, olderInstance, limits.Now().Add(400*time.Millisecond))
			}()
			testwait.Eventually(t, "the write to end or the server to refuse it", func() bool { return len(answered) == 1 || refused() })
			if !user.writes {
				limits.Advance(400 * time.Millisecond)
				if err := testwait.Receive(t, "the refused write to end at its limit", answered); err == nil || !refused() {
					t.Errorf("the write answered %v, and the connection's last error is %v; want the server's refusal of the put", err, client.Connection().LastError())
				}
				records.requireHeld(t, sessionID, "after a refused write", map[string]bool{olderInstance: false})
				return
			}
			err = testwait.Receive(t, "the write to end", answered)
			if err != nil {
				t.Fatalf("write the record: %v", err)
			}
			records.requireHeld(t, sessionID, "after the write", map[string]bool{olderInstance: true})
			writer.stopped(t.Context(), sessionID, olderInstance, time.Now())
			records.requireHeld(t, sessionID, "after the stop", map[string]bool{olderInstance: false})
			if logs.String() != "" {
				t.Errorf("the writer logged %s, want no failure", logs.String())
			}
		})
	}
}

func presenceRowUnknownKeys(t *testing.T) {
	want := native.Presence{
		SessionID: "ses_presence_later", ClientInstanceID: olderInstance, Plugin: "@example/plugin", PluginVersion: "1.2.3",
		MachineID: "test-machine", Host: "host-1", MachineLabel: "label-1", Dir: "/work", Title: "a later record", Capabilities: []string{"aside"},
		TmuxPlace: &native.TmuxPlace{Socket: "/tmp/tmux", ServerPID: "42", SessionName: "s", WindowID: "@1", WindowIndex: 1, WindowName: "w", PaneID: "%1", PaneIndex: 2, Layout: "l", Zoomed: true},
	}
	raw, err := native.EncodePresence(want)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	fields["later_key"] = map[string]any{"of": "a later release"}
	fields["tmux_place"].(map[string]any)["later_key"] = 1
	later, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := native.DecodePresence(later); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("a record with a later key decodes as %+v (%v), want %+v", got, err, want)
	}
	delete(fields, "machine_id")
	without, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := native.DecodePresence(without); err == nil {
		t.Errorf("a record with no machine_id decodes as %+v, want it refused", got)
	}
}

func presenceRowHeldHandshake(t *testing.T) {
	const sessionID = "ses_presence_reconnect"
	hub := startPresenceHub(t, grantOf(natsgrant.Listener("test-machine")))
	hold := testnats.StartHandshakeHold(t, hub.URL())
	client := relayRigClient(t, hold.URL(), hub.asListener(), bus.WithPromptReconnect())
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	rig := hub.rig(t, client, []bus.ConnectOption{hub.asListener()})
	records := presenceWithoutBucket(rig, hub.js)
	records.makeBucket(t)
	rig.post(t, "/v1/interests/subscribe", instanceRegistration(t, sessionID, "epoch-1", olderInstance))
	records.requireHeld(t, sessionID, "before the reconnect", map[string]bool{olderInstance: true})

	conn := client.Connection()
	limits := clocktest.New(time.Now())
	reached, held := make(chan struct{}), make(chan struct{})
	hang := func() {
		reached <- struct{}{}
		<-held
	}
	rig.deps.presence.clock = presenceHookClock{Clock: limits, beforePut: hang, beforeStop: hang}
	requireAnsweredAtItsLimit := func(what string, request *http.Request) {
		t.Helper()
		answered := routeAnswer(t, rig.mux.ServeHTTP, request)
		testwait.Receive(t, what+" to reach its presence call", reached)
		hold.HoldReconnect(t, conn)
		held <- struct{}{}
		ends := limits.Now().Add(400 * time.Millisecond)
		limits.AwaitArmedAt(t, "the limit of the presence call of "+what, ends)
		for _, err := range hold.AnswersWithinAttempt(t, conn, what, func() error {
			limits.Set(ends)
			if recorder := <-answered; recorder.Code != http.StatusOK {
				return fmt.Errorf("status %d, body %s; want 200", recorder.Code, recorder.Body.String())
			}
			return nil
		}) {
			if err != nil {
				t.Errorf("%s: %v", what, err)
			}
		}
		hold.Release()
		testwait.Eventually(t, "the listener's connection to come back", conn.IsConnected)
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	requireAnsweredAtItsLimit("the registration", postJSON("/v1/interests/subscribe", instanceRegistration(t, sessionID, "epoch-1", newerInstance)))
	records.requireHeld(t, sessionID, "once the connection came back", map[string]bool{olderInstance: true, newerInstance: false})
	requireAnsweredAtItsLimit("the stop", httptest.NewRequest(http.MethodDelete, "/v1/sessions/"+sessionID+"?client_instance_id="+olderInstance, nil))
	records.requireHeld(t, sessionID, "once the connection came back again", map[string]bool{olderInstance: true})
	logs := rig.harness.logs.String()
	if put, stop := len(linesIn(logs, presenceUnwrittenLine, nil)), len(linesIn(logs, presenceUnstoppedLine, nil)); put != 1 || stop != 0 {
		t.Errorf("a failed put and then a failed stop within a minute logged %d and %d warnings, want 1 and 0", put, stop)
	}
}

func TestTheListenerProgramWritesAndDeletesPresence(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	records := &presenceRecords{js: js}
	records.makeBucket(t)
	listener := startListenerProcess(t, heldRequestWaitListenerBinary(t), url, "presence-program")
	listener.WaitForOutput(t, readyLine)
	_, scrape := callListener(t, listener.port, http.MethodGet, "/metrics", "")
	for _, outcome := range []string{presenceWritten, presenceFailed, presenceUnkeyable} {
		if want := presenceWritesMetric + `{outcome="` + outcome + `"} 0`; !strings.Contains(scrape, want) {
			t.Errorf("before a registration /metrics holds no %s", want)
		}
	}
	const sessionID = "ses_presence_program"
	status, body := postRegistration(t, listenerOrigin(listener.port), http.MethodPost, instanceRegistration(t, sessionID, "epoch-1", olderInstance), bearer(listenerTestToken))
	requireAnswer(t, "the registration", status, body, http.StatusOK, sessionID)
	if record, held := records.read(t, sessionID, olderInstance); !held || record.MachineID != "presence-program" {
		t.Fatalf("at the program's 200 the record is %+v (held %t), want one of its machine", record, held)
	}
	if status, body := callListener(t, listener.port, http.MethodDelete, "/v1/sessions/"+sessionID+"?client_instance_id="+olderInstance, ""); status != http.StatusOK {
		t.Fatalf("the stop answered %d %s", status, body)
	}
	records.requireHeld(t, sessionID, "after the program's stop", map[string]bool{olderInstance: false})
}

func TestAStopThatNamesNoProcessDeletesTheOneItsDeletedEntryNames(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_presence_stop"
	for _, row := range []struct {
		name          string
		registrations []string
		before        func(t *testing.T, rig *sessionConsumerRig)
		query         string
		want          map[string]bool
	}{
		{name: "the entry names a process", registrations: []string{olderInstance, newerInstance},
			want: map[string]bool{olderInstance: true, newerInstance: false}},
		{name: "a conditional stop", registrations: []string{olderInstance, newerInstance},
			query: "if_not_registered_after=99999999999999", want: map[string]bool{olderInstance: true, newerInstance: false}},
		{name: "a conditional stop the entry's later registration refuses", registrations: []string{olderInstance},
			query: "if_not_registered_after=1", want: map[string]bool{olderInstance: true}},
		{name: "the entry names a process with no id", registrations: []string{olderInstance, ""},
			want: map[string]bool{olderInstance: true, "": false}},
		{name: "a process with no id registers again before the delete", registrations: []string{""},
			before: func(t *testing.T, rig *sessionConsumerRig) {
				var again atomic.Bool
				rig.deps.presence.clock = presenceHookClock{Clock: rig.deps.clk(), beforeStop: func() {
					if again.CompareAndSwap(false, true) {
						rig.post(t, "/v1/interests/subscribe", instanceRegistration(t, sessionID, "epoch-1", ""))
					}
				}}
				t.Cleanup(func() {
					if !again.Load() {
						t.Error("the plant did not take: the stop started no delete of a presence record")
					}
				})
			}, want: map[string]bool{"": true}},
		{name: "the entry is already gone", registrations: []string{olderInstance, ""},
			before: func(t *testing.T, rig *sessionConsumerRig) {
				if err := rig.harness.sessions.Delete(testwait.Context(t), sessionID); err != nil {
					t.Fatalf("delete the entry of %s: %v", sessionID, err)
				}
			}, want: map[string]bool{olderInstance: true, "": true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionConsumerRig(t)
			records := keepPresence(t, rig)
			for _, instance := range row.registrations {
				rig.post(t, "/v1/interests/subscribe", instanceRegistration(t, sessionID, "epoch-1", instance))
				records.requireHeld(t, sessionID, "after its registration", map[string]bool{instance: true})
			}
			if row.before != nil {
				row.before(t, rig)
			}
			stopSession(t, rig.mux, sessionID, row.query)
			records.requireHeld(t, sessionID, "after the stop", row.want)
			if lines := linesIn(rig.harness.logs.String(), presenceUnstoppedLine, nil); len(lines) != 0 {
				t.Errorf("the stop logged %v, want no failure", lines)
			}
		})
	}
}

func TestAFailedPresenceDeleteChangesNoStopsAnswer(t *testing.T) {
	t.Parallel()
	requireStopped := func(t *testing.T, answer *httptest.ResponseRecorder) {
		t.Helper()
		if deleted := stopAnswer(t, answer).Deleted; answer.Code != http.StatusOK || deleted == nil || !*deleted {
			t.Errorf("the stop whose presence delete failed answered %d, deleted %v, want 200 and true", answer.Code, deleted)
		}
	}
	unstopped := func(rig *sessionConsumerRig) int {
		return len(linesIn(rig.harness.logs.String(), presenceUnstoppedLine, map[string]any{"level": "WARN", "client_instance_id": olderInstance}))
	}
	t.Run("no bucket", func(t *testing.T) {
		t.Parallel()
		const sessionID = "ses_presence_no_bucket"
		rig := newSessionConsumerRig(t)
		presenceWithoutBucket(rig, rig.harness.client.JS())
		rig.post(t, "/v1/interests/subscribe", instanceRegistration(t, sessionID, "epoch-1", olderInstance))
		rig.deps.presence.warnedAt = time.Time{}
		requireStopped(t, stopSession(t, rig.mux, sessionID, "client_instance_id="+olderInstance))
		if got := unstopped(rig); got != 0 {
			t.Errorf("a stop with no bucket logged %d warnings, want none: it left no record", got)
		}
	})
	t.Run("no right to read", func(t *testing.T) {
		t.Parallel()
		grant := grantOf(natsgrant.Listener("test-machine"))
		grant.Publish.Allow = slices.DeleteFunc(grant.Publish.Allow, func(subject string) bool {
			return slices.Contains(natsgrant.KVRead(native.PresenceBucket), subject)
		})
		hub := startPresenceHub(t, grant)
		rig := hub.rig(t, relayRigClient(t, hub.URL(), hub.asListener()), []bus.ConnectOption{hub.asListener()})
		routes := clocktest.New(time.Now())
		rig.deps.clock = routes
		records := presenceWithoutBucket(rig, hub.js)
		records.makeBucket(t)
		stop := func(sessionID string) {
			t.Helper()
			rig.post(t, "/v1/interests/subscribe", instanceRegistration(t, sessionID, "epoch-1", olderInstance))
			ends := routes.Now().Add(400 * time.Millisecond)
			answered := routeAnswer(t, rig.mux.ServeHTTP, httptest.NewRequest(http.MethodDelete, "/v1/sessions/"+sessionID+"?client_instance_id="+olderInstance, nil))
			routes.AwaitArmedAt(t, "the limit of the stop's presence calls", ends)
			routes.Set(ends)
			requireStopped(t, testwait.Receive(t, "the stop of "+sessionID+" to be answered", answered))
		}
		for _, sessionID := range []string{"ses_presence_unread_1", "ses_presence_unread_2", "ses_presence_unread_3"} {
			stop(sessionID)
		}
		if got := unstopped(rig); got != 1 {
			t.Errorf("three failed stops within a minute logged %d warnings, want one", got)
		}
		routes.Advance(time.Minute)
		stop("ses_presence_unread_4")
		if got := unstopped(rig); got != 2 {
			t.Errorf("a failed stop a minute on brought the warnings to %d, want two", got)
		}
		records.requireOutcomes(t, "after four registrations", 4, 0, 0)
		if ends := linesIn(rig.harness.logs.String(), presenceWritesLine, nil); len(ends) != 0 {
			t.Errorf("records written after a stop's warning logged %v, want no line: no put failed", ends)
		}
	})
}

func TestAPresencePutThatIsNotSentIsCounted(t *testing.T) {
	t.Parallel()
	longest := strings.Repeat("i", native.PresenceClientInstanceIDMaxBytes)
	for _, row := range []struct {
		name, instance    string
		late              time.Duration
		failed, unkeyable int64
		warnings          int
	}{
		{name: "no time left", instance: longest, late: 1250 * time.Millisecond, failed: 1, warnings: 1},
		{name: "an id that fits no key", instance: longest + "i", unkeyable: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionConsumerRig(t)
			records := keepPresence(t, rig)
			now := clocktest.New(rig.deps.clk().Now())
			rig.deps.presence.clock = now
			sent, err := rig.harness.client.Connection().SubscribeSync(presenceSubjects + ">")
			if err != nil {
				t.Fatal(err)
			}
			rig.deps.presence.registered(t.Context(), session.SessionEntry{SessionID: "ses_presence_unsent", MachineID: "test-machine", ClientInstanceID: row.instance}, now.Now().Add(-row.late))
			if err := rig.harness.client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			if n, _, err := sent.Pending(); err != nil || n != 0 {
				t.Errorf("the listener sent %d puts (%v), want none", n, err)
			}
			records.requireOutcomes(t, "after the put", 0, row.failed, row.unkeyable)
			if lines := linesIn(rig.harness.logs.String(), presenceUnwrittenLine, nil); len(lines) != row.warnings {
				t.Errorf("the listener logged %d warnings, want %d: %s", len(lines), row.warnings, fmt.Sprint(lines))
			}
		})
	}
}
