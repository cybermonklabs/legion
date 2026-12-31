package beside

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

// dispatched is a Dispatch that knows some messages and keeps what the program writes.
type dispatched struct {
	// refuses is a part of the writes that it never takes, and slow is how long it needs for a write.
	refuses string
	slow    time.Duration

	mu     sync.Mutex
	known  []*StoredMessage
	writes []string
}

func (d *dispatched) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		body, _ := io.ReadAll(r.Body)
		select {
		case <-time.After(d.slow):
		case <-r.Context().Done():
			return
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		write := r.Method + " " + r.URL.Path + " " + string(body)
		if d.refuses != "" && strings.Contains(write, d.refuses) {
			d.writes = append(d.writes, write)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"code":"CAP_EXCEEDED"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/replies") && !slices.Contains(d.writes, write) {
			w.WriteHeader(http.StatusCreated)
		}
		d.writes = append(d.writes, write)
		_, _ = io.WriteString(w, "{}")
		return
	}
	for _, each := range d.known {
		if r.URL.Path == "/api/v1/messages/"+each.ID {
			_ = json.NewEncoder(w).Encode(map[string]any{"message": each, "replies": []any{}})
			return
		}
	}
	http.NotFound(w, r)
}

func (d *dispatched) wrote() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.writes)
}

func forHub(id, text string) *StoredMessage {
	m := stored(id, "ana@example.com", text)
	m.Target = new("session:" + hubSession)
	return m
}

// sendEvent stores one of Dispatch's events for the agent, with change made to the event.
func (p *pod) sendEvent(t *testing.T, e listenerwire.Envelope, change func(event map[string]any)) {
	t.Helper()
	var event map[string]any
	require.NoError(t, json.Unmarshal([]byte(e.Payload), &event))
	change(event)
	payload, err := json.Marshal(event)
	require.NoError(t, err)
	e.Payload, e.Topic = string(payload), "notifications.agent."+hubSession
	raw, err := json.Marshal(e)
	require.NoError(t, err)
	js, err := testnats.Connect(t, p.server.NATSURL()).JetStream()
	require.NoError(t, err)
	_, err = js.Publish(e.Topic, raw)
	require.NoError(t, err)
}

func asDelivery(mode string, more map[string]any) func(map[string]any) {
	return func(event map[string]any) {
		event["delivery"] = map[string]any{"mode": mode, "attempt": 2}
		for key, value := range more {
			event["delivery"].(map[string]any)[key] = value
		}
		if more != nil {
			event["type"] = "comment.created"
		}
	}
}

const self = `"actor":{"kind":"session","id":"` + hubSession + `"}`

