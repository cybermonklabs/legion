package beside

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

const otherProgram = "other-1"

// scripts/e2e/agent-roles.sh starts each run by its name.
func TestRoleMail(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(t *testing.T) (wrong string){
		"moved":    func(t *testing.T) string { return roleMoves(t, false) },
		"replaced": roleMovesTwice,
		"deferred": func(t *testing.T) string { return firstIsDeferred(t, toRole) },
		"refused":  refusalIsNotAcknowledged,
		"window":   seventeenthComes,
		"later":    secondFailsAfterTheThird,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Empty(t, run(t))
		})
	}
}

func TestRoleMailSeesItsFaults(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		run   func(t *testing.T) (wrong string)
		wrong string
	}{
		"the old session ends before the new one has its answer": {func(t *testing.T) string { return roleMoves(t, true) }, otherProgram + " has the role at the end"},
		"no message waits for an earlier one":                    {func(t *testing.T) string { return firstIsDeferred(t, toSession) }, "the agent sees m3 before m1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Contains(t, row.run(t), row.wrong)
		})
	}
}

func roleMoves(t *testing.T, endsEarly bool) string {
	p := startLegionsPod(t)
	p.follow(t, otherProgram)
	got := p.otherClaims(t, 2)
	p.goOnAs(t, "conversation-2")
	if endsEarly {
		p.server.EndSession(t, hubSession)
	}
	got += p.otherClaims(t, 2)
	require.NotEqual(t, p.session, p.holder(t, legionsRole).Holder, "the other program claimed only after the move")
	p.begin()
	got += p.otherClaimsUntilTheRoleMoved(t)
	return p.newestHolds(t, got)
}

func roleMovesTwice(t *testing.T) string {
	server := listenerservertest.Start(t)
	var late atomic.Bool
	asked := make(chan func() (int, error), 1)
	p := newPodAt(t, server, front(t, server, func(r *http.Request, body []byte) bool {
		if r.URL.Path != "/v1/roles/set" || !late.CompareAndSwap(true, false) {
			return false
		}
		header := r.Header.Clone()
		asked <- func() (int, error) {
			again, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+r.URL.Path, bytes.NewReader(body))
			if err != nil {
				return 0, err
			}
			again.Header = header
			answer, err := http.DefaultClient.Do(again)
			if err != nil {
				return 0, err
			}
			return answer.StatusCode, answer.Body.Close()
		}
		return true
	}), legionsRole, http.NotFoundHandler(), (*hub).begin)
	p.awaitRole(t, legionsRole)
	p.follow(t, otherProgram)
	got := p.otherClaims(t, 2)
	late.Store(true)
	p.goOnAs(t, "conversation-2")
	p.begin()
	claimLate := testwait.Receive(t, "the second session to claim the role", asked)
	p.goOnAs(t, "conversation-3")
	p.begin()
	got += p.otherClaimsUntilTheRoleMoved(t)
	require.Equal(t, p.session, p.holder(t, legionsRole).Holder, "the third session has no role that the late claim could take")
	status, err := claimLate()
	require.NoError(t, err)
	if status != http.StatusConflict {
		return fmt.Sprintf("the late claim of the second session has the answer %d", status)
	}
	got += p.otherClaims(t, 2)
	return p.newestHolds(t, got)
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

