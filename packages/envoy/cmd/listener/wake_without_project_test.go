package main

// A wake of no known project: stored on the shared wake subject alone, and counted on
// envoy_listener_wakes_without_project_total under its kind and the cause the listener knows no
// project for it (wakeProject), each series of which reads 0 from the listener's start.

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// noProjectMetric is the counter's name, spelled out rather than read from the listener, so a
// listener that names it another way fails the rows.
const noProjectMetric = "envoy_listener_wakes_without_project_total"

// noProjectSeries is each series of the counter a wake can be counted under, by kind and cause,
// spelled out as noProjectMetric is.
var noProjectSeries = [][2]string{
	{"role_message", "not_a_legion_role"},
	{"agent_message", "no_entry"},
	{"agent_message", "unread"},
	{"followed_topic", "no_entry"},
	{"followed_topic", "unread"},
}

var noProjectSample = regexp.MustCompile(`(?m)^` + noProjectMetric + `\{kind="([^"]*)",cause="([^"]*)"\} (\d+)$`)

// noProjectCounts is each series of the counter that met's /metrics shows, by kind and cause.
func noProjectCounts(t *testing.T, met *metrics.Registry) map[[2]string]int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	counts := map[[2]string]int64{}
	for _, match := range noProjectSample.FindAllStringSubmatch(recorder.Body.String(), -1) {
		value, err := strconv.ParseInt(match[3], 10, 64)
		if err != nil {
			t.Fatalf("read the sample %q: %v", match[0], err)
		}
		counts[[2]string{match[1], match[2]}] = value
	}
	return counts
}

// TestEachSeriesOfTheNoProjectCounterReadsZeroFromTheStart reads the counter as the listener's
// start registers it (newWakesWithoutProjectCounter, which main.go calls once, as the source walk
// reads it): before any wake, /metrics shows each of its series at 0, so a reader of a rise reads
// each from the start, not from its first wake.
func TestEachSeriesOfTheNoProjectCounterReadsZeroFromTheStart(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	newWakesWithoutProjectCounter(met)
	counts := noProjectCounts(t, met)
	for _, series := range noProjectSeries {
		if value, shown := counts[series]; !shown || value != 0 {
			t.Errorf("before any wake, /metrics shows %s{kind=%q,cause=%q} as %d (shown: %t), want 0", noProjectMetric, series[0], series[1], value, shown)
		}
	}
	if len(counts) != len(noProjectSeries) {
		t.Errorf("/metrics shows the series %v, want those of %v alone", counts, noProjectSeries)
	}
	var started []string
	for _, call := range callsTo(listenerSources(t), "newWakesWithoutProjectCounter") {
		started = append(started, call.file+" "+declaredName(call.in))
	}
	if len(started) != 1 || started[0] != "main.go main" {
		t.Errorf("the counter is registered by %v, want once, by main.go's main", started)
	}
}

// noProjectRig is a wakeCopiesRig whose routes and delivery paths count on one counter of a
// registry of its own, as main.go wires them (listenerDeps.wakesWithoutProject,
// listenerDeliveryHandlerConfig.wakesWithoutProject).
type noProjectRig struct {
	*wakeCopiesRig
	met *metrics.Registry
}

func newNoProjectRig(t *testing.T) *noProjectRig {
	t.Helper()
	rig := newWakeCopiesRig(t)
	met := metrics.New()
	counter := newWakesWithoutProjectCounter(met)
	rig.deps.wakesWithoutProject = counter
	rig.deps.delivery.wakesWithoutProject = counter
	return &noProjectRig{wakeCopiesRig: rig, met: met}
}

// requireCountedOnce fails the test unless, from before to now, the series of kind and cause rose
// by one and no other series moved.
func (rig *noProjectRig) requireCountedOnce(t *testing.T, what string, before map[[2]string]int64, kind, cause string) {
	t.Helper()
	after := noProjectCounts(t, rig.met)
	want := maps.Clone(before)
	want[[2]string{kind, cause}]++
	if !maps.Equal(after, want) {
		t.Errorf("%s: the counter reads %v, want %v: one more %s under %s", what, after, want, kind, cause)
	}
}

// withRegistry has the rig's hand-off, and so every wake of the rig that reads a session's
// registry entry, read agents until the row ends.
func (rig *noProjectRig) withRegistry(t *testing.T, agents *legionAgentRegistry) {
	t.Helper()
	original := rig.deps.handoff.agents
	rig.deps.handoff.agents = agents
	t.Cleanup(func() { rig.deps.handoff.agents = original })
}

