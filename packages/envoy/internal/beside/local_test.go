package beside

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

const team = "notifications.team.infra.all"

func (p *pod) ask(t *testing.T, method, path string, body, into any) int {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", p.agentSocket)
		},
		DisableKeepAlives: true,
	}}
	var sent []byte
	if body != nil {
		var err error
		sent, err = json.Marshal(body)
		require.NoError(t, err)
	}
	var status int
	testwait.Eventually(t, "the program to answer "+path, func() bool {
		request, err := http.NewRequestWithContext(testwait.Context(t), method, "http://envoy"+path, bytes.NewReader(sent))
		require.NoError(t, err)
		response, err := client.Do(request)
		if err != nil {
			return false
		}
		defer func() { _ = response.Body.Close() }()
		raw, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, into), "%s", raw)
		status = response.StatusCode
		return true
	})
	return status
}

func (p *pod) described(t *testing.T) sessionAnswer {
	t.Helper()
	var said sessionAnswer
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodGet, "/session", nil, &said))
	return said
}

func (p *pod) publish(t *testing.T, topic, text string) {
	t.Helper()
	status, answer := p.call(t, http.MethodPost, "/v1/messages/publish", map[string]any{
		"topic": topic, "source": "agent", "source_session": "session-2", "message": text, "idempotency_key": text,
	})
	require.Equal(t, http.StatusOK, status, "%s", answer)
}

func TestASubscriptionHoldsAfterARestart(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	p.begin()
	var said struct {
		Added, Already, Removed, Kept, Warnings []string
		Refused                                 []TopicRefusal
		RegistrationError                       string `json:"registration_error"`
	}
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team}}, &said))
	require.Equal(t, []string{team}, said.Added)
	require.Empty(t, said.RegistrationError)
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team}}, &said))
	require.Equal(t, []string{team}, said.Already)
	p.publish(t, team, "for the team")
	p.awaitWaiting(t, 1)

	p.killProgram(t)
	p.startProgram(t)
	testwait.Eventually(t, "the topic to be followed again", func() bool {
		return slices.Contains(p.described(t).Topics, followed{team, "both"})
	})
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/unsubscribe", map[string]any{}, &said))
	require.Equal(t, []string{team}, said.Removed)
	own := contracts.AgentTopicPrefix + hubSession
	require.Equal(t, []string{own}, said.Kept)
	require.Equal(t, []string{own}, p.registered(t).Topics)
}

func TestASubscriptionWithoutAConnectionHoldsFromTheNextOne(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	p.wire.Cut()
	testwait.Eventually(t, "the program to miss its connection", func() bool { return !p.described(t).Connected })
	var said map[string]any
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team}}, &said))
	require.Equal(t, errNotConnected.Error(), said["registration_error"])
	require.Contains(t, p.described(t).Topics, followed{team, "live"})
	p.wire.Restore()
	testwait.Eventually(t, "the listener to know the topic", func() bool { return slices.Contains(p.registered(t).Topics, team) })
}

func TestARoleReplacesTheEarlierOne(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	status, answer := p.call(t, http.MethodPost, "/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: "session-2", Topics: []string{}, Capabilities: []string{}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "1"},
	})
	require.Equal(t, http.StatusOK, status, "%s", answer)
	status, answer = p.call(t, http.MethodPost, "/v1/roles/set", listenerwire.RoleSetRequest{SessionID: "session-2", Role: "second"})
	require.Equal(t, http.StatusOK, status, "%s", answer)

	var said map[string]any
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "first"}, &said))
	require.NotContains(t, said, "released")
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "second"}, &said))
	require.Equal(t, "first", said["released"])
	require.Equal(t, []string{"second"}, p.registered(t).Roles)
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "_.infra-lead"}, &said))
	require.Equal(t, "infra-lead", said["role"])
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "second"}, &said))
	require.Equal(t, "infra-lead", said["released"])
	require.Equal(t, []string{"second"}, p.registered(t).Roles)
}

// The listener sees the earlier claim as alive for minutes, so to it the new program must be the same one.
func TestARoleHoldsAfterARestart(t *testing.T) {
	t.Parallel()
	for _, given := range []bool{false, true} {
		t.Run(fmt.Sprintf("from Legion=%t", given), func(t *testing.T) {
			t.Parallel()
			role := "lead"
			var p *pod
			if given {
				role, p = legionsRole, startLegionsPod(t)
			} else {
				p = startPod(t, http.NotFoundHandler())
				var said map[string]any
				require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": role}, &said))
			}
			for _, conversation := range []string{hubSession, "conversation-2"} {
				p.killProgram(t)
				if given {
					file := Settings{StateDir: p.state}.askedFile()
					noted, err := readAsked(file)
					require.NoError(t, err)
					noted.Session = ""
					require.NoError(t, noted.save(file))
				}
				p.stop()
				p.startAs(conversation)
				p.begin()
				p.startProgram(t)
				testwait.Eventually(t, "the program to be connected", func() bool { return p.described(t).Connected })
				began := time.Now()
				p.awaitRole(t, role)
				require.Less(t, time.Since(began), 20*time.Second)
				require.Equal(t, role, p.described(t).Role, "the role is lost in %s", conversation)
			}
		})
	}
}

// Legion starts the role in a new pod, in a new conversation or in the same one, after the program before it died
// without a word. To the listener the dead one has the role for minutes still, but Legion gave the role to this start:
// the program takes it at once, and the role's mail comes to it.
func TestANewPodTakesLegionsRoleFromTheDeadOneAtOnce(t *testing.T) {
	t.Parallel()
	for _, conversation := range []string{"conversation-2", hubSession} {
		t.Run(conversation, func(t *testing.T) {
			t.Parallel()
			p := startLegionsPod(t)
			p.killProgram(t)
			q := &pod{hub: startHub(t), server: p.server, listener: p.listener, dispatch: p.dispatch, wire: p.wire, state: t.TempDir(), role: legionsRole}
			q.session = conversation
			q.socket, q.agentSocket = q.listen(), testtmp.Socket(t, "agent")
			q.begin()
			q.startProgram(t)
			began := time.Now()
			q.awaitRole(t, legionsRole)
			require.Less(t, time.Since(began), 20*time.Second)
			p.tellRole(t, legionsRole)
			q.awaitWaiting(t, 1)
			_, waiting := q.texts()
			require.Equal(t, []string{"for the role"}, waiting)
		})
	}
}

func (p *pod) holder(t *testing.T, role string) listenerwire.RoleHolder {
	t.Helper()
	status, answer := p.call(t, http.MethodGet, "/v1/roles/"+role, nil)
	var holder listenerwire.RoleHolder
	if status != http.StatusNotFound {
		require.Equal(t, http.StatusOK, status, "%s", answer)
		require.NoError(t, json.Unmarshal(answer, &holder))
	}
	return holder
}

const legionsRole = "infra-lead"

func startLegionsPod(t *testing.T) *pod {
	t.Helper()
	p := newPodAs(t, legionsRole, http.NotFoundHandler(), (*hub).begin)
	p.awaitRole(t, legionsRole)
	return p
}

func (p *pod) awaitRole(t *testing.T, role string) {
	t.Helper()
	testwait.Eventually(t, "the agent to have the role "+role, func() bool { return p.holder(t, role).Holder == p.session })
}

func (p *pod) passes(t *testing.T) {
	t.Helper()
	for range 3 {
		before := p.registered(t).UpdatedAt
		var said map[string]any
		require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team}}, &said))
		testwait.Eventually(t, "the next registration", func() bool { return p.registered(t).UpdatedAt > before })
	}
}

