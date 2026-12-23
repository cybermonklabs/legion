package main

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

const noProjectMetric = "envoy_listener_wakes_without_project_total"

var noProjectSeries = [][2]string{
	{"role_message", "not_a_legion_role"},
	{"agent_message", "no_entry"},
	{"agent_message", "unread"},
	{"followed_topic", "no_entry"},
	{"followed_topic", "unread"},
}

var noProjectSample = regexp.MustCompile(`(?m)^` + noProjectMetric + `\{kind="([^"]*)",cause="([^"]*)"\} (\d+)$`)

func noProjectCounts(t *testing.T, met *metrics.Registry) map[[2]string]int64 {
	t.Helper()
	counts := map[[2]string]int64{}
	for _, match := range noProjectSample.FindAllStringSubmatch(registryBody(t, met), -1) {
		value, err := strconv.ParseInt(match[3], 10, 64)
		if err != nil {
			t.Fatalf("read the sample %q: %v", match[0], err)
		}
		counts[[2]string{match[1], match[2]}] = value
	}
	return counts
}

// TestEachSeriesOfTheNoProjectCounterReadsZeroFromTheStart reads /metrics before any wake:
// every series is visible at 0, so a reader sees it from the start, not from its first wake.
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
}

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

func (rig *noProjectRig) requireCountedOnce(t *testing.T, what string, before map[[2]string]int64, kind, cause string) {
	t.Helper()
	after := noProjectCounts(t, rig.met)
	want := maps.Clone(before)
	want[[2]string{kind, cause}]++
	if !maps.Equal(after, want) {
		t.Errorf("%s: the counter reads %v, want %v: one more %s under %s", what, after, want, kind, cause)
	}
}

func (rig *noProjectRig) withRegistry(t *testing.T, agents *legionAgentRegistry) {
	t.Helper()
	original := rig.deps.handoff.agents
	rig.deps.handoff.agents = agents
	t.Cleanup(func() { rig.deps.handoff.agents = original })
}

func (rig *noProjectRig) registryOn(t *testing.T, conn *natsgo.Conn) *legionAgentRegistry {
	t.Helper()
	agents, err := legionagents.Open(t.Context(), conn, legionagents.WithReplicas(1),
		legionagents.WithOpenWait(untilGiveUp(t)), legionagents.WithReadWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	return newLegionAgentRegistry(agents)
}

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
// knows no project for a wake (noProjectSeries): a role that is no Legion role token
// (not_a_legion_role); an agent wake and a followed-topic wake of a session the registry holds no
// entry for (no_entry); and a read of the entry that ran past legionRegistryReadBound, one the
// registry answered with an error, a registry that is not open, and an entry that does not decode
// (unread). Each wake is on the shared wake subject alone, on no project's, and its kind's series
// under its cause rises by one, every other series standing.
func TestAWakeOfNoKnownProjectGoesOnTheSharedSubjectAlone(t *testing.T) {
	t.Parallel()
	rig := newNoProjectRig(t)
	client := rig.harness.client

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
