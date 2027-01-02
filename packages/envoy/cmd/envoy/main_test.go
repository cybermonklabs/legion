package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/stretchr/testify/require"
)

const thisSession = "session-1"

type asked struct{ login, request, body string }

// rig stands in for Envoy's program beside the agent, on its socket, and for the listener.
type rig struct {
	*envoy
	mu               sync.Mutex
	program, server  []asked
	answers          map[string]string
	refuses          map[string][]int
	code             string
	out, trouble, in bytes.Buffer
}

type loginOf string

func (l loginOf) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", string(l))
	return http.DefaultTransport.RoundTrip(r)
}

func (r *rig) serve(into *[]asked) http.HandlerFunc {
	return func(w http.ResponseWriter, q *http.Request) {
		body, _ := io.ReadAll(q.Body)
		r.mu.Lock()
		defer r.mu.Unlock()
		name := q.Method + " " + q.URL.Path
		*into = append(*into, asked{q.Header.Get("Authorization"), q.Method + " " + q.URL.RequestURI(), string(body)})
		if left := r.refuses[name]; len(left) > 0 {
			r.refuses[name] = left[1:]
			w.WriteHeader(left[0])
			_, _ = io.WriteString(w, `{"error":"not now","code":"`+r.code+`"}`)
			return
		}
		answer, known := r.answers[name]
		if !known {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, answer)
	}
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{code: "test", refuses: map[string][]int{}, answers: map[string]string{
		"GET /session": `{"session":"` + thisSession + `","title":"INFRA-12 implementer","machine_id":"pod-3","dir":"/work","role":"infra-lead","connected":true,"topics":[{"topic":"notifications.team.infra.all","source":"both"}],"refused":[{"topic":"notifications.team.other.all","reason":"not in the project"}]}`,
	}}
	socket := filepath.Join(t.TempDir(), "s")
	listener, err := new(net.ListenConfig).Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	program := &http.Server{Handler: r.serve(&r.program), ReadHeaderTimeout: time.Second}
	go func() { _ = program.Serve(listener) }()
	server := httptest.NewServer(r.serve(&r.server))
	t.Cleanup(func() { _ = program.Close(); server.Close() })
	r.envoy = &envoy{socket: socket, listener: server.URL, in: &r.in, out: &r.out, patience: 5 * time.Second, pause: time.Millisecond,
		login: func(session string) (http.RoundTripper, error) { return loginOf("login of " + session), nil }}
	return r
}

func (r *rig) call(ctx context.Context, line string) int {
	r.out.Reset()
	r.trouble.Reset()
	r.json = false
	return r.run(ctx, strings.Fields(line), &r.trouble)
}