// Before the agent's task, a message that was kept for its role would take the first turn.
func TestLegionsRoleWaitsForTheFirstTurn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		runs, begins bool
		wait         time.Duration
	}{
		{"which begins", false, true, time.Hour},
		{"which runs already", true, false, time.Hour},
		{"which never begins", false, false, firstTurnWait},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			started := time.Now()
			p := newPodAs(t, legionsRole, http.NotFoundHandler(), func(h *hub) {
				h.firstTurnWait = row.wait
				if row.runs {
					h.begin()
				}
			})
			testwait.Eventually(t, "the agent to be registered", func() bool { return p.registered(t).SessionID == hubSession })
			switch {
			case row.runs:
				p.awaitRole(t, legionsRole)
				require.Equal(t, http.StatusOK, p.tellRole(t, legionsRole))
			case row.begins:
				require.Equal(t, http.StatusAccepted, p.tellRole(t, legionsRole))
				p.passes(t)
				require.Empty(t, p.holder(t, legionsRole).Holder)
				_, waiting := p.texts()
				require.Empty(t, waiting)
				p.begin()
				p.awaitRole(t, legionsRole)
			default:
				p.tellRole(t, legionsRole)
				p.awaitRole(t, legionsRole)
				require.GreaterOrEqual(t, time.Since(started), row.wait)
			}
			p.awaitWaiting(t, 1)
			p.mu.Lock()
			defer p.mu.Unlock()
			require.Equal(t, 1, p.turns, "the message is not in the agent's first turn")
		})
	}
}

// The agent slept for more than an hour, and nothing of its pod starts again.
func TestLegionsRoleComesBackAfterALongSleep(t *testing.T) {
	t.Parallel()
	p := startLegionsPod(t)
	before := p.holder(t, legionsRole).ClientInstanceID
	p.wire.Cut()
	testwait.Eventually(t, "the program to miss its connection", func() bool { return !p.described(t).Connected })
	var said map[string]any
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team}}, &said))
	require.NotEmpty(t, said["registration_error"])
	require.NoError(t, p.server.ReleaseRole(legionsRole))
	p.server.EndSession(t, hubSession)
	testwait.Eventually(t, "nobody to have the role", func() bool { return p.holder(t, legionsRole).Holder == "" })
	woke := time.Now()
	p.wire.Restore()
	p.awaitRole(t, legionsRole)
	require.Less(t, time.Since(woke), 20*time.Second, "the role came only with a second look")
	require.Equal(t, before, p.holder(t, legionsRole).ClientInstanceID)
	require.Equal(t, http.StatusOK, p.tellRole(t, legionsRole))
	p.awaitWaiting(t, 1)
}

// Envoy gives a role to a second process of the session once the claim of the first was not renewed for five
// minutes. Only a registration under the claim's own name renews it.
func TestEachRegistrationRenewsLegionsRole(t *testing.T) {
	t.Parallel()
	p := startLegionsPod(t)
	claimed := p.holder(t, legionsRole).ClaimRevision
	p.passes(t)
	testwait.Eventually(t, "the claim to be renewed", func() bool { return p.holder(t, legionsRole).ClaimRevision > claimed })
	status, answer := p.call(t, http.MethodPost, "/v1/roles/set", listenerwire.RoleSetRequest{SessionID: hubSession, Role: legionsRole, Soft: true, ClientInstanceID: "second-process"})
	require.Equal(t, http.StatusConflict, status, "%s", answer)
}

func (p *pod) tellRole(t *testing.T, role string) int {
	t.Helper()
	status, answer := p.call(t, http.MethodPost, "/v1/messages/publish", listenerwire.PublishRequest{
		Topic: contracts.RoleTopicPrefix + role, MessageBody: listenerwire.MessageBody{Source: "agent", SourceSession: "session-2", Message: "for the role"},
	})
	require.Contains(t, []int{http.StatusOK, http.StatusAccepted}, status, "%s", answer)
	return status
}

// The role from Legion stays the session's, also while another agent has it.
func TestLegionsRoleWithAnotherAgentIsToldOnce(t *testing.T) {
	t.Parallel()
	var holder string
	claims := 0
	state := t.TempDir()
	start := func() (*link, *[]Message) {
		l, told := startLink(t, state, func(path string, body map[string]any) (int, any) {
			switch path {
			case "/v1/roles/lead":
				instance := ownInstance
				if holder != ownSession {
					instance = "instance-2"
				}
				return http.StatusOK, listenerwire.RoleHolder{Role: "lead", Holder: holder, ClientInstanceID: instance}
			case "/v1/roles/set":
				if holder != "" {
					return http.StatusConflict, listenerwire.RoleRefusal{Error: "held", Holder: holder}
				}
				require.Equal(t, claims > 0, body["soft"] == true, "only the first claim of a state that never had the role is hard")
				claims++
				holder = ownSession
			}
			return http.StatusOK, registeredAnswer()
		})
		l.Role = "lead"
		return l, told
	}
	l, told := start()
	for lost := range 2 {
		holder = ""
		require.NoError(t, l.register(t.Context()))
		require.Equal(t, ownSession, holder)
		require.Len(t, *told, 2*lost)
		if lost > 0 {
			require.Contains(t, text((*told)[1]), "This session has the role lead again")
		}
		holder = "session-2"
		for range 2 {
			require.NoError(t, l.register(t.Context()))
		}
		require.Len(t, *told, 2*lost+1)
		require.True(t, (*told)[2*lost].Quiet)
		require.Contains(t, text((*told)[2*lost]), "lead is held by session session-2")
		require.Empty(t, l.describe(t.Context()).Role)
	}
	again, told := start()
	require.NoError(t, again.register(t.Context()))
	require.Empty(t, *told, "a restart tells it again")
	holder = ""
	require.NoError(t, again.register(t.Context()))
	require.Equal(t, ownSession, holder)
	require.Len(t, *told, 1)
	require.Contains(t, text((*told)[0]), "This session has the role lead again")
}

// The agent is idle, so the news that it lost the role waits for its next turn. The role's mail can start that
// turn as soon as the role is back.
func TestTheNewsOfALostRoleDoesNotOutliveTheLoss(t *testing.T) {
	t.Parallel()
	var told *[]Message
	free, tries := false, 0
	l, told := startLink(t, t.TempDir(), func(path string, _ map[string]any) (int, any) {
		switch {
		case path == "/v1/roles/lead":
			return http.StatusOK, listenerwire.RoleHolder{Role: "lead", Holder: "session-2"}
		case path == "/v1/roles/set":
			tries++
			require.Empty(t, *told, "the agent can read the news while its role comes back")
			if !free {
				return http.StatusConflict, listenerwire.RoleRefusal{Error: "held", Holder: "session-2"}
			}
		}
		return http.StatusOK, registeredAnswer()
	})
	l.Role = "lead"
	l.takeBack = func(id string) bool {
		require.Equal(t, id, (*told)[0].ID)
		*told = nil
		return true
	}
	require.NoError(t, l.change(func(a *asked) { a.Session = ownSession }))
	for range 3 {
		require.NoError(t, l.register(t.Context()))
		require.Len(t, *told, 1)
		require.Contains(t, text((*told)[0]), "lead is held by session session-2")
		require.Len(t, l.wants().News, 1)
	}
	free = true
	for range 2 {
		require.NoError(t, l.register(t.Context()))
		require.Empty(t, *told)
		require.Empty(t, l.wants().News)
		require.Empty(t, l.wants().Lost)
	}
	require.GreaterOrEqual(t, tries, 4)
}

