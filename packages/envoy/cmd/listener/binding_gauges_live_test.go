package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// gaugeSession is one session a binding gauge process test registers through a listener, with the
// plugin and version it names and the roles it claims.
type gaugeSession struct {
	id, plugin, version string
	roles               []string
}

// gaugeSessions are the sessions both process tests register: two of one plugin version and one of
// another, holding three roles between them.
func gaugeSessions(prefix string) []gaugeSession {
	return []gaugeSession{
		{id: prefix + "_a", plugin: "@sjawhar/pi-envoy", version: "11.0.0", roles: []string{prefix + "-role-one"}},
		{id: prefix + "_b", plugin: "@sjawhar/pi-envoy", version: "11.0.0"},
		{id: prefix + "_c", plugin: "@sjawhar/claude-envoy", version: "2.1.0", roles: []string{prefix + "-role-two", prefix + "-role-three"}},
	}
}

// gaugeLive is what a listener holding the binding serves of gaugeSessions.
var gaugeLive = map[string]float64{
	liveSeries("@sjawhar/pi-envoy", "11.0.0"):    2,
	liveSeries("@sjawhar/claude-envoy", "2.1.0"): 1,
}

// registerGaugeSessions registers each session through the listener on port, in consumer delivery,
// naming its plugin and version, and claims its roles there.
func registerGaugeSessions(t *testing.T, port int, sessions []gaugeSession) {
	t.Helper()
	for _, s := range sessions {
		body, err := json.Marshal(map[string]any{
			"session_id": s.id, "self_subscribed": true, "topics": []string{},
			"plugin": s.plugin, "plugin_version": s.version,
			"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
		})
		if err != nil {
			t.Fatal(err)
		}
		postListener(t, port, "/v1/interests/subscribe", string(body))
		for _, role := range s.roles {
			postListener(t, port, "/v1/roles/set", `{"session_id":"`+s.id+`","role":"`+role+`"}`)
		}
	}
}

// gaugeSamples is what a /metrics body serves of envoy_live_sessions, by sample, and
// envoy_roles_held, with whether it serves the latter.
func gaugeSamples(body string) (live map[string]float64, roles float64, rolesServed bool) {
	live = map[string]float64{}
	for line := range strings.Lines(body) {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || strings.HasPrefix(key, "#") {
			continue
		}
		var parsed float64
		if _, err := fmt.Sscan(value, &parsed); err != nil {
			continue
		}
		switch {
		case strings.HasPrefix(key, "envoy_live_sessions{"):
			live[key] = parsed
		case key == "envoy_roles_held":
			roles, rolesServed = parsed, true
		}
	}
	return live, roles, rolesServed
}

// servesGauges reports whether body serves exactly gaugeLive and roles roles held, and says what it
// serves.
func servesGauges(body string, roles float64) (string, bool) {
	live, held, served := gaugeSamples(body)
	report := fmt.Sprintf("live %v, roles %v (served %t)", live, held, served)
	if !served || held != roles || len(live) != len(gaugeLive) {
		return report, false
	}
	for series, want := range gaugeLive {
		if live[series] != want {
			return report, false
		}
	}
	return report, true
}

// requireNoGauges fails the test when body serves any sample of either series.
func requireNoGauges(t *testing.T, body, what string) {
	t.Helper()
	if live, roles, served := gaugeSamples(body); len(live) != 0 || served {
		t.Fatalf("%s: served live %v and roles %v, want no sample of either", what, live, roles)
	}
}

// D15 G1: two processes of one machine id share its durable binding, and only the one that holds it
// reports the machine's live sessions and roles. A2 starts while A holds the binding, and its own
// copy of the sessions holds every session A registered; it reports none of them until A stops and
// A2 holds the binding, and then reports A's counts.
func TestTwoProcessesOfOneMachineReportItsSessionsOnce(t *testing.T) {
	t.Parallel()
	const machine = "census-two-processes"
	uri := testnats.URL(t)
	binary := promptListenerBinary(t)
	a := startListenerProcess(t, binary, uri, machine, "ENVOY_INSTANCE_ID=census-a")
	a.waitHealthy(t)
	sessions := gaugeSessions("ses_g_one")
	registerGaugeSessions(t, a.port, sessions)
	a2 := startListenerProcess(t, binary, uri, machine, "ENVOY_INSTANCE_ID=census-a2")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("A:\n%s\nA2:\n%s", a.Output.String(), a2.Output.String())
		}
	})
	a2.WaitForOutput(t, "subscribe failed, retrying")
	waitBindingFact(t, "A to serve the machine's sessions and roles", func() (string, bool) {
		return servesGauges(processMetrics(a.port)(t), 3)
	})
	// A2 has every session in its own copy, so a report by machine id alone would serve them.
	waitBindingFact(t, "A2's copy to hold the machine's three sessions", func() (string, bool) {
		value, served := bodySeriesValue(processMetrics(a2.port)(t), "envoy_active_sessions")
		return fmt.Sprintf("%v (served %t)", value, served), served && value == float64(len(sessions))
	})
	requireNoGauges(t, processMetrics(a2.port)(t), "A2 while A holds the binding")
	if report, ok := servesGauges(processMetrics(a.port)(t), 3); !ok {
		t.Fatalf("A while it holds the binding: %s, want live %v and 3 roles", report, gaugeLive)
	}

	a.Terminate(t)
	a.WaitExit(t, "SIGTERM")
	waitBindingFact(t, "A2 to relay once it holds the binding", func() (string, bool) {
		lines := linesIn(a2.Output.String(), "session relays follow the durable binding", map[string]any{"relaying": true})
		return fmt.Sprintf("%d relaying lines", len(lines)), len(lines) == 1
	})
	waitBindingFact(t, "A2 to serve the machine's sessions and roles", func() (string, bool) {
		return servesGauges(processMetrics(a2.port)(t), 3)
	})
}