// registryOn is the rig's Legion agent registry as a store opened on conn, a connection of the
// test's own to the rig's account, its reads waiting to the shared give-up.
func (rig *noProjectRig) registryOn(t *testing.T, conn *natsgo.Conn) *legionAgentRegistry {
	t.Helper()
	agents, err := legionagents.Open(t.Context(), conn, legionagents.WithReplicas(1),
		legionagents.WithOpenWait(untilGiveUp(t)), legionagents.WithReadWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	return newLegionAgentRegistry(agents)
}

// followedRaise stores a message on a topic follower follows, with a stopped row, and hands it to
// the durable of cfg on a goroutine of its own, and answers when that delivery ends.
func (rig *noProjectRig) followedRaise(t *testing.T, cfg listenerDeliveryHandlerConfig, follower string) <-chan struct{} {
	t.Helper()
	topic := "notifications.team.no-project-" + strings.ToLower(id.New())
	putWakeFollower(t, rig.harness, follower, topic, true)
	seq := rig.store(t, listenerTestEnvelope(topic, "no-project-"+topic))
	handler := durableTestHandler(t, cfg)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		handFollowedMessage(t, rig.harness.client, handler, seq)
	}()
	return ended
}

// TestAWakeOfNoKnownProjectGoesOnTheSharedSubjectAlone has one row for each cause the listener
// knows no project for a wake (list 4): a role that is no Legion role token (not_a_legion_role); an
// agent wake and a followed-topic wake of a session the registry holds no entry for (no_entry); and
// a read of the entry that ran past legionRegistryReadBound, one the registry answered with an
// error, a registry that is not open, and an entry that does not decode (unread). Each wake is on
// the shared wake subject alone, on no project's, and its kind's series under its cause rises by
// one, every other series standing. The first row reads every series at 0 before the first wake.
func TestAWakeOfNoKnownProjectGoesOnTheSharedSubjectAlone(t *testing.T) {
	t.Parallel()
	rig := newNoProjectRig(t)
	client := rig.harness.client
	// The rows run one after the other: each reads the counter's move since the row before.
	t.Run("every series reads 0 before the first wake", func(t *testing.T) {
		counts := noProjectCounts(t, rig.met)
		for _, series := range noProjectSeries {
			if value, shown := counts[series]; !shown || value != 0 {
				t.Errorf("before any wake the counter shows %v of %v, want 0", value, series)
			}
		}
	})

	t.Run("not_a_legion_role: a role publish to a role that is no Legion role token", func(t *testing.T) {
		before := noProjectCounts(t, rig.met)
		role := "no-project-lead-" + id.New()
		if status, body := rig.publishToRole(t, role); status != http.StatusNotFound {
			t.Fatalf("the publish to %s, which no session holds: status %d, body %s; want 404", role, status, body)
		}
		awaitNoWakeInFlight(t, rig.deps.wakes)
		requireSharedWakeAlone(t, "the role wake of "+role, storedWakeCopies(t, client, wakeKindRole, role))
		rig.requireCountedOnce(t, "the role wake of "+role, before, "role_message", "not_a_legion_role")
	})

	t.Run("no_entry: a send to a stopped session the registry holds no entry for", func(t *testing.T) {
		before := noProjectCounts(t, rig.met)
		target := "ses_no_project_unlisted_" + id.New()
		rig.recorded(t, target, nil)
		rig.sendFrom(t, "ses_no_project_sender", target, nil).requireStatus(t, "the send to the stopped session", http.StatusOK)
		awaitNoWakeInFlight(t, rig.deps.wakes)
		requireSharedWakeAlone(t, "the agent wake of "+target, storedWakeCopies(t, client, wakeKindAgent, target))
		rig.requireCountedOnce(t, "the agent wake of "+target, before, "agent_message", "no_entry")
	})

	t.Run("no_entry: a message on a topic a stopped session the registry holds no entry for follows", func(t *testing.T) {
		before := noProjectCounts(t, rig.met)
		follower := "ses_no_project_unlisted_follower_" + id.New()
		testwait.Receive(t, "the delivery to end", rig.followedRaise(t, rig.cfg(), follower))
		requireSharedWakeAlone(t, "the followed-topic wake of "+follower, storedWakeCopies(t, client, wakeKindFollowed, follower))
		rig.requireCountedOnce(t, "the followed-topic wake of "+follower, before, "followed_topic", "no_entry")
	})

	t.Run("unread: a read of the entry that runs past its bound", func(t *testing.T) {
		before := noProjectCounts(t, rig.met)
		follower := "ses_no_project_unanswered_" + id.New()
		rig.agentOf(t, follower, wakeRowProject)
		// The registry the wake reads goes through a proxy that holds every answer of the server,
		// so its read of the entry is sent and never answered; the read's bound, on the row's own
		// clock, is what ends it.
		proxy := testnats.StartProxy(t, rig.url)
		rig.withRegistry(t, rig.registryOn(t, testnats.Connect(t, proxy.URL())))
		proxy.FreezeServerReplies()
		t.Cleanup(proxy.Restore)
		cfg := rig.cfg()
		readClock := clocktest.New(time.Unix(0, 0))
		cfg.clock = readClock
		ended := rig.followedRaise(t, cfg, follower)
		bound := readClock.Now().Add(legionRegistryReadBound())
		readClock.AwaitArmedAt(t, "the bound of the read of "+follower+"'s entry", bound)
		if copies := storedWakeCopies(t, client, wakeKindFollowed, follower); len(copies) != 0 {
			t.Fatalf("the wake was stored as %v before the read of its project ended", copies)
		}
		readClock.Set(bound)
		testwait.Receive(t, "the delivery to end", ended)
		requireSharedWakeAlone(t, "the followed-topic wake of "+follower, storedWakeCopies(t, client, wakeKindFollowed, follower))
		rig.requireCountedOnce(t, "the followed-topic wake of "+follower, before, "followed_topic", "unread")
	})

	t.Run("unread: a read the registry answers with an error", func(t *testing.T) {
		before := noProjectCounts(t, rig.met)
		target := "ses_no_project_refused_" + id.New()
		rig.agentOf(t, target, wakeRowProject)
		// The registry is a store on a connection the row closes, so every read of it fails at
		// once; the hand-off reads the entry so, and the wake takes that read.
		conn := testnats.Connect(t, rig.url)
		rig.withRegistry(t, rig.registryOn(t, conn))
		conn.Close()
		item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), "no-project-"+target)
		handFollowedMessage(t, client, durableTestHandler(t, rig.cfg()), rig.store(t, item))
		requireSharedWakeAlone(t, "the agent wake of "+target, storedWakeCopies(t, client, wakeKindAgent, target))
		rig.requireCountedOnce(t, "the agent wake of "+target, before, "agent_message", "unread")
	})

	t.Run("unread: a registry that is not open", func(t *testing.T) {
		before := noProjectCounts(t, rig.met)
		target := "ses_no_project_closed_registry_" + id.New()
		closed := &legionAgentRegistry{}
		closed.state.Store(&legionAgentState{unavailable: "the row opened no bucket"})
		rig.withRegistry(t, closed)
		rig.recorded(t, target, nil)
		rig.sendFrom(t, "ses_no_project_sender", target, nil).requireStatus(t, "the send to the stopped session", http.StatusOK)
		awaitNoWakeInFlight(t, rig.deps.wakes)
		requireSharedWakeAlone(t, "the agent wake of "+target, storedWakeCopies(t, client, wakeKindAgent, target))
		rig.requireCountedOnce(t, "the agent wake of "+target, before, "agent_message", "unread")
	})

	t.Run("unread: an entry that does not decode", func(t *testing.T) {
		before := noProjectCounts(t, rig.met)
		follower := "ses_no_project_malformed_" + id.New()
		bucket, err := client.JS().KeyValue(bus.LegionAgentBucket)
		if err != nil {
			t.Fatalf("open the legion agent bucket: %v", err)
		}
		if _, err := bucket.Put("session."+follower, []byte(`{"session_id":`)); err != nil {
			t.Fatalf("write %s's entry that does not decode: %v", follower, err)
		}
		testwait.Receive(t, "the delivery to end", rig.followedRaise(t, rig.cfg(), follower))
		requireSharedWakeAlone(t, "the followed-topic wake of "+follower, storedWakeCopies(t, client, wakeKindFollowed, follower))
		rig.requireCountedOnce(t, "the followed-topic wake of "+follower, before, "followed_topic", "unread")
	})
}