// The agent asks for its role itself while the news of the loss is still on its way into the turn.
func TestTheAgentTakesALostRoleBackItself(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		waits, unsaved bool
	}{{"the news waits", true, false}, {"the agent has the news", false, false}, {"the news waits, and the disk fails", true, true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			l, told := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
				switch {
				case path == "/v1/roles/lead":
					return http.StatusOK, listenerwire.RoleHolder{Role: "lead", Holder: "session-2"}
				case path == "/v1/roles/set" && body["soft"] == true:
					return http.StatusConflict, listenerwire.RoleRefusal{Error: "held", Holder: "session-2"}
				}
				return http.StatusOK, registeredAnswer()
			})
			l.Role = "lead"
			l.takeBack = func(id string) bool {
				if row.waits {
					*told = slices.DeleteFunc(*told, func(m Message) bool { return m.ID == id })
				}
				return row.waits
			}
			require.NoError(t, l.change(func(a *asked) { a.Session = ownSession }))
			require.NoError(t, l.register(t.Context()))
			require.Len(t, *told, 1)
			if row.unsaved {
				require.NoError(t, os.Remove(l.askedFile()))
				require.NoError(t, os.MkdirAll(filepath.Join(l.askedFile(), "in the way"), 0o700))
			}
			_, err := l.takeRole(t.Context(), "lead")
			if row.unsaved {
				require.Error(t, err)
				require.Len(t, *told, 1, "the news of the loss did not come back")
				return
			}
			require.NoError(t, err)
			require.Empty(t, l.wants().Lost)
			if row.waits {
				require.Empty(t, *told)
				require.Empty(t, l.wants().News)
				return
			}
			require.Len(t, *told, 2)
			require.Contains(t, text((*told)[1]), "This session has the role lead again")
		})
	}
}

// The role's own mail starts the turn after the loss.
func TestTheAgentReadsNoLossOfARoleThatItHasAgain(t *testing.T) {
	t.Parallel()
	for _, read := range []bool{false, true} {
		t.Run(fmt.Sprintf("the agent has read of the loss=%t", read), func(t *testing.T) {
			t.Parallel()
			p := startLegionsPod(t)
			if !read {
				p.end(acp.StopReasonEndTurn)
			}
			pass := func() {
				var said map[string]any
				require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team}}, &said))
			}
			p.server.Register(t, "session-2", "another agent")
			p.server.Claim(t, "session-2", legionsRole)
			pass()
			testwait.Eventually(t, "the program to note the loss", func() bool {
				own, err := readAsked(Settings{StateDir: p.state}.askedFile())
				return err == nil && own.Lost != ""
			})
			if read {
				p.awaitWaiting(t, 1)
			}
			p.server.EndSession(t, "session-2")
			require.Equal(t, http.StatusAccepted, p.tellRole(t, legionsRole))
			pass()
			p.awaitRole(t, legionsRole)
			want := []string{"for the role"}
			if read {
				want = []string{"This session does not have the role infra-lead now", "This session has the role infra-lead again", "for the role"}
			}
			p.awaitWaiting(t, len(want))
			p.passes(t)
			p.mu.Lock()
			defer p.mu.Unlock()
			require.Len(t, p.waiting, len(want))
			for _, part := range want {
				require.True(t, slices.ContainsFunc(p.waiting, func(id string) bool { return strings.Contains(p.hub.texts[id], part) }), "%q is not in the turn", part)
			}
			if read {
				lost := slices.IndexFunc(p.waiting, func(id string) bool { return strings.Contains(p.hub.texts[id], want[0]) })
				back := slices.IndexFunc(p.waiting, func(id string) bool { return strings.Contains(p.hub.texts[id], want[1]) })
				require.Less(t, lost, back)
			}
		})
	}
}

// A new pod can start while Envoy still sees the one before it. The agent lost nothing then. Later it hears
// that it does not have the role: then another agent has it.
func TestLegionsRoleThatTheReplacedOneStillHas(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, session string
		stays         bool
	}{{"the same session", ownSession, false}, {"an earlier session", "session-0", false}, {"an agent that stays", "session-2", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			held := true
			l, told := startLink(t, t.TempDir(), func(path string, _ map[string]any) (int, any) {
				switch {
				case path == "/v1/roles/lead":
					return http.StatusOK, listenerwire.RoleHolder{Role: "lead", Holder: row.session, ClientInstanceID: "instance-0"}
				case path == "/v1/roles/set" && held:
					return http.StatusConflict, listenerwire.RoleRefusal{Error: "held", Holder: row.session}
				}
				return http.StatusOK, registeredAnswer()
			})
			l.Role = "lead"
			for range 2 {
				require.ErrorContains(t, l.register(t.Context()), "lead is held", "the role is not asked for again soon")
			}
			require.Empty(t, *told)
			if row.stays {
				l.wanting = l.wanting.Add(-replacedHolds)
				for range 2 {
					require.NoError(t, l.register(t.Context()))
				}
				require.Len(t, *told, 1)
				require.Contains(t, text((*told)[0]), "lead is held by session session-2")
				*told = nil
			}
			held = false
			require.NoError(t, l.register(t.Context()))
			require.Equal(t, ownSession, l.wants().Session)
			require.Empty(t, l.wants().Lost)
			if !row.stays {
				require.Empty(t, *told)
				return
			}
			require.Len(t, *told, 1)
			require.Contains(t, text((*told)[0]), "This session has the role lead again")
		})
	}
}

// Without it, an agent that is registered could not send until the next try.
func TestAFailedLookAtARoleIsNoFailedRegistration(t *testing.T) {
	t.Parallel()
	l, told := startLink(t, t.TempDir(), func(path string, _ map[string]any) (int, any) {
		if strings.HasPrefix(path, "/v1/roles/") {
			return http.StatusServiceUnavailable, listenerwire.APIError{Error: "away"}
		}
		return http.StatusOK, registeredAnswer()
	})
	require.NoError(t, l.change(func(a *asked) { a.Role, a.Session = "lead", ownSession }))
	require.ErrorContains(t, l.register(t.Context()), "away", "the role is not looked up again soon")
	require.Empty(t, l.describe(t.Context()).RegistrationError)
	require.Equal(t, "lead", l.wants().Role)
	require.Empty(t, *told)
}

// The envoy command asks for the session before each request, and gives up after ten seconds.
func TestTheSessionIsDescribedWhileEnvoyHangs(t *testing.T) {
	t.Parallel()
	done := make(chan struct{})
	l, _ := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) {
		<-done
		return http.StatusOK, nil
	})
	t.Cleanup(func() { close(done) })
	asked := time.Now()
	said := l.describe(t.Context())
	require.Less(t, time.Since(asked), 8*time.Second)
	require.Contains(t, said.RegistrationError, "Envoy does not answer")
	require.Equal(t, ownSession, said.Session)
}

func TestAShortTopicIsTheFullOne(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	p.begin()
	short := map[string]any{"topics": []string{"team.infra.all"}}
	var said struct {
		Added, Already, Removed []string
		Refused                 []TopicRefusal
	}
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", short, &said))
	require.Equal(t, []string{team}, said.Added)
	require.Empty(t, said.Refused)
	p.publish(t, team, "for the team")
	p.awaitWaiting(t, 1)
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{"team.infra.all", team}}, &said))
	require.Equal(t, []string{team}, said.Already)
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/unsubscribe", short, &said))
	require.Equal(t, []string{team}, said.Removed)
	require.Equal(t, []string{contracts.AgentTopicPrefix + hubSession}, p.registered(t).Topics)
}

func TestATopicThatEnvoyDoesNotRegisterIsRefused(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	const typo = "notification.team.infra.all"
	for range 2 {
		var said struct {
			Added, Already []string
			Refused        []TopicRefusal
		}
		require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{typo}}, &said))
		require.Empty(t, said.Added)
		require.Empty(t, said.Already)
		require.Len(t, said.Refused, 1)
		require.Equal(t, typo, said.Refused[0].Topic)
		require.Contains(t, said.Refused[0].Reason, "begin with the literal notifications.")
	}
	require.Equal(t, []followed{{contracts.AgentTopicPrefix + hubSession, "registry"}}, p.described(t).Topics)
}