func refusalIsNotAcknowledged(t *testing.T) string {
	server := listenerservertest.Start(t)
	var away atomic.Bool
	met := make(chan struct{}, 100)
	p := newPodAt(t, server, front(t, server, func(r *http.Request, _ []byte) bool {
		if r.URL.Path != "/v1/messages/send" || !away.Load() {
			return false
		}
		met <- struct{}{}
		return true
	}), legionsRole, http.NotFoundHandler(), (*hub).begin)
	p.awaitRole(t, legionsRole)
	js, err := testnats.Connect(t, server.NATSURL()).JetStream()
	require.NoError(t, err)
	sender, err := js.SubscribeSync(contracts.AgentTopicPrefix + "session-2")
	require.NoError(t, err)
	p.follow(t, "session-2")
	away.Store(true)
	p.takeNothing()
	m := p.give(t, toRole, "m1")
	p.mu.Lock()
	p.never[m[0]] = legionacp.ReasonPlanMode
	p.mu.Unlock()
	p.refuseForNow()
	testwait.Receive(t, "the program to tell the sender", met)
	p.killProgram(t)
	away.Store(false)
	p.startProgram(t)
	got, err := sender.NextMsg(30 * time.Second)
	if err != nil {
		return fmt.Sprintf("the sender hears nothing of the refusal after the restart: %v", err)
	}
	var told listenerwire.Envelope
	require.NoError(t, json.Unmarshal(got.Data, &told))
	if told.InReplyTo != m[0] || !strings.Contains(told.Payload, refusedText(legionacp.ReasonPlanMode)) {
		return "the sender hears something else than the refusal: " + told.Payload
	}
	return ""
}

func seventeenthComes(t *testing.T) string {
	p := startLegionsPod(t)
	var open []string
	for n := 1; n <= 16; n++ {
		open = append(open, fmt.Sprint("m", n))
	}
	p.takeNothing()
	m := p.give(t, toRole, open...)
	p.refuseForNow(m[1:]...)
	p.awaitOffer(t, m[1])
	p.give(t, toRole, "m17")
	p.awaitEachGiven(t)
	p.refuseForNow()
	return p.sees(t, "m2", "m17", 18)
}

func secondFailsAfterTheThird(t *testing.T) string {
	p := startLegionsPod(t)
	m := p.give(t, toRole, "m1", "m2", "m3")
	p.waitFor(m...)
	p.saveThose(func(message string) bool { return message == m[0] })
	p.refuseForNow(m[1])
	p.end(legionacp.StopReasonFailed)
	p.begin()
	p.awaitOffer(t, m[1])
	p.awaitEachGiven(t)
	p.refuseForNow()
	return p.sees(t, "m2", "m3", 4)
}

func front(t *testing.T, server *listenerservertest.Server, keeps func(r *http.Request, body []byte) bool) string {
	t.Helper()
	target, err := url.Parse(server.URL)
	require.NoError(t, err)
	proxy := httputil.NewSingleHostReverseProxy(target)
	f := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err == nil && keeps(r, body) {
			<-r.Context().Done()
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(f.Close)
	return f.URL
}

func (p *pod) goOnAs(t *testing.T, session string) {
	t.Helper()
	p.stop()
	p.startAs(session)
	p.program.WaitExit(t, "the end of the session before "+session)
	p.startProgram(t)
}

func (p *pod) otherClaims(t *testing.T, times int) (got int) {
	t.Helper()
	for range times {
		status, answer := p.call(t, http.MethodPost, "/v1/roles/set", listenerwire.RoleSetRequest{SessionID: otherProgram, Role: legionsRole, Soft: true})
		require.Contains(t, []int{http.StatusOK, http.StatusConflict}, status, "%s", answer)
		if status == http.StatusOK {
			got++
		}
		testwait.Span(t, time.Second, "the other program claims the role each second")
	}
	return got
}

func (p *pod) otherClaimsUntilTheRoleMoved(t *testing.T) (got int) {
	t.Helper()
	for range 40 {
		got += p.otherClaims(t, 1)
		if slices.Contains([]string{p.session, otherProgram}, p.holder(t, legionsRole).Holder) {
			break
		}
	}
	return got + p.otherClaims(t, 2)
}

func (p *pod) newestHolds(t *testing.T, otherGot int) string {
	t.Helper()
	if holder := p.holder(t, legionsRole).Holder; holder != p.session {
		return fmt.Sprintf("%s has the role at the end, not %s, the newest session of the agent", holder, p.session)
	}
	if otherGot > 0 {
		return fmt.Sprintf("%s got the role with %d of its claims", otherProgram, otherGot)
	}
	return ""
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
	if before := slices.Index(order, first); before < 0 || before > slices.Index(order, later) {
		return fmt.Sprintf("the agent sees %s before %s: %v", later, first, order)
	}
	return ""
}
