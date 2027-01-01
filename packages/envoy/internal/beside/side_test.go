package beside

import (
	"context"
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
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

type dispatched struct {
	refuses string
	slow    time.Duration

	mu     sync.Mutex
	begun  int
	writes []string
}

func (d *dispatched) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		body, _ := io.ReadAll(r.Body)
		d.mu.Lock()
		d.begun++
		d.mu.Unlock()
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
	http.NotFound(w, r)
}

func (d *dispatched) wrote() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.writes)
}

const self = `"actor":{"kind":"session","id":"` + hubSession + `"}`

func TestASideQuestionIsAnsweredByACopy(t *testing.T) {
	t.Parallel()
	const answer = `"body":"On branch main.\n\nIt is clean."`
	message := fromPerson(t, "d1", "ana@example.com", "Which branch is this?")
	comment := dispatchFrame(t, "mention, the API's send: PRIV's comment")
	commentID := readDispatchEvent(comment.Payload).Payload.ID
	post := changed(t, dispatchFrame(t, "a direct post: a reply in the conversation"), func(_, comment, _ map[string]any) {
		comment["direct_session_id"] = hubSession
	})
	postID := readDispatchEvent(post.Payload).Payload.ID
	for _, row := range []struct {
		name  string
		e     listenerwire.Envelope
		asked string
		want  string
	}{
		{"a person's message", message, "person:ana@example.com: " + sideNote + "Which branch is this?", "POST /api/v2/messages/d1/replies {" + self + `,"attempt":2,` + answer + "}"},
		{"a comment", comment, ": " + sideNote + "PRIV's comment", "POST /api/v2/comments/" + commentID + "/replies {" + self + `,"attempt":2,"target":"session:` + hubSession + `",` + answer + "}"},
		{"a direct post", post, "person:alice: " + sideNote + "Look at the build.", "POST /api/v2/comments/" + postID + "/direct-replies {" + self + `,"attempt":2,` + answer + "}"},
	} {
		t.Run(row.name, func(t *testing.T) {
			dispatch := &dispatched{}
			p := startPod(t, dispatch)
			p.sendEvent(t, row.e, asDelivery("btw"))
			p.awaitConfirmed(t)
			require.Len(t, dispatch.wrote(), 1)
			wantWrite(t, row.want, dispatch.wrote()[0])
			p.mu.Lock()
			defer p.mu.Unlock()
			require.Zero(t, p.asked, "the question went into the conversation")
			require.Equal(t, []string{row.asked}, p.questions)
		})
	}
}

// The listener refuses a side question to an agent that does not list this ability.
func TestAnAgentWithoutCopiesIsAskedNoSideQuestion(t *testing.T) {
	t.Parallel()
	require.Contains(t, startPod(t, http.NotFoundHandler()).registered(t).Capabilities, "btw")
	require.NotContains(t, startPodWith(t, http.NotFoundHandler(), func(h *hub) { h.noForks = true }).registered(t).Capabilities, "btw")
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
		var tries []time.Time
		l := &link{
			Settings: Settings{Log: slog.New(slog.DiscardHandler), DispatchURL: "http://dispatch"},
			session:  hubSession, last: t.Context(),
			http: &http.Client{Transport: served{dispatch}},
			dial: func(context.Context) (io.ReadWriteCloser, error) {
				tries = append(tries, time.Now())
				return nil, errors.New("the launcher is away")
			},
		}
		asked := time.Now()
		require.True(t, l.run(t.Context(), Errand{Text: "Which branch is this?", Reply: "messages/d1/replies", Attempt: 1}))
		require.Equal(t, questionMost, time.Since(asked))
		require.Greater(t, len(tries), 10)
		for i, try := range tries[1:] {
			require.LessOrEqual(t, try.Sub(tries[i]), 5*time.Second, "no line says that the launcher takes errands again")
		}
		require.Len(t, dispatch.wrote(), 1)
		wantWrite(t, "POST /api/v2/messages/d1/replies {"+self+`,"attempt":1,"error":"the side question had no answer after 5m0s"}`, dispatch.wrote()[0])
	})
}