func TestTheInboxNamesTheSenderAndTheState(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	p.begin()
	p.send(t, 2)
	p.awaitWaiting(t, 2)
	var inbox struct{ Messages []Received }
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodGet, "/inbox?limit=1", nil, &inbox))
	require.Len(t, inbox.Messages, 1)
	require.Equal(t, "agent:session-2", inbox.Messages[0].From)
	require.Contains(t, inbox.Messages[0].Text, "message 2.")
	require.Equal(t, "waiting", inbox.Messages[0].State)
	p.save()
	testwait.Eventually(t, "both to be saved", func() bool {
		p.ask(t, http.MethodGet, "/inbox", nil, &inbox)
		return len(inbox.Messages) == 2 && !slices.ContainsFunc(inbox.Messages, func(m Received) bool { return m.State != "saved" })
	})
}

func TestARequestThatCannotBeRead(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	var added map[string]any
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team}}, &added))
	for _, row := range []struct {
		path string
		body map[string]any
	}{
		{"/role", map[string]any{}},
		{"/role", map[string]any{"role": "lead", "soft": true}},
		{"/subscribe", map[string]any{"topics": []string{team}, "title": "infra"}},
		{"/unsubscribe", map[string]any{"topic": []string{"notifications.team.other"}}},
		{"/subscribe", map[string]any{"topics": []string{}}},
		{"/unsubscribe", map[string]any{"topics": []string{""}}},
		{"/subscribe", map[string]any{"topics": []string{"not a topic"}}},
		{"/subscribe", map[string]any{"topics": []string{"a.>.b"}}},
		{"/subscribe", map[string]any{"topics": []string{team, "notifications.role.lead"}}},
	} {
		var said map[string]any
		require.Equal(t, http.StatusBadRequest, p.ask(t, http.MethodPost, row.path, row.body, &said), "%v", row)
		require.Equal(t, "invalid", said["code"], "%v", row)
	}
	require.ElementsMatch(t, []followed{{contracts.AgentTopicPrefix + hubSession, "registry"}, {team, "both"}}, p.described(t).Topics)
}

func startLink(t *testing.T, state string, answer func(path string, body map[string]any) (int, any)) (*link, *[]Message) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		status, said := answer(r.URL.Path, body)
		if answered, ok := said.(listenerwire.SubscribeResponse); ok && r.Method == http.MethodGet {
			said = listenerwire.SessionInfo{SessionID: ownSession, Topics: answered.Topics}
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(said)
	}))
	t.Cleanup(server.Close)
	told := new([]Message)
	_, hub := testnats.Start(t)
	l := &link{
		Settings: Settings{ListenerURL: server.URL, StateDir: state, Log: slog.New(slog.DiscardHandler)}, session: ownSession,
		http: server.Client(), hub: testnats.Connect(t, hub), changed: make(chan struct{}, 1), sources: func() json.RawMessage { return nil },
		put: func(m Message, _ func(string)) {
			if !slices.ContainsFunc(*told, func(each Message) bool { return each.ID == m.ID }) {
				*told = append(*told, m)
			}
		},
		takeBack: func(string) bool { return false }, forget: func(string) bool { return true }, mail: NewMail(MailConfig{}),
	}
	l.begin()
	l.asked.Instance = ownInstance
	return l, told
}

func pathRefused(reason string) (int, any) {
	status := http.StatusServiceUnavailable
	if reason == "path_too_old" || reason == "path_ended" || reason == "not_requested" {
		status = http.StatusConflict
	}
	return status, listenerwire.DeliveryRefusal{Error: "install the plugin 9.9.9 or later", Reason: reason}
}

// A move of the session's mail refuses the session for some minutes, and the agent lost nothing then.
func TestTheAgentHearsOnceThatItsMailIsOnAnotherPath(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"path_too_old", "path_ended", "path_elsewhere"} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			says := "No message from Envoy comes into this conversation now"
			if reason == "path_ended" {
				says = "No message from Envoy comes into this conversation any more"
			}
			state, refused := t.TempDir(), ""
			start := func() (*link, *[]Message) {
				return startLink(t, state, func(string, map[string]any) (int, any) {
					if refused != "" {
						return pathRefused(refused)
					}
					return http.StatusOK, registeredAnswer()
				})
			}
			l, told := start()
			for lost := range 2 {
				refused = reason
				if reason == "path_elsewhere" {
					require.ErrorContains(t, l.register(t.Context()), reason)
					l.elsewhere = l.elsewhere.Add(time.Minute - elsewhereHolds)
					require.ErrorContains(t, l.register(t.Context()), reason, "Envoy is not asked again soon")
					require.Len(t, *told, 2*lost)
					l.elsewhere = l.elsewhere.Add(-time.Minute)
				}
				for range 2 {
					require.NoError(t, l.register(t.Context()))
				}
				require.Len(t, *told, 2*lost+1)
				require.False(t, (*told)[2*lost].Quiet, "an idle agent does not hear it")
				require.Contains(t, text((*told)[2*lost]), says)
				require.Contains(t, text((*told)[2*lost]), "install the plugin 9.9.9 or later")
				require.Equal(t, reason != "path_ended", strings.Contains(text((*told)[2*lost]), "moved to another path"))
				require.Contains(t, l.fault(), reason)

				refused = ""
				forgotten, out := "", false
				l.forget = func(id string) bool { forgotten = id; return out }
				require.NoError(t, l.register(t.Context()))
				require.Len(t, *told, 2*lost+1, "the refusal can come after the news of its end")
				out = true
				_, err := l.registerAsked(t.Context(), nil)
				require.NoError(t, err)
				require.NoError(t, l.register(t.Context()))
				require.Len(t, *told, 2*lost+2)
				require.Equal(t, (*told)[2*lost].ID, forgotten)
				require.True(t, (*told)[2*lost+1].Quiet)
				require.Contains(t, text((*told)[2*lost+1]), "Messages from Envoy come into this conversation again")
			}
			require.NotEqual(t, (*told)[0].ID, (*told)[2].ID)

			refused = "path_too_old"
			if reason == "path_ended" {
				refused = reason
			}
			require.NoError(t, l.register(t.Context()))
			last := (*told)[4]
			for _, saved := range []bool{false, true} {
				if saved {
					require.NoError(t, l.change(func(a *asked) { a.News = nil }))
				}
				again, told := start()
				again.early.Store(true)
				refused = reason
				require.ErrorContains(t, again.register(t.Context()), reason)
				require.Empty(t, *told, "the news takes the turn of the agent's task")
				again.early.Store(false)
				for range 2 {
					require.NoError(t, again.register(t.Context()))
				}
				if saved {
					require.Empty(t, *told, "a restart tells it again")
				} else {
					require.Equal(t, []Message{last}, *told, "a restart loses it")
				}
			}
			again, told := start()
			refused = ""
			require.NoError(t, again.register(t.Context()))
			require.Len(t, *told, 1)
			require.Contains(t, text((*told)[0]), "come into this conversation again")
		})
	}
}

