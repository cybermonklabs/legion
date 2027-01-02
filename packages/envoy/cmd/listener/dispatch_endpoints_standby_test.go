package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (hub *dispatchHub) startPod(t *testing.T, instance string, env ...string) *listenerProcess {
	t.Helper()
	return startHubProcess(t, hub.URL(), endpointsMachine, append(env, "ENVOY_INSTANCE_ID="+instance, hub.login(t))...)
}

func (p *listenerProcess) route(t *testing.T, method, path string, body any) (int, any) {
	t.Helper()
	sent := ""
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %v: %v", body, err)
		}
		sent = string(encoded)
	}
	status, answer := callListener(t, p.port, method, path, sent)
	return status, asJSON(t, json.RawMessage(answer))
}

func (p *listenerProcess) followers(t *testing.T, subject string) []any {
	t.Helper()
	status, answer := p.route(t, http.MethodGet, "/v1/interests/?subject="+url.QueryEscape(subject), nil)
	rows, listed := answer.([]any)
	if status != http.StatusOK || !listed {
		t.Fatalf("the route's follows of %s: status %d %v, want 200 and a list", subject, status, answer)
	}
	return rows
}

func registerAt(t *testing.T, registrar *listenerProcess, sessionID string, topics []string, copies ...*listenerProcess) {
	t.Helper()
	body, err := json.Marshal(listenerwire.SubscribeRequest{
		SessionID: sessionID, Dir: "/work", Topics: topics, Capabilities: []string{"btw"}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
	})
	if err != nil {
		t.Fatalf("encode the registration of %s: %v", sessionID, err)
	}
	postListener(t, registrar.port, subscribeRoute, string(body))
	for _, pod := range copies {
		testwait.Eventually(t, "each pod beside Dispatch to list the follows of "+sessionID, func() bool {
			return slices.ContainsFunc(pod.followers(t, topics[0]), func(row any) bool { return row.(map[string]any)["session_id"] == sessionID })
		})
	}
}

