//go:build natslive

package main

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func newPrivacyLiveRig(t *testing.T) *edgeLiveRig {
	t.Helper()
	const dispatchUser, provisioner = "example-dispatch", "provisioner"
	rig := &edgeLiveRig{
		binary: cmdtest.Build(t, "envoy-listener"),
		broker: ciphertokentest.NewStubBroker(t),
		caller: ciphertokentest.NewCaller(t),
		token:  "access-token-of-the-edge-session",
	}
	rig.edgeLiveHub = startEdgeLiveHub(t, map[string]natsgrant.Permissions{
		"edge":       edgeLiveGrant(t),
		"shared":     natsgrant.ListenerHost("example-shared", storeWords),
		"host":       natsgrant.Host("example-host"),
		dispatchUser: natsgrant.Dispatch(dispatchUser, storeWords),
		provisioner:  {Publish: []string{">"}, Subscribe: []string{">"}},
	}, provisioner, append(bus.ListenerBuckets(), bus.PrivacyAnswerBucket))
	answer := sessionAnswer(edgeLiveSession, "outside-person@example.test", rig.caller.JKT())
	answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopeNamed, []string{edgeProject}
	answer.ExpiresAt = time.Now().Add(time.Hour).Unix()
	rig.broker.Says(rig.token, answer)
	dispatch, err := bus.Connect([]string{rig.uri}, append([]bus.ConnectOption{
		bus.WithName(dispatchUser), bus.WithEnvironment(testnats.SeedOnly(rig.seeds[dispatchUser])),
	}, eventPublisherBounds(t)...)...)
	if err != nil {
		t.Fatalf("connect with Dispatch's grant: %v", err)
	}
	t.Cleanup(dispatch.Close)
	rig.dispatch = dispatch
	return rig
}

const dispatchRewritesTheAnswerEvery = 5 * time.Second

func (r *edgeLiveRig) requirePrivacyAnswerUnknown(t *testing.T, listener *listenerProcess, want int64) {
	t.Helper()
	testwait.Eventually(t, "the listener's /metrics to report its privacy answer state", func() bool {
		status, body := callListener(t, listener.port, http.MethodGet, "/metrics", "")
		return status == http.StatusOK && counterValue(t, body, "envoy_privacy_answer_unknown") == want
	})
}

// A host's grant reaches no address under bus.PrivacyAnswerReplyPrefix. The invalid value shows that the listener reads
// what is stored, since an answer that it never read counts as known until then.
func TestAHostsListenerReadsTheStoredPrivacyAnswerUnderItsGrant(t *testing.T) {
	t.Parallel()
	rig := newPrivacyLiveRig(t)
	listener := startListenerProcessAsIs(t, rig.binary, rig.uri, "example-host", bus.NkeySeedEnvVar+"="+rig.seeds["host"], bus.ListenerRoleEnvVar+"="+bus.ListenerRoleHost)
	listener.waitHealthy(t)
	for _, stored := range []struct {
		value   string
		unknown int64
	}{{bus.PrivacyAnswerOpen, 0}, {"invalid-answer", 1}, {bus.PrivacyAnswerRestricted, 0}} {
		if _, err := bus.WritePrivacyAnswer(testwait.Context(t), rig.dispatch, stored.value, nil); err != nil {
			t.Fatalf("store the answer %q with Dispatch's grant: %v", stored.value, err)
		}
		rig.requirePrivacyAnswerUnknown(t, listener, stored.unknown)
	}
}