// The program's update helps against the first refusal, and nothing but a new session helps against the second.
func TestAnAgentWithoutMailHearsThatItsPathHasEnded(t *testing.T) {
	t.Parallel()
	refused := "path_too_old"
	l, told := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) { return pathRefused(refused) })
	var forgotten []string
	onItsWay := true
	l.forget = func(id string) bool {
		if onItsWay {
			return false
		}
		forgotten = append(forgotten, id)
		return true
	}
	require.NoError(t, l.register(t.Context()))
	refused = "path_ended"
	require.ErrorContains(t, l.register(t.Context()), refused, "Envoy is not asked again soon")
	require.Len(t, *told, 1, "the older notice can come after this one")
	onItsWay = false
	for range 2 {
		require.NoError(t, l.register(t.Context()))
	}
	refused = "path_too_old"
	require.NoError(t, l.register(t.Context()))
	require.Len(t, *told, 2)
	require.Contains(t, text((*told)[0]), "comes into this conversation now")
	require.Contains(t, text((*told)[1]), "comes into this conversation any more")
	require.False(t, (*told)[1].Quiet, "an idle agent does not hear it")
	require.Equal(t, []string{(*told)[0].ID}, forgotten, "the older notice still waits for the agent")
}

// The broker names no path to a program that starts after the end, only the problem.
func TestAProgramThatStartsAfterItsPathEndedTellsTheAgent(t *testing.T) {
	t.Parallel()
	l, told := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) { return pathRefused("path_ended") })
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "token", "token_type": "DPoP", "expires_in": 3600, "envoy_path_problem": "old_path_ended",
		})
	}))
	t.Cleanup(broker.Close)
	identity := filepath.Join(t.TempDir(), "identity")
	require.NoError(t, os.WriteFile(identity, []byte("an identity that the stub does not read"), 0o600))
	key, err := proof.NewKey()
	require.NoError(t, err)
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker.URL), Key: key, Subject: cipherclient.NewProjectedToken(identity), Session: ownSession, NoLauncherCredential: true, Paths: MailPaths,
	})
	require.NoError(t, err)
	l.paths = &paths{l: l, login: NativeLogin{Client: client}}

	require.NoError(t, l.register(t.Context()))
	require.Len(t, *told, 1)
	require.Contains(t, text((*told)[0]), "comes into this conversation any more")
}

func TestTheNewsOfAnotherPathGoesOverOnceWhileItWaits(t *testing.T) {
	t.Parallel()
	l, _ := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) { return pathRefused("path_too_old") })
	var puts []string
	var settle func(string)
	l.put = func(m Message, settled func(string)) { puts, settle = append(puts, m.ID), settled }
	for range 5 {
		require.NoError(t, l.register(t.Context()))
	}
	require.Len(t, puts, 1, "each refusal hands the same news over again")
	settle("plan_mode")
	require.NoError(t, l.register(t.Context()))
	require.Equal(t, []string{puts[0], puts[0]}, puts, "a refused news goes again")
	settle("")
	require.Empty(t, l.wants().News)
}

func TestAnotherConversationHearsNothingOfAnEarlierOnesPath(t *testing.T) {
	t.Parallel()
	for _, comesBack := range []bool{false, true} {
		t.Run(fmt.Sprintf("the earlier one comes back=%t", comesBack), func(t *testing.T) {
			t.Parallel()
			state, refused := t.TempDir(), true
			answer := func(string, map[string]any) (int, any) {
				if refused {
					return pathRefused("path_too_old")
				}
				return http.StatusOK, registeredAnswer()
			}
			l, _ := startLink(t, state, answer)
			require.NoError(t, l.register(t.Context()))
			require.Len(t, l.wants().News, 1)
			refused = false
			if comesBack {
				require.NoError(t, l.register(t.Context()))
			}
			require.NoError(t, l.change(func(a *asked) { a.Conversations = []string{ownSession, "session-0"} }))

			next, told := startLink(t, state, answer)
			require.Empty(t, next.wants().News)
			require.NoError(t, next.register(t.Context()))
			require.Empty(t, *told)
			refused = true
			require.NoError(t, next.register(t.Context()))
			require.Len(t, *told, 1)
		})
	}
}

func TestOtherRefusalsAreNotToldAsAnotherPath(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"path_unknown", "consumer_error", "not_requested", ""} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			l, told := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) { return pathRefused(reason) })
			l.elsewhere = time.Now().Add(-2 * elsewhereHolds)
			for range 2 {
				require.Error(t, l.register(t.Context()))
			}
			require.Empty(t, *told)
		})
	}
}

func startRefusedPod(t *testing.T, role string) (p *pod, moved *atomic.Bool, refused chan struct{}) {
	t.Helper()
	server := listenerservertest.Start(t)
	target, err := url.Parse(server.URL)
	require.NoError(t, err)
	proxy := httputil.NewSingleHostReverseProxy(target)
	moved, refused = new(atomic.Bool), make(chan struct{}, 100)
	moved.Store(true)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/interests/subscribe" || !moved.Load() {
			proxy.ServeHTTP(w, r)
			return
		}
		status, said := pathRefused("path_too_old")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(said)
		refused <- struct{}{}
	}))
	t.Cleanup(front.Close)
	return newPodAt(t, server, front.URL, role, http.NotFoundHandler(), func(*hub) {}), moved, refused
}

// The agent is idle, and its mail would be what wakes it.
func TestAnIdleAgentHearsThatItsMailIsOnAnotherPath(t *testing.T) {
	t.Parallel()
	p, moved, _ := startRefusedPod(t, "")
	p.awaitWaiting(t, 1)
	p.mu.Lock()
	turns, heard := p.turns, p.hub.texts[p.waiting[0]]
	p.mu.Unlock()
	require.Equal(t, 1, turns)
	require.Contains(t, heard, "install the plugin 9.9.9 or later")
	require.Empty(t, p.registered(t).SessionID)

	moved.Store(false)
	var said map[string]any
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team}}, &said))
	p.awaitWaiting(t, 2)
	p.send(t, 1)
	p.awaitWaiting(t, 3)
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Contains(t, p.hub.texts[p.waiting[1]], "Messages from Envoy come into this conversation again")
	require.Contains(t, p.hub.texts[p.waiting[2]], "message 1.")
}

func TestTheNewsOfAnotherPathWaitsForTheAgentsTask(t *testing.T) {
	t.Parallel()
	p, _, refused := startRefusedPod(t, legionsRole)
	quiet := func() {
		t.Helper()
		testwait.Receive(t, "the program to ask Envoy", refused)
		var said map[string]any
		require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team}}, &said))
		require.Contains(t, said["registration_error"], "path_too_old")
		for range 2 {
			testwait.Receive(t, "the program to ask Envoy again", refused)
		}
		_, waiting := p.texts()
		require.Empty(t, waiting, "the news takes the turn of the agent's task")
	}
	quiet()
	p.killProgram(t)
	for len(refused) > 0 {
		<-refused
	}
	file := Settings{StateDir: p.state}.askedFile()
	own, err := readAsked(file)
	require.NoError(t, err)
	one := news{ID: pathNews + "1", Text: "the news of an earlier start", Wakes: true}
	own.News, own.CutOff = []news{one}, one.ID
	require.NoError(t, own.save(file))
	p.startProgram(t)
	quiet()

	p.begin()
	p.awaitWaiting(t, 1)
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Equal(t, 1, p.turns)
	require.Equal(t, one.Text, p.hub.texts[p.waiting[0]])
}

func registeredAnswer(topics ...string) listenerwire.SubscribeResponse {
	return listenerwire.SubscribeResponse{Interest: listenerwire.Interest{Topics: topics}, Delivery: &listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: stream}}
}