func TestAStandbyAnswersDispatchAsItsOwnRoutesDo(t *testing.T) {
	t.Parallel()
	const (
		byRoute, byEndpoint           = "ses_standby_unfollowed_by_route", "ses_standby_unfollowed_by_endpoint"
		agentByRoute, agentByEndpoint = "ses_standby_agent_by_route", "ses_standby_agent_by_endpoint"
		live, missing                 = "ses_standby_live", "ses_standby_missing"
		follow, kept                  = "notifications.team.standby", "notifications.team.deploy"
	)
	hub := startDispatchHub(t)
	agents, err := legionagents.Open(t.Context(), hub.admin.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	for index, agent := range []string{agentByRoute, agentByEndpoint} {
		putLegionAgent(t, agents, legionAgentEntry(agent, fmt.Sprintf("INFRA-%d", 300+index), "implementer"))
	}
	stateAnswering(t, agents, "infra", true)

	hub.startPod(t, "pod-a").waitHealthy(t)
	standby := hub.startPod(t, "pod-b", dispatchEndpointsEnv+"=on")
	standby.waitStandby(t, "pod-a")
	conn := hub.dispatch(t)
	testwait.Eventually(t, "the standby, alone in the queue group, to answer Dispatch", func() bool {
		_, err := conn.Request(dispatchEndpointSubject(t, native.DispatchEndpointSessionsRoles), endpointRequest(t, id.New(), nil), 5*time.Second)
		return err == nil
	})
	registrar := hub.listenUnrestricted(t, "registering-machine")
	startSessionStandInOn(t, testnats.Connect(t, hub.AdminURL), live, answerDone)
	for _, sessionID := range []string{byRoute, byEndpoint, live} {
		registerAt(t, registrar, sessionID, []string{follow, kept}, standby)
	}
	send := func(target string) (int, map[string]any) {
		t.Helper()
		status, answer := standby.route(t, http.MethodPost, "/v1/messages/send", map[string]any{
			"target_session": target, "message": "a send through the standby", "source": "agent", "source_session": "ses_standby_sender",
		})
		return status, answer.(map[string]any)
	}
	resolve := func(target string) map[string]any {
		t.Helper()
		return askEndpoint(t, conn, native.DispatchEndpointSendsResolve, resolveRequest(dispatchItem(target), target))
	}

	listed := standby.followers(t, follow)
	requireSameJSON(t, "the follows of "+follow, askEndpoint(t, conn, native.DispatchEndpointInterestsList, map[string]any{"subject": follow}),
		map[string]any{"outcome": listenerwire.DispatchOutcomeInterests, "interests": listed})
	if len(listed) != 3 {
		t.Fatalf("control: the standby's route lists %v, want the three sessions that follow %s", listed, follow)
	}

	status, removal := standby.route(t, http.MethodPost, "/v1/interests/unsubscribe", map[string]any{"session_id": byRoute, "topics": []string{follow}})
	if status != http.StatusOK {
		t.Fatalf("control: the standby's route answers a removal with status %d %v, want 200", status, removal)
	}
	requireSameJSON(t, "a removal", askEndpoint(t, conn, native.DispatchEndpointInterestsUnfollow, map[string]any{
		"session_id": byEndpoint, "topics": []string{follow}, "asker": map[string]any{"kind": listenerwire.UnfollowAskerPerson},
	}), map[string]any{"outcome": listenerwire.DispatchOutcomeRemoved, "removed": removal.(map[string]any)["removed"]})
	for subject, want := range map[string]int{follow: 1, kept: 3} {
		testwait.Eventually(t, fmt.Sprintf("the standby to list %d follows of %s after both removals", want, subject), func() bool {
			return len(standby.followers(t, subject)) == want
		})
	}

	status, sent := send(live)
	if got := resolve(live); status != http.StatusOK || got["outcome"] != sent["state"] || got["outcome"] != listenerwire.DispatchOutcomeConnected {
		t.Fatalf("a live session is resolved as %v, and the standby's route sends to it with status %d %v; want both connected", got, status, sent)
	}
	status, refused := send(missing)
	requireSameJSON(t, "the resolve of a session that no store knows", resolve(missing), map[string]any{"outcome": listenerwire.DispatchOutcomeUnknown, "error": refused["error"]})
	if status != http.StatusNotFound {
		t.Fatalf("control: the standby's route sends to %s with status %d %v, want 404", missing, status, refused)
	}

	status, handed := send(agentByRoute)
	if got := resolve(agentByEndpoint); got["outcome"] != listenerwire.DispatchOutcomeHandedOff {
		t.Fatalf("a stopped agent is resolved as %v, want handed_off, as the standby's route hands off (status %d %v)", got, status, handed)
	}
	for _, agent := range []string{agentByRoute, agentByEndpoint} {
		if count, _ := handoffs(t, hub.admin, agent); count != 1 {
			t.Fatalf("the stream holds %d hand-offs for %s, want 1", count, agent)
		}
	}
	standby.waitStandby(t, "pod-a")
}

func TestATakeOverLeavesNoRequestOfDispatchUnanswered(t *testing.T) {
	t.Parallel()
	const live, stopped, follow = "ses_takeover_live", "ses_takeover_stopped", "notifications.team.takeover"
	hub := startDispatchHub(t)
	stopping := hub.startPod(t, "pod-a", dispatchEndpointsEnv+"=on")
	stopping.waitHealthy(t)
	standby := hub.startPod(t, "pod-b", dispatchEndpointsEnv+"=on")
	standby.waitStandby(t, "pod-a")
	stopping.awaitEndpoints(t, true)
	standby.awaitEndpoints(t, true)
	for _, sessionID := range []string{live, stopped} {
		startSessionStandInOn(t, testnats.Connect(t, hub.AdminURL), sessionID, answerDone).silent.Store(true)
	}
	registrar := hub.listenUnrestricted(t, "registering-machine")
	registerAt(t, registrar, live, []string{follow}, stopping, standby)
	registerAt(t, registrar, stopped, []string{"notifications.team.stopped"}, stopping, standby)
	if status, answer := callListener(t, registrar.port, http.MethodDelete, "/v1/sessions/"+stopped, ""); status != http.StatusOK {
		t.Fatalf("stop %s: status %d: %s", stopped, status, answer)
	}
	for _, pod := range []*listenerProcess{stopping, standby} {
		testwait.Eventually(t, "each pod beside Dispatch to read "+stopped+" as stopped", func() bool {
			status, read := pod.route(t, http.MethodGet, "/v1/registry/"+stopped+"?include=stopped", nil)
			return status == http.StatusOK && read.(map[string]any)["state"] == sessionStateStopped
		})
	}
	conn := hub.dispatch(t)

	type request struct {
		endpoint string
		fields   map[string]any
		right    func(map[string]any) bool
	}
	resolve := request{native.DispatchEndpointSendsResolve, resolveRequest(dispatchItem(stopped), stopped, map[string]any{"connected_only": true}),
		func(got map[string]any) bool { return got["outcome"] == listenerwire.DispatchOutcomeStopped }}
	requests := append(slices.Repeat([]request{resolve}, 12),
		request{native.DispatchEndpointSendsResolve, resolveRequest(dispatchItem(live), live),
			func(got map[string]any) bool { return got["outcome"] == listenerwire.DispatchOutcomeConnected }},
		request{native.DispatchEndpointInterestsList, map[string]any{"subject": follow}, func(got map[string]any) bool {
			rows, _ := got["interests"].([]any)
			return len(rows) == 1
		}},
		request{native.DispatchEndpointInterestsUnfollow, map[string]any{
			"session_id": live, "topics": []string{"notifications.team.unfollowed"}, "asker": map[string]any{"kind": listenerwire.UnfollowAskerPerson},
		}, func(got map[string]any) bool { return got["outcome"] == listenerwire.DispatchOutcomeRemoved }},
	)

	ctx, halt := context.WithCancel(t.Context())
	var (
		mu       sync.Mutex
		answered = make([]time.Time, len(requests))
		wrong    []string
		asking   sync.WaitGroup
	)
	t.Cleanup(func() {
		halt()
		asking.Wait()
	})
	for index, asked := range requests {
		subject, body := dispatchEndpointSubject(t, asked.endpoint), endpointRequest(t, id.New(), asked.fields)
		asking.Go(func() {
			for pause := time.Duration(index) * time.Second / time.Duration(len(requests)); ; pause = 50 * time.Millisecond {
				select {
				case <-ctx.Done():
					return
				case <-time.After(pause):
				}
				begun := time.Now()
				answer, err := conn.Request(subject, body, 10*time.Second)
				var got map[string]any
				if err == nil {
					err = json.Unmarshal(answer.Data, &got)
				}
				mu.Lock()
				switch {
				case errors.Is(err, nats.ErrNoResponders), err == nil && got["outcome"] == listenerwire.DispatchOutcomeUnavailable:
				case err != nil:
					wrong = append(wrong, fmt.Sprintf("a request to %s that a listener took got no answer: %v", asked.endpoint, err))
				case !asked.right(got):
					wrong = append(wrong, fmt.Sprintf("%s gave a false final answer: %s", asked.endpoint, answer.Data))
				default:
					answered[index] = begun
				}
				ended := len(wrong) != 0
				mu.Unlock()
				if ended {
					return
				}
			}
		})
	}
	awaitAnswers := func(what string, since time.Time) {
		t.Helper()
		testwait.Eventually(t, what, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(wrong) != 0 || !slices.ContainsFunc(answered, func(begun time.Time) bool { return begun.Before(since) })
		})
	}

	awaitAnswers("each request to be answered before the stop", time.Now())
	stopping.Terminate(t)
	stopping.WaitExit(t, "SIGTERM")
	standby.waitHealthy(t)
	awaitAnswers("each request to be answered again after the take-over", time.Now())
	halt()
	asking.Wait()
	if len(wrong) != 0 {
		t.Fatalf("while a listener stopped and its standby took over:\n%s", strings.Join(wrong, "\n"))
	}
	_, stop, _ := strings.Cut(stopping.Output.String(), "received signal, shutting down")
	if len(linesIn(stop, "listener answered a request to an endpoint for Dispatch", map[string]any{"endpoint": resolve.endpoint, "session_id": stopped})) == 0 {
		t.Fatalf("control: the stopping listener answered no resolve of %s after its signal, so it had none in hand", stopped)
	}
}

func TestAStandbysHealthSaysThatItServesDispatch(t *testing.T) {
	t.Parallel()
	hub := startDispatchHub(t)
	active := hub.startPod(t, "pod-a", dispatchEndpointsEnv+"=on")
	active.waitHealthy(t)
	standby := hub.startPod(t, "pod-b", dispatchEndpointsEnv+"=on")
	standby.waitStandby(t, "pod-a")
	active.awaitEndpoints(t, true)
	standby.awaitEndpoints(t, true)
	standby.waitStandby(t, "pod-a")
}