// TestAWakesRegistryReadDoesNotDelayTheSendsAnswer: a send to a stopped session raises its agent
// wake with no read of the session's registry entry made by the hand-off (the send opts out of
// it), so the wake reads the entry itself, off the route's answer (reportAgentWake). With that
// read held unanswered, the send is answered 200 with the read's bound armed and the wake's clock
// not moved, as the route answers with the read answered; the wake follows once the bound ends, on
// the shared subject alone, counted unread.
func TestAWakesRegistryReadDoesNotDelayTheSendsAnswer(t *testing.T) {
	t.Parallel()
	rig := newNoProjectRig(t)
	client := rig.harness.client
	target := "ses_no_project_answered_" + id.New()
	rig.agentOf(t, target, wakeRowProject)
	rig.recorded(t, target, nil)
	proxy := testnats.StartProxy(t, rig.url)
	rig.withRegistry(t, rig.registryOn(t, testnats.Connect(t, proxy.URL())))
	reporter := newRigWakeReporter(t, rig.url)
	reportClock := clocktest.New(time.Unix(0, 0))
	reporter.clock = reportClock
	rig.deps.wakes = reporter
	// First read the route's answer with the registry answering, using the same stopped-session
	// records, request fields and unmoved fake clock as the unanswered row below.
	controlTarget := target + "_control"
	rig.agentOf(t, controlTarget, wakeRowProject)
	rig.recorded(t, controlTarget, nil)
	control := rig.sendFrom(t, "ses_no_project_sender", controlTarget, map[string]any{"handoff": false})
	control.requireStatus(t, "the send with the registry answering", http.StatusOK)
	awaitNoWakeInFlight(t, reporter)
	controlAt := reportClock.Now()
	proxy.FreezeServerReplies()
	t.Cleanup(proxy.Restore)
	before := noProjectCounts(t, rig.met)

	// The send is served on a goroutine of its own, and the row waits for its answer and for the
	// wake's read of the entry to be armed, with the wake's clock never moved: a route that made the
	// read before its answer answers only once that clock moves past the read's bound, which this
	// wait never does, so it fails by its name.
	pending := rig.start(rig.sendRequestFrom(t, "ses_no_project_sender", target, map[string]any{"handoff": false}))
	bound := reportClock.Now().Add(legionRegistryReadBound())
	var answered *httptest.ResponseRecorder
	testwait.Until(t, "the send to be answered with the wake's read of the entry armed and no wake stored", func() (string, bool) {
		if answered == nil {
			select {
			case answered = <-pending.answered:
			default:
			}
		}
		if copies := storedWakeCopies(t, client, wakeKindAgent, target); len(copies) != 0 {
			t.Fatalf("the wake was stored as %v with no read of its project waiting on its bound", copies)
		}
		armed := reportClock.Armed()
		return fmt.Sprintf("answered %t, armed %v", answered != nil, armed), answered != nil && slices.ContainsFunc(armed, bound.Equal)
	})
	if answered.Code != control.status {
		t.Fatalf("the send with the registry unanswered answered %d %s, want the answered registry's %d", answered.Code, answered.Body.String(), control.status)
	}
	if moved := reportClock.Now(); !moved.Equal(controlAt) {
		t.Fatalf("the wake's clock reads %s once the send is answered, want the answered registry's %s", moved, controlAt)
	}
	if copies := storedWakeCopies(t, client, wakeKindAgent, target); len(copies) != 0 {
		t.Fatalf("the wake was stored as %v with no read of its project waiting on its bound", copies)
	}
	if len(reporter.slots) != 1 {
		t.Fatalf("%d wake reports are in flight, want the one whose read waits", len(reporter.slots))
	}
	reportClock.Set(bound)
	awaitNoWakeInFlight(t, reporter)
	requireSharedWakeAlone(t, "the agent wake of "+target, storedWakeCopies(t, client, wakeKindAgent, target))
	rig.requireCountedOnce(t, "the agent wake of "+target, before, "agent_message", "unread")
}