func TestARefusedTopicLeavesTheOthers(t *testing.T) {
	t.Parallel()
	const private = "notifications.github.example.private.pr.7.>"
	l, told := startLink(t, t.TempDir(), func(_ string, body map[string]any) (int, any) {
		if topics, _ := body["topics"].([]any); slices.Contains(topics, any(private)) {
			return http.StatusForbidden, listenerwire.EdgeRefusal{Error: "no: " + strings.Repeat(private, 20), Reason: "repository_not_in_project", Refused: []string{private}}
		}
		return http.StatusOK, registeredAnswer(team)
	})
	answer, err := l.subscribe(t.Context(), []string{team, private})
	require.NoError(t, err)
	raw, err := json.Marshal(answer)
	require.NoError(t, err)
	require.JSONEq(t, `{"added":["`+team+`"],"already":[],"refused":[{"topic":"`+private+`","reason":"repository_not_in_project"}],"warnings":[]}`, string(raw))
	require.Empty(t, *told, "the answer said it already")

	require.NoError(t, l.change(func(a *asked) { a.Topics, a.Refused = append(a.Topics, private), nil }))
	require.NoError(t, l.register(t.Context()))
	require.Len(t, *told, 1)
	notice := (*told)[0]
	require.True(t, notice.Quiet)
	require.Contains(t, text(notice), private)
	require.Contains(t, text(notice), "repository_not_in_project")
	require.Equal(t, []string{team}, l.wants().Topics)
}

func TestTheAgentHearsWhoTookItsRole(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	p.begin()
	var said map[string]any
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "lead"}, &said))
	p.server.Register(t, "session-2", "another agent")
	p.server.Claim(t, "session-2", "lead")
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team}}, &said))
	p.awaitWaiting(t, 1)
	require.Empty(t, p.described(t).Role)
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Contains(t, p.hub.texts[p.waiting[0]], "This session does not have the role lead now, and the role's mail does not come here: lead is held by session session-2")
}

func TestALostRoleIsToldOnceAlsoAfterARestart(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	answer := func(path string, _ map[string]any) (int, any) {
		switch path {
		case "/v1/roles/lead":
			return http.StatusOK, listenerwire.RoleHolder{Role: "lead", Holder: "session-2"}
		case "/v1/roles/set":
			return http.StatusConflict, listenerwire.RoleRefusal{Error: "held", Holder: "session-2"}
		}
		return http.StatusOK, registeredAnswer()
	}
	l, told := startLink(t, state, answer)
	require.NoError(t, l.change(func(a *asked) { a.Role, a.Session = "lead", ownSession }))
	for range 2 {
		require.NoError(t, l.register(t.Context()))
	}
	require.Len(t, *told, 1)
	notice := (*told)[0]
	require.Contains(t, text(notice), "lead is held by session session-2")
	require.Empty(t, l.wants().Role)

	again, _ := startLink(t, state, answer)
	require.Equal(t, []news{{ID: notice.ID, Text: text(notice)}}, again.wants().News)
	again.put = func(_ Message, settled func(string)) { settled("") }
	again.say(again.wants().News[0])
	require.Empty(t, again.wants().News)
}

// The listener gave the role, and the program did not hear it: the earlier role stays.
func TestARoleWhoseAnswerIsLost(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, next string
		want       []string
	}{
		{"alone", "", []string{"first"}},
		{"then a third role", "third", []string{"third"}},
		{"then the same role again", "second", []string{"second"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var mu sync.Mutex
			held, lose := []string{"first"}, true
			l, _ := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
				mu.Lock()
				defer mu.Unlock()
				switch path {
				case "/v1/registry/" + ownSession:
					return http.StatusOK, listenerwire.SessionInfo{SessionID: ownSession, Roles: held}
				case "/v1/roles/set":
					role := body["role"].(string)
					held = append(without(held, []string{role}), role)
					if lose {
						lose = false
						panic(http.ErrAbortHandler)
					}
				case "/v1/interests/unsubscribe":
					for _, topic := range body["topics"].([]any) {
						held = without(held, []string{strings.TrimPrefix(topic.(string), contracts.RoleTopicPrefix)})
					}
					return http.StatusOK, listenerwire.UnsubscribeResponse{}
				default:
					if role, ok := strings.CutPrefix(path, "/v1/roles/"); ok {
						return http.StatusOK, listenerwire.RoleHolder{Role: role, Holder: ownSession, ClientInstanceID: ownInstance}
					}
				}
				return http.StatusOK, registeredAnswer()
			})
			require.NoError(t, l.change(func(a *asked) { a.Role, a.Session = "first", ownSession }))
			_, err := l.takeRole(t.Context(), "second")
			var failed *fault
			require.ErrorAs(t, err, &failed)
			require.Equal(t, "not_connected", failed.Code)
			require.Equal(t, "first", l.describe(t.Context()).Role)
			if row.next != "" {
				_, err = l.takeRole(t.Context(), row.next)
				require.NoError(t, err)
			}
			require.NoError(t, l.register(t.Context()))
			mu.Lock()
			defer mu.Unlock()
			require.Equal(t, row.want, held)
			require.Equal(t, row.want[0], l.wants().Role)
			require.Empty(t, l.wants().Leaving)
		})
	}
}

// Between the listener's yes and what is on the disk the program can end. Its next start gives the role back.
func TestARoleThatTheProgramDidNotSaveGoesBack(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	var said map[string]any
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "first"}, &said))
	p.killProgram(t)
	file := Settings{StateDir: p.state}.askedFile()
	was, err := readAsked(file)
	require.NoError(t, err)
	was.Leaving = append(was.Leaving, contracts.RoleTopicPrefix+"second")
	require.NoError(t, was.save(file))
	status, answer := p.call(t, http.MethodPost, "/v1/roles/set", listenerwire.RoleSetRequest{SessionID: hubSession, Role: "second", ClientInstanceID: was.Instance})
	require.Equal(t, http.StatusOK, status, "%s", answer)
	require.ElementsMatch(t, []string{"first", "second"}, p.registered(t).Roles)
	p.startProgram(t)
	testwait.Eventually(t, "the second role to go back", func() bool { return slices.Equal(p.registered(t).Roles, []string{"first"}) })
	require.Equal(t, "first", p.described(t).Role)
}

func TestTheIntentOfARoleIsOnTheDiskBeforeTheClaim(t *testing.T) {
	t.Parallel()
	var l *link
	var atClaim asked
	l, _ = startLink(t, t.TempDir(), func(path string, _ map[string]any) (int, any) {
		switch path {
		case "/v1/registry/" + ownSession:
			return http.StatusOK, listenerwire.SessionInfo{SessionID: ownSession}
		case "/v1/roles/set":
			atClaim, _ = readAsked(l.askedFile())
		}
		return http.StatusOK, registeredAnswer()
	})
	_, err := l.takeRole(t.Context(), "lead")
	require.NoError(t, err)
	require.Equal(t, []string{contracts.RoleTopicPrefix + "lead"}, atClaim.Leaving)
	saved, err := readAsked(l.askedFile())
	require.NoError(t, err)
	require.Equal(t, "lead", saved.Role)
	require.Empty(t, saved.Leaving)
}

// Legion's role stays, also when the agent asks for it again and then for another one.
func TestTheRoleThatLegionGaveStays(t *testing.T) {
	t.Parallel()
	p := startLegionsPod(t)
	for _, same := range []string{legionsRole, "_." + legionsRole} {
		var said map[string]any
		require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": same}, &said))
		require.Equal(t, legionsRole, said["role"])
		require.Equal(t, http.StatusConflict, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "other"}, &said))
		require.Equal(t, "role_fixed", said["code"])
	}
	require.Equal(t, []string{legionsRole}, p.registered(t).Roles)
	require.Equal(t, legionsRole, p.described(t).Role)
}

