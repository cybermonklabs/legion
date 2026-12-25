package nativeclient_test

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// A replay request the session took and answered on its first context's connection, delivered
// again under the same reply subject by the connection of the context a scope change moved the
// session to, as that connection delivers a request it held from its subscription until the move,
// is taken no more: the host gets it once, the session answers it once on its reply subject, and
// it counts the copy it refused. A history request under another reply subject on the new
// connection is taken and answered there. Catches: a session that answers each copy of a request,
// so one request that two connections deliver gets two answers and two host calls.
func TestARequestTwoConnectionsDeliverIsAnsweredOnce(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	r.host.answer = []byte(`{"history":[]}`)
	replay := nats.Msg{Subject: controlSubject(), Reply: "_INBOX.dispatch.replay", Data: []byte(`{"v":1,"type":"replay"}`)}
	first := replay
	r.inject(&first)
	if c := r.hostCall(1).control; c == nil || *c != (nativeclient.AgentStreamControl{Kind: nativeclient.ControlReplay}) {
		t.Fatalf("the host's first call is %+v, want the replay", c)
	}
	if answer := r.publishedOn(replay.Reply, 1); answer.link.cid != r.ctx || string(answer.msg.Data) != string(r.host.answer) {
		t.Fatalf("the replay's answer went on context %s's connection as %q, want the host's answer on %s's", answer.link.cid, answer.msg.Data, r.ctx)
	}

	moved, err := r.s.ChangeScope(testwait.Context(t), native.TokenAnswer{Scope: "scope-n", Projects: []string{"INFRA"}}, []string{originTopic})
	if err != nil || r.link().cid != moved {
		t.Fatalf("ChangeScope = %s, %v; the newest connection is context %s's", moved, err, r.link().cid)
	}
	again := replay
	r.inject(&again)
	taken := testwait.Until(t, "the replay's second copy refused or taken", func() (bool, bool) {
		taken := len(r.host.calls.all()) > 1
		return taken, taken || r.countsOf(nativeclient.CountControlRefused) > 0
	})
	if taken {
		t.Fatalf("the host took the replay's second copy as %+v", r.host.calls.all()[1].control)
	}
	if c := r.countOf(nativeclient.CountControlRefused, 1); c.Context != moved || !strings.Contains(c.Detail, replay.Reply) {
		t.Fatalf("the refused copy was counted as %+v, want context %s's count naming %s", c, moved, replay.Reply)
	}

	history := nats.Msg{Subject: controlSubject(), Reply: "_INBOX.dispatch.history", Data: []byte(`{"v":1,"type":"history","before":"c1"}`)}
	r.inject(&history)
	if c := r.hostCall(2).control; c == nil || *c != (nativeclient.AgentStreamControl{Kind: nativeclient.ControlHistory, Before: "c1"}) {
		t.Fatalf("the host's second call is %+v, want the history request", c)
	}
	if answer := r.publishedOn(history.Reply, 1); answer.link.cid != moved {
		t.Fatalf("the history request's answer went on context %s's connection, want %s's", answer.link.cid, moved)
	}
	answers := 0
	for _, p := range r.published.all() {
		if p.msg.Subject == replay.Reply {
			answers++
		}
	}
	if answers != 1 {
		t.Fatalf("the session sent %d answers to the replay, want one", answers)
	}
}