// TestTheWakeCopiesPublishUnderTheListenersAndDispatchsGrants stores a wake's two copies as a user
// of each grant a listener runs under: the listener's own (natsgrant.Listener) and Dispatch's user,
// whose listener runs beside it (natsgrant.Dispatch), each rendered as a hub renders its static user
// (grantPermissions). Neither grant refuses either copy, and each answers the read of the held
// shared copy a second store of the same report makes (a STREAM.MSG.GET of the sequence its
// duplicate answer names), so the second store stores no second copy.
func TestTheWakeCopiesPublishUnderTheListenersAndDispatchsGrants(t *testing.T) {
	t.Parallel()
	const machine = "test-machine"
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [\n    { user: listener, password: listener, permissions: %s },\n    { user: dispatch, password: dispatch, permissions: %s }\n  ]\n}\n",
		grantPermissions(natsgrant.Listener(machine)), grantPermissions(natsgrant.Dispatch(machine)))
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	for _, user := range []string{"listener", "dispatch"} {
		t.Run(user, func(t *testing.T) {
			client, err := bus.ConnectOwningStream([]string{asUser(t, uri, user)}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
				bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
			if err != nil {
				t.Fatalf("connect as the %s user: %v", user, err)
			}
			t.Cleanup(client.Close)
			role := "legion-acme-acme-1-" + user
			key := sweptRoleWakeID(role, time.Now())
			report := wakeReport{Kind: wakeKindRole, Role: role, At: time.Now().UnixMilli()}
			for store := 1; store <= 2; store++ {
				if err := storeKeyedWake(context.Background(), heldToTheGiveUp(t), client, logging.New("test"), report, key, roleWakeProject(role)); err != nil {
					t.Fatalf("store %d of the wake as the %s user: %v", store, user, err)
				}
			}
			requireOneWakeOnEachSubject(t, "the wake stored as the "+user+" user", storedWakeCopies(t, client, wakeKindRole, role),
				wakeRaised{kind: wakeKindRole, name: role, key: key}, wakeRowProjectSubject)
		})
	}
}