// gaugeHeldPump releases CONSUMER.INFO replies during setup. Its returned stop joins the pump
// before a test starts a read that must be held, preventing a late release from passing that read.
func gaugeHeldPump(t *testing.T, relay *testnats.ReplyHoldRelay) func() {
	t.Helper()
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				_ = relay.Release()
			}
		}
	}()
	finish := sync.OnceFunc(func() { close(stop); <-stopped })
	t.Cleanup(func() { finish(); relay.Drop() })
	return finish
}

// D15 G2: an old process's contribution expires at the bound while its confirming reads fail. A's
// CONSUMER.INFO answers are held at a reply hold relay, its durable is recreated and A2 binds it.
// A's metric clock moves to 45 s after its last positive evidence, a probe A runs through the
// observation build fails its raw read and returns nil, and at 90 s A's contribution is gone though
// A still holds its delivery-owned state; A2 serves the contribution, and a role message A2 is sent
// reaches its holder through A2's relay.
func TestAnOldBindingContributionExpiresWhileItsConfirmingReadsFail(t *testing.T) {
	t.Parallel()
	const machine = "census-old-binding"
	uri := testnats.URL(t)
	durable := bus.ListenerDurable(machine)
	relay := testnats.StartReplyHoldRelay(t, uri, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+durable)
	pass := gaugeHeldPump(t, relay)
	a := listenertest.Start(t, listenertest.Options{Binary: moveListenerBinary(t), NATSURL: relay.URL(), MachineID: machine, Token: listenerTestToken, Observe: true, Env: []string{"ENVOY_INSTANCE_ID=census-old-a"}})
	a.WaitForOutput(t, readyLine)
	control := a.Control
	sessions := gaugeSessions("ses_g_two")
	holder := sessions[0]
	// A's relay of the role holder never pulls, so the role message below is delivered by A2's
	// relay alone.
	control.Arm(t, barrierRelayBeforePull, listenertest.Selector{SessionID: holder.id})
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), holder.id, listenertest.Done)
	registerGaugeSessions(t, a.Port, sessions)
	waitBindingFact(t, "A to serve the machine's sessions and roles", func() (string, bool) {
		return servesGauges(processMetrics(a.Port)(t), 3)
	})
	a2 := startListenerProcess(t, promptListenerBinary(t), uri, machine, "ENVOY_INSTANCE_ID=census-old-a2")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("A:\n%s\nA2:\n%s", a.Output.String(), a2.Output.String())
		}
	})
	a2.WaitForOutput(t, "subscribe failed, retrying")

	// Every CONSUMER.INFO answer to A is held from here, so A's last positive evidence is stamped at
	// its metric clock's present, which nothing but this test moves.
	pass()
	_ = relay.Release()
	last := control.MetricClock(t).Now
	publisher := connectPublisher(t, uri)
	recreateListenerDurable(t, publisher, durable)
	a2.WaitForOutput(t, "durable bound")
	waitBindingFact(t, "A2 to relay once it holds the binding", func() (string, bool) {
		lines := linesIn(a2.Output.String(), "session relays follow the durable binding", map[string]any{"relaying": true})
		return fmt.Sprintf("%d relaying lines", len(lines)), len(lines) == 1
	})

	// Halfway to the bound, a normal durable probe's raw read fails and the probe returns nil.
	if now := control.AdvanceMetricClock(t, 45*time.Second).Now; !now.Equal(last.Add(45 * time.Second)) {
		t.Fatalf("A's metric clock reads %s, want %s", now, last.Add(45*time.Second))
	}
	seq := control.Seq(t)
	control.ProbeBinding(t)
	probeWait, cancelProbeWait := context.WithTimeout(testwait.Context(t), 20*time.Second)
	defer cancelProbeWait()
	returned, found := control.AwaitWithin(t, probeWait, seq, "the triggered probe to return", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventBindingProbeReturned
	})
	if !found {
		t.Fatal("the production binding probe did not report its completed return")
	}
	if returned.Binding == nil || returned.Binding.Error != "" {
		t.Fatalf("the triggered probe returned %+v, want nil: an unclassified read error is no probe failure", returned.Binding)
	}
	var failed, positive int
	for _, event := range control.Events(t, seq) {
		if event.Seq > returned.Seq || event.Kind != listenertest.EventBindingReadSettled || event.Binding == nil {
			continue
		}
		switch event.Binding.Result {
		case listenertest.BindingReadFailed:
			failed++
		case listenertest.BindingReadPositive:
			positive++
		}
	}
	if failed == 0 || positive != 0 {
		t.Fatalf("the triggered probe's reads settled %d failed and %d positive, want a failed raw read and no positive one", failed, positive)
	}
	if report, ok := servesGauges(processMetrics(a.Port)(t), 3); !ok {
		t.Fatalf("A 45 s after its last positive evidence: %s, want its contribution still served", report)
	}
	// At the bound A's contribution is gone, and A still holds its delivery-owned state.
	control.AdvanceMetricClock(t, 45*time.Second)
	requireNoGauges(t, processMetrics(a.Port)(t), "A 90 s after its last positive evidence, its confirming read failed")
	if lines := linesIn(a.Output.String(), "session relays follow the durable binding", nil); len(lines) != 1 || lines[0]["relaying"] != true {
		t.Fatalf("A's relays followed the binding as %v, want the one relaying=true of its bind and no loss", lines)
	}
	waitBindingFact(t, "A2 to serve the machine's sessions and roles", func() (string, bool) {
		return servesGauges(processMetrics(a2.port)(t), 3)
	})

	// A role message sent through A2 reaches its holder through A2's relay.
	const text = "census G2 role delivery"
	postListener(t, a2.port, publishRoute, `{"source":"agent","topic":"`+contracts.RoleTopicPrefix+holder.roles[0]+`","message":"`+text+`"}`)
	for {
		if frame := standIn.Next(t); strings.Contains(string(frame.Msg.Data), text) {
			break
		}
	}
	if sent, _ := bodySeriesValue(processMetrics(a2.port)(t), outcomeSeries("sent")); sent < 1 {
		t.Fatalf("A2 sent %v frames, want the role message's frame", sent)
	}
	if sent, _ := bodySeriesValue(processMetrics(a.Port)(t), outcomeSeries("sent")); sent != 0 {
		t.Fatalf("A sent %v frames, want none: its relay of the holder never pulls", sent)
	}
	if status, _ := callListener(t, a2.port, http.MethodGet, "/v1/roles/"+holder.roles[0], ""); status != http.StatusOK {
		t.Fatalf("A2's lookup of %s answered %d, want 200", holder.roles[0], status)
	}
}

