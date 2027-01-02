package beside

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

func TestTheListenersMailOfARoleKeepsItsOrder(t *testing.T) {
	t.Parallel()
	require.Empty(t, firstIsDeferred(t, toRole))
}

func firstIsDeferred(t *testing.T, to address) string {
	p := startLegionsPod(t)
	p.takeNothing()
	m := p.give(t, to, "m1", "m2", "m3")
	p.refuseForNow(m[0])
	p.awaitEachGiven(t)
	p.awaitOffer(t, m[0])
	p.refuseForNow()
	return p.sees(t, "m1", "m3", 4)
}

type address func(body listenerwire.MessageBody) (path string, request any)

func toRole(body listenerwire.MessageBody) (string, any) {
	return "/v1/messages/publish", listenerwire.PublishRequest{Topic: contracts.RoleTopicPrefix + legionsRole, MessageBody: body}
}

func toSession(body listenerwire.MessageBody) (string, any) {
	return "/v1/messages/send", listenerwire.SendRequest{TargetSession: hubSession, MessageBody: body}
}

func (p *pod) give(t *testing.T, to address, texts ...string) (ids []string) {
	t.Helper()
	for _, text := range texts {
		path, request := to(listenerwire.MessageBody{Source: "agent", SourceSession: "session-2", Message: text})
		status, answer := p.call(t, http.MethodPost, path, request)
		require.Contains(t, []int{http.StatusOK, http.StatusAccepted}, status, "%s", answer)
		var sent listenerwire.Envelope
		require.NoError(t, json.Unmarshal(answer, &sent))
		ids = append(ids, sent.EventID)
	}
	return ids
}

func (p *pod) awaitEachGiven(t *testing.T) {
	t.Helper()
	p.give(t, toSession, "last")
	testwait.Eventually(t, "the agent to have the message that was sent last", func() bool { return slices.Contains(slices.Concat(p.texts()), "last") })
}

func (h *hub) takeNothing() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
}

func (h *hub) refuseForNow(ids ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = false
	clear(h.refuses)
	clear(h.calls)
	for _, id := range ids {
		h.refuses[id] = true
	}
}

func (h *hub) awaitOffer(t *testing.T, id string) {
	t.Helper()
	testwait.Eventually(t, "the program to offer the refused message", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.calls[id]) > 0
	})
}

func (p *pod) sees(t *testing.T, first, later string, messages int) string {
	t.Helper()
	var order []string
	testwait.Eventually(t, fmt.Sprintf("the agent to have %d messages", messages), func() bool {
		order = slices.Concat(p.texts())
		return len(order) == messages
	})
	if slices.Index(order, first) > slices.Index(order, later) {
		return fmt.Sprintf("the agent sees %s before %s: %v", later, first, order)
	}
	return ""
}