func TestEachCommandAsksForWhatItSaysAndShowsTheAnswer(t *testing.T) {
	t.Parallel()
	const info = `{"session_id":"session-2","state":"live","machine_id":"pod-4","dir":"/work","title":"INFRA-13 tester","topics":["notifications.agent.session-2"],"roles":["infra-tester"],"last_seen":1798862885000}`
	for _, c := range []struct{ line, request, body, answer, shows string }{
		{"topic follow team.infra.all", "POST /subscribe", `{"topics":["team.infra.all"]}`, `{"added":["notifications.team.infra.all"],"already":[],"refused":[],"warnings":["slow"]}`, "Follows notifications.team.infra.all\nWarning: slow\n"},
		{"topic unfollow team.infra.all", "POST /unsubscribe", `{"topics":["team.infra.all"]}`, `{"removed":["notifications.team.infra.all"],"kept":[]}`, "No longer follows notifications.team.infra.all\n"},
		{"topic unfollow --all", "POST /unsubscribe", `{"topics":[]}`, `{"removed":[],"kept":["notifications.agent.session-1"]}`, "Stays, for it belongs to the agent or its role: notifications.agent.session-1\n"},
		{"role claim infra-lead", "POST /role", `{"role":"infra-lead"}`, `{"role":"infra-lead","released":"infra-helper","warnings":[]}`, "Has the role infra-lead\nGave back the role infra-helper\n"},
		{"inbox view --limit 2", "GET /inbox?limit=2", "", `{"messages":[{"id":"m1","at":"2026-12-30T05:01:12Z","from":"session-2","topic":"notifications.agent.session-1","text":"Use main.","state":"saved"}]}`, "2026-12-30T05:01:12Z from session-2 (notifications.agent.session-1, saved, message m1)\nUse main.\n\n"},
		{"topic list", "GET /session", "", "", "notifications.team.infra.all\nEnvoy refuses notifications.team.other.all: not in the project\n"},
		{"session view --self", "GET /session", "", "", "session: session-1\ntitle: INFRA-12 implementer\n"},
		{"session list --title INFRA-13 --limit 5", "GET /v1/sessions?include=unresponsive&limit=5&subagents=false&title=INFRA-13", "", "[" + info + "]", "session-2  live  last seen 2027-01-02T04:08:05Z  \"INFRA-13 tester\"  in /work on pod-4  roles: infra-tester\n"},
		{"session view session-2", "GET /v1/sessions?ids=session-2&include=unresponsive", "", "[" + info + "]", "topic: notifications.agent.session-2\n"},
		{"role view infra-tester", "GET /v1/roles/infra-tester?include=unresponsive", "", `{"role":"infra-tester","holder":"session-2","holder_state":"live","title":"INFRA-13 tester","dir":"/work","machine_id":"pod-4"}`, "infra-tester is held by session-2 (live)"},
		{"session send session-2 --message-file - --in-reply-to m1 --urgency high --expects-reply false --idempotency-key k1", "POST /v1/messages/send",
			`{"source":"agent","source_session":"session-1","message":"Is main green?","idempotency_key":"k1","in_reply_to":"m1","urgency":"high","expects_reply":false,"target_session":"session-2"}`,
			`{"event_id":"e1","recipient":"session-2","recipient_state":"live","state":"stopped"}`, "Sent message e1 to session-2.\nThe session is not connected now."},
		{"topic publish notifications.role.infra-tester --message-file - --keep false --idempotency-key k1", "POST /v1/messages/publish",
			`{"source":"agent","source_session":"session-1","message":"Is main green?","idempotency_key":"k1","topic":"notifications.role.infra-tester","keep":false}`,
			`{"event_id":"e1","holder":"session-2","holder_state":"live"}`, "Sent message e1 to notifications.role.infra-tester.\nThe role is held by session-2 (live).\n"},
	} {
		t.Run(c.line, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.in.WriteString("Is main green?")
			path, _, _ := strings.Cut(c.request, "?")
			if c.answer != "" {
				r.answers[path] = c.answer
			}
			require.Equal(t, 0, r.call(t.Context(), c.line), r.trouble.String())
			require.Contains(t, r.out.String(), c.shows)
			got := r.program
			if strings.Contains(path, "/v1/") {
				got = r.server
				require.Equal(t, "login of "+thisSession, got[0].login, "another session would speak")
			}
			require.Len(t, got, 1)
			require.Equal(t, c.request, got[0].request)
			if c.body == "" {
				require.Empty(t, got[0].body)
			} else {
				require.JSONEq(t, c.body, got[0].body)
			}
			r.in.WriteString("Is main green?")
			require.Equal(t, 0, r.call(t.Context(), c.line+" --json"), r.trouble.String())
			require.JSONEq(t, r.answers[path], r.out.String())
		})
	}
}