// The listener can give the role and yet not store that this conversation gets the messages of the one before it.
// Then it wants the same claim again. A claim names one conversation, and while the holder counts as alive, the
// listener gives the role only to a claim that names it.
func TestANewConversationNamesEachEarlierOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		earlier []string
		holder  string
		itself  bool
		want    []any
	}{
		{"which has the role", []string{"session-a"}, "session-a", false, []any{"session-a", "session-a"}},
		{"when the agent asks itself", []string{"session-a", "session-b"}, "session-b", true, []any{"session-b", "session-b", "session-a", "session-a"}},
		{"of two, and the last one has the role", []string{"session-a", "session-b"}, "session-b", false, []any{"session-b", "session-b", "session-a", "session-a"}},
		{"of two, and the last one never had the role", []string{"session-a", "session-b"}, "session-a", false, []any{"session-a", "session-b", "session-b", "session-a"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holder, tried := row.holder, map[any]bool{}
			var named []any
			l, _ := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
				switch path {
				case "/v1/roles/lead":
					return http.StatusOK, listenerwire.RoleHolder{Role: "lead", Holder: holder, ClientInstanceID: ownInstance}
				case "/v1/roles/set":
					previous := body["previous_session_id"]
					named = append(named, previous)
					if body["soft"] == true && holder != ownSession && holder != previous {
						return http.StatusConflict, listenerwire.RoleRefusal{Error: "held", Holder: holder}
					}
					holder = ownSession
					if !tried[previous] {
						tried[previous] = true
						return http.StatusServiceUnavailable, listenerwire.APIError{Error: "claim again", Code: listenerwire.CodeHandoverUnrecorded}
					}
				}
				return http.StatusOK, registeredAnswer()
			})
			require.NoError(t, l.change(func(a *asked) { a.Role, a.Conversations = "lead", append(row.earlier, a.Conversations...) }))
			if row.itself {
				_, err := l.takeRole(t.Context(), "lead")
				require.ErrorContains(t, err, "claim again")
				<-l.changed
				_, err = l.takeRole(t.Context(), "lead")
				require.NoError(t, err)
				require.Len(t, l.changed, 1, "the other one is named only at the next heartbeat")
			} else {
				require.ErrorContains(t, l.register(t.Context()), "claim again")
			}
			for range row.want {
				_ = l.register(t.Context())
			}
			require.NoError(t, l.register(t.Context()))
			require.Equal(t, row.want, named)
			require.Equal(t, ownSession, l.wants().Session)
			saved, err := readAsked(l.askedFile())
			require.NoError(t, err)
			require.Equal(t, []string{ownSession}, saved.Conversations)
		})
	}
}

// Only an agent with a copy of this one's directory has the same instance. A claim that named its session would take
// its role while it lives.
func TestAnotherAgentsSessionIsNotNamed(t *testing.T) {
	t.Parallel()
	var named []any
	l, _ := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
		switch path {
		case "/v1/roles/lead":
			return http.StatusOK, listenerwire.RoleHolder{Role: "lead", Holder: "session-2", ClientInstanceID: ownInstance}
		case "/v1/roles/set":
			named = append(named, body["previous_session_id"])
			return http.StatusConflict, listenerwire.RoleRefusal{Error: "held", Holder: "session-2"}
		}
		return http.StatusOK, registeredAnswer()
	})
	l.Role = "lead"
	for _, earlier := range [][]string{nil, {"session-0"}} {
		require.NoError(t, l.change(func(a *asked) { a.Conversations = append(earlier, a.Conversations...) }))
		require.ErrorContains(t, l.register(t.Context()), "lead is held")
	}
	require.Equal(t, []any{nil, "session-0"}, named)
}

func (p *pod) tell(t *testing.T, session, text string) {
	t.Helper()
	status, answer := p.call(t, http.MethodPost, "/v1/messages/send", listenerwire.SendRequest{
		TargetSession: session, MessageBody: listenerwire.MessageBody{Source: "agent", SourceSession: "session-2", Message: text},
	})
	require.Equal(t, http.StatusOK, status, "%s", answer)
}

func (p *pod) sendBoth(t *testing.T, role string) {
	t.Helper()
	p.tell(t, hubSession, "for the session")
	p.tellRole(t, role)
}

func podWithRole(t *testing.T, legions string) (*pod, string) {
	t.Helper()
	p := newPodAs(t, legions, http.NotFoundHandler(), (*hub).begin)
	testwait.Eventually(t, "the agent to be registered", func() bool { return p.registered(t).SessionID == hubSession })
	role := legions
	if role == "" {
		role = "lead"
		var said map[string]any
		require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": role}, &said))
	}
	p.awaitRole(t, role)
	testwait.Eventually(t, "the program to note that it has the role", func() bool {
		own, err := readAsked(Settings{StateDir: p.state}.askedFile())
		return err == nil && own.Session == hubSession
	})
	return p, role
}

// The program ended without a word. Messages come before the session's registration ends, and after it.
func TestEachStartBringsTheWaitingMessages(t *testing.T) {
	t.Parallel()
	for _, legions := range []string{"", legionsRole} {
		for _, ended := range []bool{false, true} {
			for _, next := range []bool{false, true} {
				t.Run(fmt.Sprintf("from Legion=%s, registration ended=%t, new conversation=%t", legions, ended, next), func(t *testing.T) {
					t.Parallel()
					p, role := podWithRole(t, legions)
					p.killProgram(t)
					p.sendBoth(t, role)
					want := []string{"for the role", "for the session"}
					if ended {
						p.server.EndSession(t, hubSession)
						require.Empty(t, p.holder(t, role).Holder)
						p.sendBoth(t, role)
						want = []string{"for the role", "for the role", "for the session", "for the session"}
					}
					if next {
						p.stop()
						p.startAs("conversation-2")
						p.begin()
					}
					p.startProgram(t)
					p.awaitRole(t, role)
					if next && !ended {
						p.server.EndSession(t, hubSession)
						status, answer := p.call(t, http.MethodPost, "/v1/roles/set", listenerwire.RoleSetRequest{SessionID: p.session, Role: role, Soft: true, ClientInstanceID: p.holder(t, role).ClientInstanceID})
						require.Equal(t, http.StatusOK, status, "%s", answer)
					}
					p.awaitWaiting(t, len(want))
					_, waiting := p.texts()
					slices.Sort(waiting)
					require.Equal(t, want, waiting)
				})
			}
		}
	}
}

// The second conversation ends in its first moments: before the program asked for the role, or after Envoy gave the
// role and did not store that the second one gets the messages of the first.
func TestAShortConversationLeavesNoMessageBehind(t *testing.T) {
	t.Parallel()
	const second, third = "conversation-2", "conversation-3"
	for _, claimed := range []bool{false, true} {
		t.Run(fmt.Sprintf("it had the role=%t", claimed), func(t *testing.T) {
			t.Parallel()
			p, role := podWithRole(t, legionsRole)
			p.killProgram(t)
			p.sendBoth(t, role)
			p.server.EndSession(t, hubSession)
			p.stop()
			p.startAs(second)
			p.startProgram(t)
			testwait.Eventually(t, "the second conversation to be listed", func() bool {
				status, _ := p.call(t, http.MethodGet, "/v1/registry/"+second, nil)
				return status == http.StatusOK
			})
			file := Settings{StateDir: p.state}.askedFile()
			noted, err := readAsked(file)
			require.NoError(t, err)
			require.Equal(t, []string{hubSession, second}, noted.Conversations, "the conversation was registered before it was noted")
			testwait.Eventually(t, "the registration of the second conversation to be answered", func() bool {
				var said map[string]any
				require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team}}, &said))
				return said["registration_error"] == nil
			})
			p.killProgram(t)
			p.tell(t, second, "for the second")
			own, err := readAsked(file)
			require.NoError(t, err)
			require.Equal(t, hubSession, own.Session, "the second conversation had the role already")
			again := listenerwire.RoleSetRequest{SessionID: second, Role: role, Soft: true, ClientInstanceID: own.Instance}
			if claimed {
				status, answer := p.call(t, http.MethodPost, "/v1/roles/set", again)
				require.Equal(t, http.StatusOK, status, "%s", answer)
			}
			p.stop()
			p.startAs(third)
			p.begin()
			p.startProgram(t)
			p.awaitRole(t, role)
			testwait.Eventually(t, "each earlier conversation to be named", func() bool {
				own, err := readAsked(file)
				return err == nil && slices.Equal(own.Conversations, []string{third})
			})
			p.server.EndSession(t, second)
			again.SessionID = third
			status, answer := p.call(t, http.MethodPost, "/v1/roles/set", again)
			require.Equal(t, http.StatusOK, status, "%s", answer)
			want := []string{"for the role", "for the second", "for the session"}
			p.awaitWaiting(t, len(want))
			_, waiting := p.texts()
			slices.Sort(waiting)
			require.Equal(t, want, waiting)
		})
	}
}