func TestAListenerWithItsShippedGrantFollowsTheStoredPrivacyAnswer(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"edge", "static user"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			rig := newPrivacyLiveRig(t)
			store := func(value string) {
				t.Helper()
				if _, err := bus.WritePrivacyAnswer(testwait.Context(t), rig.dispatch, value, nil); err != nil {
					t.Fatalf("store the %s answer with Dispatch's grant: %v", value, err)
				}
			}
			var questions atomic.Int32
			stop, err := bus.ServeDispatchSessionAccess(t.Context(), rig.dispatch, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item == nil {
					return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
				}
				questions.Add(1)
				return bus.DispatchSessionAccessAnswer{}, nil
			})
			if err != nil {
				t.Fatalf("answer the listener's questions with Dispatch's grant: %v", err)
			}
			t.Cleanup(stop)
			store(bus.PrivacyAnswerRestricted)

			frames, err := rig.connect(t, "provisioner").SubscribeSync(bus.DeliverSubject(edgeLiveSession))
			if err != nil {
				t.Fatalf("read the relay subject: %v", err)
			}
			var listener *listenerProcess
			if mode == "edge" {
				listener = rig.startEdge(t)
				listener.waitHealthy(t)
				rig.register(t, listener)
			} else {
				listener = rig.startShared(t)
				listener.waitHealthy(t)
				postListener(t, listener.port, "/v1/interests/subscribe", consumerRegistration(edgeLiveSession, "edge-epoch"))
			}
			rig.requirePrivacyAnswerUnknown(t, listener, 0)

			own := contracts.LegacyAgentSubject(edgeLiveSession)
			item := edgeRoleEnvelope(own, "an item Dispatch stored")
			item.Source = "dispatch"
			item.Payload = payloadJSON(t, issueEvent(edgeProject, "comment.created", comment(edgeProject+"-1", "a comment")))
			marker := edgeRoleEnvelope(own, "a later item of an agent's")
			marker.Source, marker.SourceSession = "agent", edgeLiveSession
			for _, stored := range []contracts.Envelope{item, marker} {
				if _, err := rig.dispatch.PublishStoredAck(testwait.Context(t), own, stored, stored.DedupeKey); err != nil {
					t.Fatalf("store %q: %v", stored.PayloadSummary, err)
				}
			}
			if frame, ok := nextRelayFrame(t, frames, 20*time.Second); !ok || frame.EventID != marker.EventID {
				t.Fatalf("while the answer is restricted the session was relayed %q (a frame: %t), want only the agent's item:\n%s", frame.PayloadSummary, ok, listener.Output.String())
			}
			testwait.Eventually(t, "the listener to ask Dispatch about the item, which it does only on a restricted answer", func() bool { return questions.Load() > 0 })
			store("invalid-answer")
			rig.requirePrivacyAnswerUnknown(t, listener, 1)

			store(bus.PrivacyAnswerOpen)
			if frame, ok := nextRelayFrame(t, frames, 40*time.Second); !ok || frame.EventID != item.EventID {
				t.Fatalf("once the answer is open the session was relayed %q (a frame: %t), want the item that waited:\n%s", frame.PayloadSummary, ok, listener.Output.String())
			}
			rig.requirePrivacyAnswerUnknown(t, listener, 0)

			edge := rig.connect(t, "edge")
			overwritten := time.Now()
			if err := edge.PublishRequest("$JS.API.STREAM.INFO.KV_"+bus.PrivacyAnswerBucket, "$KV."+bus.PrivacyAnswerBucket+"."+bus.PrivacyAnswerKey, nil); err != nil {
				t.Fatalf("aim a JetStream answer at the stored answer's key: %v", err)
			}
			rig.requirePrivacyAnswerUnknown(t, listener, 1)
			restored := make(chan struct{})
			go func() {
				defer close(restored)
				time.Sleep(time.Until(overwritten.Add(dispatchRewritesTheAnswerEvery)))
				if _, err := bus.WritePrivacyAnswer(testwait.Context(t), rig.dispatch, bus.PrivacyAnswerOpen, nil); err != nil {
					t.Errorf("write the answer again as Dispatch does: %v", err)
				}
			}()
			t.Cleanup(func() { <-restored })
			late := edgeRoleEnvelope(own, "an item stored while the answer was overwritten")
			late.Source, late.Payload = "dispatch", item.Payload
			if _, err := rig.dispatch.PublishStoredAck(testwait.Context(t), own, late, late.DedupeKey); err != nil {
				t.Fatalf("store %q: %v", late.PayloadSummary, err)
			}
			if frame, ok := nextRelayFrame(t, frames, time.Until(overwritten.Add(10*time.Second))); !ok || frame.EventID != late.EventID {
				t.Fatalf("10 s after the answer was overwritten the session was relayed %q (a frame: %t), want the item stored since:\n%s", frame.PayloadSummary, ok, listener.Output.String())
			}
		})
	}
}