func TestAMessageWithoutAnAnswerGoesAgainAsTheSameMessage(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	const send = "POST /v1/messages/send"
	r.answers[send] = `{"event_id":"e1","recipient":"session-2","state":"connected"}`
	r.refuses[send] = []int{503, 502}
	r.in.WriteString("Is main green?")
	require.Equal(t, 0, r.call(t.Context(), "session send session-2 --message-file -"), r.trouble.String())
	keys := map[string]int{}
	for _, one := range r.server {
		var body struct {
			Key string `json:"idempotency_key"`
		}
		require.NoError(t, json.Unmarshal([]byte(one.body), &body))
		keys[body.Key]++
	}
	require.Len(t, keys, 1)
	require.Len(t, r.server, 3)

	r.refuses[send] = []int{503, 503, 503}
	r.in.WriteString("Is main green?")
	require.Equal(t, outcomeUnknown, r.call(t.Context(), "session send session-2 --message-file - --idempotency-key k1"))
	require.Contains(t, r.trouble.String(), "--idempotency-key k1")
	require.Empty(t, r.out.String())

	r.server, r.refuses[send] = nil, []int{503, 429}
	r.in.WriteString("Is main green?")
	require.Equal(t, outcomeUnknown, r.call(t.Context(), "session send session-2 --message-file - --idempotency-key k2"), "the first try may have gone")
	require.Contains(t, r.trouble.String(), "--idempotency-key k2")
	require.Len(t, r.server, 2)

	r.answers[send] = `{"event_id":"e1","recipient":"session-2","state":"connected","duplicate":true}`
	r.in.WriteString("Another text")
	require.Equal(t, 0, r.call(t.Context(), "session send session-2 --message-file - --idempotency-key k1"), r.trouble.String())
	require.Contains(t, r.out.String(), "sent nothing new")
}

func TestAMessageWaitsWhileEnvoyStoresNothing(t *testing.T) {
	t.Parallel()
	const send = "POST /v1/messages/send"
	for _, c := range []struct {
		name, code     string
		refuses, tries int
		sendWait       time.Duration
		exit           int
		says           string
	}{
		{"the message log takes messages again", "stream_full", 6, 7, time.Minute, 0, "Sent message e1 to session-2."},
		{"Envoy cannot say whether it stored the message", "maybe_stored", 6, 7, time.Minute, 0, "Sent message e1 to session-2."},
		{"the message log stays full", "stream_full", 9, sendTries, 0, failed, "not sent: Envoy stored nothing in 3 tries"},
		{"Envoy never says whether it stored the message", "maybe_stored", 9, sendTries, 0, outcomeUnknown, "may have been sent"},
		{"a failure that does not pass", "malformed_record", 9, sendTries, time.Minute, outcomeUnknown, "may have been sent"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.code, r.sendWait = c.code, c.sendWait
			r.answers[send] = `{"event_id":"e1","recipient":"session-2","state":"connected"}`
			for range c.refuses {
				r.refuses[send] = append(r.refuses[send], 503)
			}
			r.in.WriteString("Is main green?")
			require.Equal(t, c.exit, r.call(t.Context(), "session send session-2 --message-file -"), r.trouble.String())
			require.Contains(t, r.out.String()+r.trouble.String(), c.says)
			require.Len(t, r.server, c.tries)
			for _, one := range r.server {
				require.Equal(t, r.server[0].body, one.body, "each try is the same message under the same key")
			}
		})
	}
}

func TestAMessageToAnEnvoyThatIsNotThereIsNotSent(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	gone := httptest.NewServer(http.NotFoundHandler())
	r.listener = gone.URL
	gone.Close()
	r.sendWait = sendTryLimit + 50*time.Millisecond
	r.in.WriteString("Is main green?")
	require.Equal(t, failed, r.call(t.Context(), "session send session-2 --message-file -"))
	require.Contains(t, r.trouble.String(), "not sent: Envoy stored nothing")
}

type failedLogin struct {
	err   error
	tries int
}

func (l *failedLogin) RoundTrip(*http.Request) (*http.Response, error) {
	l.tries++
	return nil, l.err
}