func TestTheAskerHearsWhyDispatchDoesNotTakeAnAnswer(t *testing.T) {
	t.Parallel()
	dispatch := &dispatched{refuses: `"body"`}
	p := startPod(t, dispatch)
	p.sendEvent(t, fromPerson(t, "d1", "ana@example.com", "Which branch is this?"), asDelivery("btw"))
	p.awaitConfirmed(t)
	require.Len(t, dispatch.wrote(), 2)
	wantWrite(t, "POST /api/v2/messages/d1/replies {"+self+`,"attempt":2,"error":"Dispatch does not take the answer: status 400: {\"code\":\"CAP_EXCEEDED\"}"}`, dispatch.wrote()[1])
}

type served struct{ http.Handler }

func (s served) RoundTrip(r *http.Request) (*http.Response, error) {
	answer := httptest.NewRecorder()
	s.ServeHTTP(answer, r)
	return answer.Result(), nil
}

func TestAnErrandWaitsWhileAdmissionIsClosed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, words, delivery, want string }{
		{"a side question", "Which branch is this?", "btw", "It is clean."},
		{"a command", "!git status", "steer", "On branch main"},
	} {
		t.Run(row.name, func(t *testing.T) {
			dispatch := &dispatched{}
			p := startPodWith(t, dispatch, func(h *hub) {
				h.closed = true
				h.shell = func(int) (any, *acp.RequestError) {
					return map[string]any{"output": "On branch main\n", "exitCode": 0, "ended": "exit"}, nil
				}
			})
			p.sendEvent(t, fromPerson(t, "d1", "ana@example.com", row.words), asDelivery(row.delivery))
			testwait.Eventually(t, "the launcher to refuse it twice", func() bool {
				p.mu.Lock()
				defer p.mu.Unlock()
				return p.turnedAway == 2
			})
			require.Empty(t, dispatch.wrote(), "the asker heard of it")
			p.mu.Lock()
			p.closed = false
			p.mu.Unlock()
			p.awaitConfirmed(t)
			wrote := dispatch.wrote()
			require.Contains(t, wrote[len(wrote)-1], row.want)
			p.mu.Lock()
			defer p.mu.Unlock()
			require.Equal(t, 1, len(p.questions)+len(p.runs))
		})
	}
}

func TestAPersonsCommandRunsOnce(t *testing.T) {
	t.Parallel()
	dispatch := &dispatched{}
	busy := acp.NewRequestError(-32600, "busy", map[string]string{"reason": "shell_busy"})
	refused := false
	p := startPodWith(t, dispatch, func(h *hub) {
		h.shell = func(int) (any, *acp.RequestError) {
			if !refused {
				refused = true
				return nil, busy
			}
			return nil, nil
		}
	})
	p.sendEvent(t, fromPerson(t, "d1", "ana@example.com", "!git status"), asDelivery("steer"))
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
	wantWrite(t, saved, dispatch.wrote()[1])
	wantWrite(t, "POST /api/v2/messages/d1/replies {"+self+`,"attempt":2,"body":"!git status\n\n`+"```\\nOn branch main\\n```"+`\n\nThe command ended with exit status 1."}`, dispatch.wrote()[2])
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Equal(t, []string{"d1 person:ana@example.com git status"}, p.runs)
	require.Zero(t, p.asked, "the command went into the conversation")
}

func TestACommandToManySessionsGoesInAsWords(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	p.begin()
	p.sendEvent(t, dispatchFrame(t, "a broadcast's copy to the session"), func(_, message, _ map[string]any) { message["body"] = "!git status" })
	p.awaitWaiting(t, 1)
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Empty(t, p.runs)
	require.Empty(t, p.writers[p.waiting[0]])
	require.Contains(t, p.hub.texts[p.waiting[0]], "!git status")
}

func TestTheCommandOfAText(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{"!printf hi": "printf hi", "!!printf hi": "!printf hi", "!   printf hi  ": "printf hi", " !printf hi": "", "!": "", "!\n": "", "Why?": ""} {
		require.Equal(t, want, commandOf(body), "the command of %q", body)
	}
}