// The listener is killed and starts again while the program runs, or while the program is away too.
func TestTheRoleAndTheMessagesStayWhenTheListenerRestarts(t *testing.T) {
	t.Parallel()
	for _, legions := range []string{"", legionsRole} {
		for _, away := range []bool{false, true} {
			t.Run(fmt.Sprintf("from Legion=%s, the program away=%t", legions, away), func(t *testing.T) {
				t.Parallel()
				p, role := podWithRole(t, legions)
				if away {
					p.killProgram(t)
				}
				p.sendBoth(t, role)
				p.server.Restart(t)
				p.sendBoth(t, role)
				if away {
					p.startProgram(t)
				}
				p.awaitWaiting(t, 4)
				p.passes(t)
				require.Equal(t, role, p.described(t).Role)
				require.Equal(t, p.session, p.holder(t, role).Holder)
				_, waiting := p.texts()
				slices.Sort(waiting)
				require.Equal(t, []string{"for the role", "for the role", "for the session", "for the session"}, waiting)
			})
		}
	}
}

func TestUnsubscribeWhileTheListenerDoesNotAnswer(t *testing.T) {
	t.Parallel()
	const byPlugin = "notifications.team.plugin"
	away := true
	var left []any
	l, _ := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
		switch {
		case away:
			return http.StatusServiceUnavailable, listenerwire.APIError{Error: "away"}
		case path == "/v1/interests/unsubscribe":
			left = body["topics"].([]any)
			return http.StatusOK, listenerwire.UnsubscribeResponse{}
		}
		return http.StatusOK, registeredAnswer(byPlugin)
	})
	_, err := l.unsubscribe(t.Context(), nil)
	var failed *fault
	require.ErrorAs(t, err, &failed)
	require.Equal(t, "not_connected", failed.Code)
	require.Empty(t, l.wants().Leaving)

	answer, err := l.unsubscribe(t.Context(), []string{byPlugin})
	require.NoError(t, err)
	raw, err := json.Marshal(answer)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"removed":["`+byPlugin+`"],"kept":[],"registration_error":"`)
	away = false
	require.NoError(t, l.register(t.Context()))
	require.Equal(t, []any{byPlugin}, left)
}

// The listener stores "a.b.>" as two topics, and one of them can be a topic of its own.
func TestALeftTopicTakesNoOtherAlong(t *testing.T) {
	t.Parallel()
	const base = "notifications.team.pair"
	var left []any
	l, _ := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
		if path == "/v1/interests/unsubscribe" {
			left = body["topics"].([]any)
			return http.StatusOK, listenerwire.UnsubscribeResponse{}
		}
		return http.StatusOK, registeredAnswer(base, base+".>")
	})
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{base, base + ".>"} }))
	_, err := l.unsubscribe(t.Context(), []string{base + ".>"})
	require.NoError(t, err)
	require.Equal(t, []any{base + ".>"}, left)
	require.Equal(t, []string{base}, l.wants().Topics)

	left = nil
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{base, base + ".>"} }))
	_, err = l.unsubscribe(t.Context(), []string{base})
	require.NoError(t, err)
	require.Nil(t, left, "the listener was asked to take topics off")
	require.Equal(t, []string{base + ".>"}, l.wants().Topics)
	require.Empty(t, l.wants().Leaving)
}

// Another agent took the role, and the next heartbeat is far away.
func TestTheSessionDoesNotNameARoleThatItLost(t *testing.T) {
	t.Parallel()
	away := false
	l, _ := startLink(t, t.TempDir(), func(path string, _ map[string]any) (int, any) {
		if away {
			return http.StatusServiceUnavailable, listenerwire.APIError{Error: "away"}
		}
		return http.StatusOK, listenerwire.SessionInfo{SessionID: ownSession, Topics: []string{team}}
	})
	require.NoError(t, l.change(func(a *asked) { a.Role, a.Session = "lead", ownSession }))
	require.Empty(t, l.describe(t.Context()).Role)
	require.Len(t, l.changed, 1, "the agent hears of it only at the next heartbeat")

	away = true
	said := l.describe(t.Context())
	require.Equal(t, "lead", said.Role)
	require.False(t, said.Connected)
	require.Contains(t, said.RegistrationError, "away")
}

func TestARoleThatDoesNotGoBackYetIsNotReleased(t *testing.T) {
	t.Parallel()
	away := false
	l, _ := startLink(t, t.TempDir(), func(path string, _ map[string]any) (int, any) {
		if away {
			return http.StatusServiceUnavailable, listenerwire.APIError{Error: "away"}
		}
		away = path == "/v1/roles/set"
		return http.StatusOK, listenerwire.SessionInfo{SessionID: ownSession, Roles: []string{"first"}}
	})
	require.NoError(t, l.change(func(a *asked) { a.Role, a.Session = "first", ownSession }))
	answer, err := l.takeRole(t.Context(), "second")
	require.NoError(t, err)
	raw, err := json.Marshal(answer)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "released")
	require.Contains(t, string(raw), "the role first goes back as soon as Envoy answers")
	require.Len(t, l.changed, 1, "it goes back only at the next heartbeat")
}

func TestARemovedSubscriptionIsNotRegisteredAgain(t *testing.T) {
	t.Parallel()
	const issue = "notifications.dispatch.issue.INFRA-1.>"
	var left []any
	l, _ := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
		if path == "/v1/interests/unsubscribe" {
			left = body["topics"].([]any)
			return http.StatusOK, listenerwire.UnsubscribeResponse{}
		}
		return http.StatusOK, registeredAnswer()
	})
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{team, issue} }))
	i := startMail(t)
	i.cfg.Unfollowed = l.unfollowed
	payload, err := json.Marshal(map[string]any{
		"id": 1, "type": "subscription.removed", "issue_key": "INFRA-1", "actor": map[string]any{"kind": "user", "id": "ana@example.com"},
		"payload": map[string]any{"session_id": ownSession, "topics": []string{"notifications.dispatch.issue.INFRA-1", issue}},
	})
	require.NoError(t, err)
	i.Receive(frame(t, 1, listenerwire.Envelope{EventID: "e1", Source: "dispatch", Topic: "notifications.agent." + ownSession, Payload: string(payload)}))
	require.Equal(t, []string{team}, l.wants().Topics)
	i.mu.Lock()
	require.Len(t, i.put, 1)
	require.True(t, i.put[0].Quiet)
	i.mu.Unlock()
	require.Len(t, l.changed, 1, "the listener hears of it only at the next heartbeat")
	require.NoError(t, l.register(t.Context()))
	require.Equal(t, []any{"notifications.dispatch.issue.INFRA-1", issue}, left)
	require.Empty(t, l.wants().Leaving)
}

func TestBeforeTheAgentHasAConversation(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	at := &local{joined: make(chan struct{})}
	response := httptest.NewRecorder()
	stop()
	at.handle(func(context.Context, *link, *http.Request) (any, error) { return nil, errors.New("not reached") })(
		response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/session", nil))
	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	require.Contains(t, response.Body.String(), `"no_session"`)
}