func TestAMessageWhoseLoginFailsIsNotSent(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		err      error
		sendWait time.Duration
		tries    int
		says     string
	}{
		{"the broker refuses it for good", &cipherclient.RefusedError{Status: 400, Code: "invalid_grant"}, sendTryLimit + 50*time.Millisecond, 1, "the secrets broker refused"},
		{"its sign-in has ended", cipherclient.ErrSignInEnded, sendTryLimit + 50*time.Millisecond, 1, "no longer honours this sign-in"},
		{"the broker refuses it for now", &cipherclient.RefusedError{Status: 400, Code: "use_dpop_nonce"}, 0, sendTries, "not sent: Envoy stored nothing in 3 tries"},
		{"the broker has an outage", &cipherclient.UnavailableError{Status: 503}, 0, sendTries, "not sent: Envoy stored nothing in 3 tries"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, login := newRig(t), &failedLogin{err: c.err}
			r.sendWait = c.sendWait
			r.login = func(string) (http.RoundTripper, error) { return login, nil }
			r.in.WriteString("Is main green?")
			require.Equal(t, failed, r.call(t.Context(), "session send session-2 --message-file -"), r.trouble.String())
			require.Contains(t, r.trouble.String(), c.says)
			require.NotContains(t, r.trouble.String(), "may have been sent")
			require.Equal(t, c.tries, login.tries)
			require.Empty(t, r.server)
		})
	}
}

func TestTheLoginGoesToNoOtherHost(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	elsewhere := r.listener
	r.answers["GET /v1/roles/lead"] = `{"role":"lead","holder":"session-2"}`
	here := httptest.NewServer(http.RedirectHandler(elsewhere+"/v1/roles/lead", http.StatusTemporaryRedirect))
	t.Cleanup(here.Close)
	require.Equal(t, 0, r.call(t.Context(), "role view lead"), r.trouble.String())
	r.listener, r.server = here.URL, nil
	require.Equal(t, failed, r.call(t.Context(), "role view lead"))
	require.Empty(t, r.server)
}

func TestARefusalIsShownInItsOwnWordsAndNotTriedAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for line, name := range map[string]string{
		"session send session-2 --message-file -": "POST /v1/messages/send", "role claim other": "POST /role", "role view nobody": "GET /v1/roles/nobody",
	} {
		r.refuses[name] = []int{404, 404}
		r.in.WriteString("Is main green?")
		require.Equal(t, failed, r.call(t.Context(), line), line)
		require.Contains(t, r.trouble.String(), "not now", line)
		require.Len(t, r.refuses[name], 1, line)
	}
}

func TestACommandWaitsWhileEnvoysProgramStartsAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	there := r.socket
	r.socket = filepath.Join(t.TempDir(), "s")
	r.patience = 50 * time.Millisecond
	require.Equal(t, failed, r.call(t.Context(), "topic list"))
	require.Contains(t, r.trouble.String(), "does not answer")
	r.patience = 30 * time.Second
	listener, calls := r.socket, make(chan int, 1)
	go func() { calls <- r.call(t.Context(), "topic list") }()
	time.Sleep(20 * time.Millisecond)
	late, err := new(net.ListenConfig).Listen(t.Context(), "unix", listener)
	require.NoError(t, err)
	server := &http.Server{Handler: r.serve(&r.program), ReadHeaderTimeout: time.Second}
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(late) }()
	require.Equal(t, 0, <-calls, r.trouble.String())

	r.socket = ""
	require.Equal(t, failed, r.call(t.Context(), "topic list"))
	require.Contains(t, r.trouble.String(), "ENVOY_AGENT_SOCKET")
	r.socket = there
}

func TestTheHelpNamesEachCommandAndAWrongCallIsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	require.Equal(t, 0, r.call(t.Context(), ""))
	all := r.out.String()
	for _, c := range commands {
		require.Contains(t, all, c.name)
		require.Equal(t, 0, r.call(t.Context(), c.name+" --help"), c.name)
		require.Contains(t, r.out.String(), "Usage: envoy "+c.name)
		require.Contains(t, r.out.String(), "--json")
	}
	for _, line := range []string{"session", "session drop", "session send", "session send a", "session send a b --message-file -", "session send a --message-file /there/is/none",
		"session send a --message-file - --urgency now", "session list more", "session list --limit 0", "session view", "topic follow", "topic unfollow", "topic publish", "role claim", "inbox view --limit 51", "topic list --what"} {
		require.Equal(t, wrongUse, r.call(t.Context(), line), line)
		require.NotEmpty(t, r.trouble.String())
		require.Empty(t, r.out.String())
	}
	require.Empty(t, append(r.program, r.server...), fmt.Sprintf("a wrong call asked for %v %v", r.program, r.server))
}
