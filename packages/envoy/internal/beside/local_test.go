package beside

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

const team = "notifications.team.infra.all"

// ask is a request of the agent's envoy command. It waits while the program restarts, as the command does.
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
	// The agent takes the role over from the session that has it, as with today's plugins.
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "second"}, &said))
	require.Equal(t, "first", said["released"])
	require.Equal(t, []string{"second"}, p.registered(t).Roles)
	// The listener lists this one without its project.
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "_.infra-lead"}, &said))
	require.Equal(t, "infra-lead", said["role"])
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "second"}, &said))
	require.Equal(t, "infra-lead", said["released"])
	require.Equal(t, []string{"second"}, p.registered(t).Roles)
}

// The listener sees the earlier claim as alive for minutes, so to it the new program must be the same one.
func TestARoleHoldsAfterARestart(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	var said map[string]any
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "lead"}, &said))
	for _, conversation := range []string{hubSession, "conversation-2"} {
		p.killProgram(t)
		p.stop()
		p.startAs(conversation)
		p.startProgram(t)
		testwait.Eventually(t, "the program to be connected", func() bool { return p.described(t).Connected })
		// The answer comes after the registration, which claims the role again.
		require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team}}, &said))
		require.NotContains(t, said, "registration_error")
		require.Equal(t, "lead", p.described(t).Role, "the role is lost in %s", conversation)
		status, answer := p.call(t, http.MethodGet, "/v1/roles/lead", nil)
		require.Equal(t, http.StatusOK, status, "%s", answer)
		var holder listenerwire.RoleHolder
		require.NoError(t, json.Unmarshal(answer, &holder))
		require.Equal(t, conversation, holder.Holder)
	}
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
	for _, row := range []struct {
		path string
		body map[string]any
	}{
		{"/role", map[string]any{}},
		{"/subscribe", map[string]any{"topics": []string{}}},
		{"/unsubscribe", map[string]any{"topics": []string{""}}},
		{"/subscribe", map[string]any{"topics": []string{"not a topic"}}},
		{"/subscribe", map[string]any{"topics": []string{"a.>.b"}}},
		{"/subscribe", map[string]any{"topics": []string{team, "notifications.role.lead"}}},
		{"/subscribe", map[string]any{"topics": []string{team, contracts.AgentTopicPrefix + "another-session"}}},
	} {
		var said map[string]any
		require.Equal(t, http.StatusBadRequest, p.ask(t, http.MethodPost, row.path, row.body, &said), "%v", row)
		require.Equal(t, "invalid", said["code"], "%v", row)
	}
	require.Equal(t, []followed{{contracts.AgentTopicPrefix + hubSession, "registry"}}, p.described(t).Topics)
}

// startLink registers at a stand-in for the listener, where a test needs an answer that the real one
// gives only to a login with projects, or after another agent took a role.
func startLink(t *testing.T, state string, answer func(path string, body map[string]any) (int, any)) (*link, *[]Message) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		status, said := answer(r.URL.Path, body)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(said)
	}))
	t.Cleanup(server.Close)
	told := new([]Message)
	_, hub := testnats.Start(t)
	l := &link{
		forks:    func() bool { return false },
		Settings: Settings{ListenerURL: server.URL, StateDir: state, Log: slog.New(slog.DiscardHandler)}, session: ownSession,
		http: server.Client(), hub: testnats.Connect(t, hub), changed: make(chan struct{}, 1), sources: func() json.RawMessage { return nil },
		put: func(m Message, _ func(string)) { *told = append(*told, m) }, mail: NewMail(MailConfig{}),
	}
	var err error
	l.asked, err = readAsked(l.askedFile())
	require.NoError(t, err)
	l.asked.Instance = ownInstance
	return l, told
}

func registeredAnswer(topics ...string) listenerwire.SubscribeResponse {
	return listenerwire.SubscribeResponse{Interest: listenerwire.Interest{Topics: topics}, Delivery: &listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: stream}}
}

func TestARefusedTopicLeavesTheOthers(t *testing.T) {
	t.Parallel()
	const private = "notifications.github.example.private.pr.7.>"
	l, told := startLink(t, t.TempDir(), func(_ string, body map[string]any) (int, any) {
		if topics := body["topics"].([]any); slices.Contains(topics, any(private)) {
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
	require.Contains(t, p.hub.texts[p.waiting[0]], "This session no longer has the role lead, and the role's mail does not come here any more: lead is held by session session-2")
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

	// The program ended before the conversation had the news.
	again, _ := startLink(t, state, answer)
	require.Equal(t, []news{{notice.ID, text(notice)}}, again.wants().News)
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

// Envoy's plugin brought the messages in between. It took the topics out of the file and left its mark there.
func TestATopicThatTheAgentFollowedThroughItsPluginStays(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	p.killProgram(t)
	const own = "notifications.team.own.all"
	status, answer := p.call(t, http.MethodPost, "/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: hubSession, Dir: "/", Topics: []string{own}, Capabilities: abilities, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "1"},
	})
	require.Equal(t, http.StatusOK, status, "%s", answer)

	p.startProgram(t)

	require.Contains(t, p.registered(t).Topics, own)
	var said map[string]any
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "first"}, &said))
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "second"}, &said))
	require.Contains(t, p.registered(t).Topics, own)
	p.killProgram(t)
	p.startProgram(t)
	require.Contains(t, p.registered(t).Topics, own)
}