// The listener serves the native session lifecycle counts: a registration and its renewal start
// one session; an unconditional clean stop and a registration of the same id over its marker
// leave two starts and one end; a conditional stop and its absent repeat leave two ends.
// internal/session's test of the same name holds the native late-success, refusal and reap rows.
func TestSessionStartsAndEndsAreCountedOnceEach(t *testing.T) {
	t.Parallel()
	listener := listenertest.Start(t, listenertest.Options{NATSURL: testnats.URL(t), MachineID: "census-lifecycle", Token: listenerTestToken})
	listener.WaitForOutput(t, readyLine)
	const sessionID = "ses_listener_lifecycle"
	requireCount := func(series string, want float64) {
		t.Helper()
		if got, served := listener.Sample(t, series); !served || got != want {
			t.Fatalf("after the route answered: %s = %g (served %t), want %g", series, got, served, want)
		}
	}
	registerMoveSession(t, listener, sessionID)
	registerMoveSession(t, listener, sessionID)
	requireCount("envoy_session_starts_total", 1)
	if status, body := listener.Call(t, http.MethodDelete, "/v1/sessions/"+sessionID, ""); status != http.StatusOK {
		t.Fatalf("unconditional stop answered %d: %s", status, body)
	}
	registerMoveSession(t, listener, sessionID)
	requireCount("envoy_session_starts_total", 2)
	requireCount(`envoy_session_ends_total{how="clean_stop"}`, 1)
	for range 2 {
		if status, body := listener.Call(t, http.MethodDelete, "/v1/sessions/"+sessionID+"?client_instance_id=instance", ""); status != http.StatusOK {
			t.Fatalf("conditional stop answered %d: %s", status, body)
		}
	}
	requireCount(`envoy_session_ends_total{how="clean_stop"}`, 2)
}