func TestASideQuestionIsAnsweredByACopy(t *testing.T) {
	t.Parallel()
	const answer = `"body":"On branch main.\n\nIt is clean."`
	for _, row := range []struct {
		name    string
		noForks bool
		change  func(map[string]any)
		writer  string
		want    string
	}{
		{"a person's message", false, asDelivery("btw", nil), "person:ana@example.com", "POST /api/v2/messages/d1/replies {" + self + `,"attempt":2,` + answer + "}"},
		{"a comment", false, asDelivery("btw", map[string]any{"comment_id": "c1", "target": "role:builder"}), "", "POST /api/v2/comments/c1/replies {" + self + `,"attempt":2,"target":"role:builder",` + answer + "}"},
		{"an agent that has no copies", true, asDelivery("btw", nil), "", "POST /api/v2/messages/d1/replies {" + self + `,"attempt":2,"error":"this agent cannot answer a side question"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			dispatch := &dispatched{known: []*StoredMessage{forHub("d1", "Which branch is this?")}}
			p := startPodWith(t, dispatch, func(h *hub) { h.noForks = row.noForks })
			require.Equal(t, !row.noForks, slices.Contains(p.registered(t).Capabilities, "btw"))
			p.sendEvent(t, fromPerson(t, "d1", "ana@example.com", "Which branch is this?"), row.change)
			p.awaitConfirmed(t)
			require.Len(t, dispatch.wrote(), 1)
			wantWrite(t, row.want, dispatch.wrote()[0])
			p.mu.Lock()
			defer p.mu.Unlock()
			require.Zero(t, p.asked, "the question went into the conversation")
			if row.noForks {
				require.Empty(t, p.questions)
				return
			}
			require.Equal(t, []string{row.writer + ": " + sideNote + "Which branch is this?"}, p.questions)
		})
	}
}

func wantWrite(t *testing.T, want, got string) {
	t.Helper()
	wantRoute, wantBody, _ := strings.Cut(want, " {")
	route, body, _ := strings.Cut(got, " {")
	require.Equal(t, wantRoute, route)
	require.JSONEq(t, "{"+wantBody, "{"+body)
}

func TestTheTimeOfASideQuestionHoldsForAllItsTries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dispatch := &dispatched{}
		l := &link{
			Settings: Settings{Log: slog.New(slog.DiscardHandler), DispatchURL: "http://dispatch"},
			session:  hubSession, last: t.Context(),
			http: &http.Client{Transport: served{dispatch}},
			dial: func(context.Context) (io.ReadWriteCloser, error) {
				return nil, errors.New("the launcher is away")
			},
		}
		asked := time.Now()
		require.True(t, l.run(t.Context(), Errand{Text: "Which branch is this?", Reply: "messages/d1/replies", Attempt: 1}))
		require.Equal(t, questionMost, time.Since(asked))
		require.Len(t, dispatch.wrote(), 1)
		wantWrite(t, "POST /api/v2/messages/d1/replies {"+self+`,"attempt":1,"error":"the side question had no answer after 5m0s"}`, dispatch.wrote()[0])
	})
}

func TestTheAskerHearsWhyDispatchDoesNotTakeAnAnswer(t *testing.T) {
	t.Parallel()
	dispatch := &dispatched{known: []*StoredMessage{forHub("d1", "Which branch is this?")}, refuses: `"body"`}
	p := startPod(t, dispatch)
	p.sendEvent(t, fromPerson(t, "d1", "ana@example.com", "Which branch is this?"), asDelivery("btw", nil))
	p.awaitConfirmed(t)
	require.Len(t, dispatch.wrote(), 2)
	wantWrite(t, "POST /api/v2/messages/d1/replies {"+self+`,"attempt":2,"error":"Dispatch does not take the answer: status 400: {\"code\":\"CAP_EXCEEDED\"}"}`, dispatch.wrote()[1])
}

// served answers each request in place, without a connection.
type served struct{ http.Handler }

func (s served) RoundTrip(r *http.Request) (*http.Response, error) {
	answer := httptest.NewRecorder()
	s.ServeHTTP(answer, r)
	return answer.Result(), nil
}

func TestAPersonsCommandRunsOnce(t *testing.T) {
	t.Parallel()
	dispatch := &dispatched{known: []*StoredMessage{forHub("d1", "!git status")}}
	busy := acp.NewRequestError(-32600, "busy", map[string]string{"reason": "shell_busy"})
	refused := false
	p := startPodWith(t, dispatch, func(h *hub) {
		h.shell = func(int) (any, *acp.RequestError) {
			if !refused {
				refused = true
				return nil, busy
			}
			return nil, nil // it runs, and its answer comes later
		}
	})
	p.sendEvent(t, fromPerson(t, "d1", "ana@example.com", "!git status"), asDelivery("steer", nil))
	saved := "PUT /api/v2/messages/d1/deliveries/2/state {" + self + `,"state":"saved"}`
	testwait.Eventually(t, "Dispatch to hear that the command runs", func() bool { return len(dispatch.wrote()) == 1 })
	wantWrite(t, saved, dispatch.wrote()[0])

	p.killProgram(t)
	p.mu.Lock()
	p.ran["d1"] = map[string]any{"output": "On branch main\n", "exitCode": 1, "ended": "exit"}
	p.mu.Unlock()
	p.startProgram(t)
	p.awaitConfirmed(t)
	require.Len(t, dispatch.wrote(), 3)
	wantWrite(t, saved, dispatch.wrote()[1]) // a repeat, which writes nothing
	wantWrite(t, "POST /api/v2/messages/d1/replies {"+self+`,"attempt":2,"body":"!git status\n\n`+"```\\nOn branch main\\n```"+`\n\nThe command ended with exit status 1."}`, dispatch.wrote()[2])
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Equal(t, []string{"d1 person:ana@example.com git status"}, p.runs)
	require.Zero(t, p.asked, "the command went into the conversation")
}

func TestACommandThatNoPersonConfirmsGoesInAsWords(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	p.begin()
	p.sendEvent(t, fromPerson(t, "d1", "ana@example.com", "!git status"), asDelivery("steer", nil))
	p.awaitWaiting(t, 1)
	p.save()
	p.awaitConfirmed(t)
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Empty(t, p.runs)
	require.Contains(t, p.hub.texts["d1"], "!git status")
}

func TestTheCommandOfAText(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{"!printf hi": "printf hi", "!!printf hi": "!printf hi", "!   printf hi  ": "printf hi", " !printf hi": "", "!": "", "!\n": "", "Why?": ""} {
		require.Equal(t, want, commandOf(body), "the command of %q", body)
	}
}