func TestATakenOverFileLeavesTheTopicsToTheListener(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	var said map[string]any
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "first"}, &said))
	const kept = "notifications.team.kept.all"
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team, kept}}, &said))
	p.killProgram(t)
	status, answer := p.call(t, http.MethodPost, "/v1/interests/unsubscribe", listenerwire.UnsubscribeRequest{SessionID: hubSession, Topics: []string{team}})
	require.Equal(t, http.StatusOK, status, "%s", answer)
	file := Settings{StateDir: p.state}.askedFile()
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(raw, &fields))
	delete(fields, "topics")
	fields["taken_over"] = true
	raw, err = json.Marshal(fields)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, raw, 0o600))

	p.startProgram(t)

	require.Equal(t, "first", p.described(t).Role)
	require.Contains(t, p.registered(t).Topics, kept)
	require.NotContains(t, p.registered(t).Topics, team)
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{"notifications.team.later.all"}}, &said))
	raw, err = os.ReadFile(file)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "taken_over")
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
	p := startPod(t, http.NotFoundHandler())
	status, answer := p.call(t, http.MethodPost, "/v1/roles/set", listenerwire.RoleSetRequest{SessionID: hubSession, Role: "infra-lead"})
	require.Equal(t, http.StatusOK, status, "%s", answer)
	for _, same := range []string{"infra-lead", "_.infra-lead"} {
		var said map[string]any
		require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": same}, &said))
		require.Equal(t, "infra-lead", said["role"])
		require.Equal(t, http.StatusConflict, p.ask(t, http.MethodPost, "/role", map[string]any{"role": "other"}, &said))
		require.Equal(t, "role_fixed", said["code"])
	}
	require.Equal(t, []string{"infra-lead"}, p.registered(t).Roles)
}

func TestANewConversationTakesTheRoleOver(t *testing.T) {
	t.Parallel()
	var previous any
	l, _ := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
		switch path {
		case "/v1/roles/lead":
			return http.StatusOK, listenerwire.RoleHolder{Role: "lead", Holder: "session-0"}
		case "/v1/roles/set":
			previous = body["previous_session_id"]
			return http.StatusOK, registeredAnswer()
		}
		return http.StatusOK, registeredAnswer()
	})
	require.NoError(t, l.change(func(a *asked) { a.Role, a.Session = "lead", "session-0" }))
	require.NoError(t, l.register(t.Context()))
	require.Equal(t, "session-0", previous)
	require.Equal(t, ownSession, l.wants().Session)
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

	// The other way round nothing is left to take off, and no topics would mean all of them.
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

func TestTheSessionNamesARoleThatCameWhileTheListenerAnswered(t *testing.T) {
	t.Parallel()
	var l *link
	l, _ = startLink(t, t.TempDir(), func(string, map[string]any) (int, any) {
		_ = l.change(func(a *asked) { a.Role = "second" })
		return http.StatusOK, listenerwire.SessionInfo{SessionID: ownSession, Roles: []string{"first"}}
	})
	require.NoError(t, l.change(func(a *asked) { a.Role, a.Session = "first", ownSession }))
	require.Equal(t, "second", l.describe(t.Context()).Role)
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
	reported, taken := make(chan map[string]any, 1), make(chan struct{})
	take := sync.OnceFunc(func() { close(taken) })
	t.Cleanup(take)
	l, _ := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
		switch path {
		case "/v1/interests/unsubscribe":
			left = body["topics"].([]any)
			return http.StatusOK, listenerwire.UnsubscribeResponse{}
		case "/api/v2/agents/" + ownSession + "/unsubscribe-requests/dispatch-1/report":
			reported <- body
			<-taken
			return http.StatusOK, nil
		}
		return http.StatusOK, registeredAnswer()
	})
	l.DispatchURL, l.last = l.ListenerURL, t.Context()
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{team, issue} }))
	i := startMail(t)
	i.cfg.Unfollowed, i.cfg.Left = l.unfollowed, l.left
	payload, err := json.Marshal(map[string]any{
		"id": 1, "type": "subscription.removed", "issue_key": "INFRA-1", "actor": map[string]any{"kind": "user", "id": "ana@example.com"},
		"payload": map[string]any{"session_id": ownSession, "topics": []string{"notifications.dispatch.issue.INFRA-1", issue}},
	})
	require.NoError(t, err)
	i.Receive(frame(t, 1, listenerwire.Envelope{EventID: "dispatch-1", Source: "dispatch", Topic: "notifications.agent." + ownSession, Payload: string(payload)}))
	require.Equal(t, []string{team}, l.wants().Topics)
	put := i.one()
	require.True(t, put.Quiet)
	require.Equal(t, map[string]any{"actor": map[string]any{"kind": "session", "id": ownSession}}, testwait.Receive(t, "Dispatch to hear that the subscription ended, before the agent reads the notice", reported))
	i.isSaved(put.ID)
	i.read(func() { require.NotContains(t, i.replies, "reply-1 done", "Dispatch has not taken the report") })
	take()
	testwait.Eventually(t, "the listener to hear that all is done", func() (done bool) {
		i.read(func() { done = slices.Contains(i.replies, "reply-1 done") })
		return done
	})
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
