package envoyops_test

import (
	"net/http"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

var grantKeyForm = regexp.MustCompile(`^[0-9a-f]{32}$`)

func TestAGrantKeyedSendWhoseAnswerIsLostIsSentOnceMoreWithTheGrantsKey(t *testing.T) {
	g := agentsockettest.NewGrantCase(t)
	key := agentsocket.GrantIdempotencyKey(agentsocket.ReplyGrant{Recipient: g.Recipient, Delivery: g.Delivery, Route: g.Route, Destination: g.Destination})
	if !grantKeyForm.MatchString(key) || key != g.Key {
		t.Fatalf("the grant's key %q; want the case's key %s, 32 hex digits", key, g.Key)
	}
	r := envoyopstest.New(t).WithServer(g.Server, "go-harness")
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true}, listenerclienttest.Answer{Receipt: true})
	ops := open(t, r)
	in := envoyops.SendInput{Session: g.Destination, Message: message("hello")}
	if _, err := ops.Send(t.Context(), in); code(err) != "turn_over" || len(r.Listener.Requests()) != 0 {
		t.Fatalf("the first Send: %v with %d listener requests; want turn_over and none", err, len(r.Listener.Requests()))
	}
	result, err := ops.Send(t.Context(), in)
	if err != nil {
		t.Fatalf("Send: %v; want the second attempt's receipt", err)
	}
	sends := r.Requests("/v1/messages/send")
	if len(sends) != 2 {
		t.Fatalf("%d POSTs to /v1/messages/send; want two, the lost one and one more", len(sends))
	}
	for i, request := range sends {
		if sent := body(t, request.Body); sent["idempotency_key"] != key || sent["target_session"] != g.Destination {
			t.Errorf("attempt %d body %v; want the grant's key %s to %s", i+1, sent, key, g.Destination)
		}
	}
	if effects := r.Listener.Effects("/v1/messages/send"); len(effects) != 1 {
		t.Errorf("%d messages stored at the listener; want one", len(effects))
	}
	if want := contracts.AgentSendDedupeKey(g.Destination, key); result.Value.DedupeKey != want || !result.Value.Duplicate {
		t.Errorf("receipt %s; want the stored message, as a duplicate, under dedupe_key %s", result.Raw, want)
	}
}
