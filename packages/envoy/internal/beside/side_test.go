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
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

// dispatched is a Dispatch that keeps what the program writes, and never takes a write that has refuses in it. writes
// holds each POST by its route, and every holds each PUT and POST by its method and route.
type dispatched struct {
	refuses string

	mu     sync.Mutex
	writes []string
	every  []string
}

func (d *dispatched) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		http.NotFound(w, r)
		return
	}
	body, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.every = append(d.every, r.Method+" "+r.URL.Path+" "+string(body))
	if r.Method == http.MethodPut {
		_, _ = io.WriteString(w, "{}")
		return
	}
	d.writes = append(d.writes, r.URL.Path+" "+string(body))
	if d.refuses != "" && strings.Contains(string(body), d.refuses) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"code":"CAP_EXCEEDED"}`)
		return
	}
	w.WriteHeader(http.StatusCreated)
	_, _ = io.WriteString(w, "{}")
}

func (d *dispatched) wrote() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.writes)
}

func (d *dispatched) all() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.every)
}

const self = `"actor":{"kind":"session","id":"` + hubSession + `"}`

func startErrandPod(t *testing.T, dispatch http.Handler, change func(*hub)) *pod {
	t.Helper()
	p := newPod(t, dispatch, change)
	testwait.Eventually(t, "the agent to be registered", func() bool { return p.registered(t).SessionID == hubSession })
	return p
}

func copies(h *hub) { h.forks = true }

func requireWrite(t *testing.T, want, got string) {
	t.Helper()
	wantRoute, wantBody, _ := strings.Cut(want, " ")
	route, body, _ := strings.Cut(got, " ")
	require.Equal(t, wantRoute, route)
	require.JSONEq(t, wantBody, body)
}

func requireCalls(t *testing.T, want, got []string) {
	t.Helper()
	require.Len(t, got, len(want), "%q", got)
	for i := range want {
		wantMethod, wantWrite, _ := strings.Cut(want[i], " ")
		method, write, _ := strings.Cut(got[i], " ")
		require.Equal(t, wantMethod, method)
		requireWrite(t, wantWrite, write)
	}
}

func TestASideQuestionIsAnsweredByACopy(t *testing.T) {
	t.Parallel()
	const answer = `"body":"On branch main.\n\nIt is clean."`
	comment := dispatchFrame(t, "mention, the API's send: PRIV's comment")
	commentID := readDispatchEvent(comment.Payload).Payload.ID
	post := dispatchFrame(t, "a direct post: the post that starts the session's conversation")
	postID := readDispatchEvent(post.Payload).Payload.ID
	for _, row := range []struct {
		name, asked string
		e           listenerwire.Envelope
		want        string
	}{
		{"a person's message", "Which branch is this?", fromPerson(t, "d1", "ana@example.com", "Which branch is this?"), "/api/v2/messages/d1/replies {" + self + `,"attempt":2,` + answer + "}"},
		{"a comment", "PRIV's comment", comment, "/api/v2/comments/" + commentID + "/replies {" + self + `,"attempt":2,"target":"session:` + hubSession + `",` + answer + "}"},
		{"a post to the session", "Look at the build.", post, "/api/v2/comments/" + postID + "/direct-replies {" + self + `,"attempt":2,` + answer + "}"},
	} {
		t.Run(row.name, func(t *testing.T) {
			dispatch := &dispatched{}
			p := startErrandPod(t, dispatch, copies)
			p.sendEvent(t, row.e, asDelivery("btw"))
			p.awaitConfirmed(t)
			require.Len(t, dispatch.wrote(), 1)
			requireWrite(t, row.want, dispatch.wrote()[0])
			p.mu.Lock()
			defer p.mu.Unlock()
			require.Zero(t, p.asked, "the question went into the conversation")
			require.Equal(t, []string{sideNote + row.asked}, p.questions)
		})
	}
}

// The listener refuses a side question to an agent that does not list this ability.
func TestOnlyAnAgentThatCopiesItsConversationIsAskedASideQuestion(t *testing.T) {
	t.Parallel()
	require.Contains(t, startErrandPod(t, http.NotFoundHandler(), copies).registered(t).Capabilities, "btw")
	require.NotContains(t, startPod(t, http.NotFoundHandler()).registered(t).Capabilities, "btw")
}

func TestTheTimeOfASideQuestionHoldsForAllItsTries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dispatch := &dispatched{}
		var tries []time.Time
		l := &link{
			Settings: Settings{Log: slog.New(slog.DiscardHandler), DispatchURL: "http://dispatch"},
			session:  hubSession,
			http:     &http.Client{Transport: served{dispatch}},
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
			require.LessOrEqual(t, try.Sub(tries[i]), longestWait, "no line says that the launcher takes errands again")
		}
		require.Len(t, dispatch.wrote(), 1)
		requireWrite(t, "/api/v2/messages/d1/replies {"+self+`,"attempt":1,"error":"the side question had no answer after 5m0s"}`, dispatch.wrote()[0])
	})
}

type served struct{ http.Handler }

func (s served) RoundTrip(r *http.Request) (*http.Response, error) {
	answer := httptest.NewRecorder()
	s.ServeHTTP(answer, r)
	return answer.Result(), nil
}

func TestTheAskerHearsWhyDispatchDoesNotTakeAnAnswer(t *testing.T) {
	t.Parallel()
	dispatch := &dispatched{refuses: `"body"`}
	p := startErrandPod(t, dispatch, copies)
	p.sendEvent(t, fromPerson(t, "d1", "ana@example.com", "Which branch is this?"), asDelivery("btw"))
	p.awaitConfirmed(t)
	require.Len(t, dispatch.wrote(), 2)
	requireWrite(t, "/api/v2/messages/d1/replies {"+self+`,"attempt":2,"error":"Dispatch does not take the answer: status 400: {\"code\":\"CAP_EXCEEDED\"}"}`, dispatch.wrote()[1])
}

func TestAnErrandWaitsWhileAdmissionIsClosed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, words, delivery, want string }{
		{"a side question", "Which branch is this?", "btw", "It is clean."},
		{"a command", "!git status", "steer", "On branch main"},
	} {
		t.Run(row.name, func(t *testing.T) {
			dispatch := &dispatched{}
			p := startErrandPod(t, dispatch, func(h *hub) {
				h.closed, h.forks = true, true
				h.shell = func() (any, *acp.RequestError) {
					return legionacp.ShellResult{Output: "On branch main\n", ExitCode: new(0), Ended: legionacp.ShellExit}, nil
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
			require.Len(t, dispatch.wrote(), 1)
			require.Contains(t, dispatch.wrote()[0], row.want)
			p.mu.Lock()
			defer p.mu.Unlock()
			require.Equal(t, 1, len(p.questions)+len(p.runs))
		})
	}
}

func TestAPersonsCommandRunsOnce(t *testing.T) {
	t.Parallel()
	dispatch := &dispatched{}
	busy := acp.NewRequestError(-32600, "busy", map[string]string{"reason": legionacp.ReasonShellBusy})
	refused := false
	p := startErrandPod(t, dispatch, func(h *hub) {
		h.shell = func() (any, *acp.RequestError) {
			if !refused {
				refused = true
				return nil, busy
			}
			return nil, nil
		}
	})
	p.sendEvent(t, fromPerson(t, "d1", "ana@example.com", "!git status"), asDelivery("steer"))
	testwait.Eventually(t, "the command to run", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.runs) == 1
	})
	require.Empty(t, dispatch.wrote())

	t.Log("the program dies while the command runs, and the next one gets the answer")
	p.killProgram(t)
	p.mu.Lock()
	p.ran["d1"] = legionacp.ShellResult{Output: "On branch main\n", ExitCode: new(1), Ended: legionacp.ShellExit}
	p.mu.Unlock()
	p.startProgram(t)
	p.awaitConfirmed(t)
	requireCalls(t, []string{
		"PUT /api/v2/messages/d1/deliveries/2/state {" + self + `,"state":"saved"}`,
		"POST /api/v2/messages/d1/replies {" + self + `,"attempt":2,"body":"!git status\n\n` + "```\\nOn branch main\\n```" + `\n\nThe command ended with exit status 1."}`,
	}, dispatch.all())
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Equal(t, []string{"d1 person:ana@example.com git status"}, p.runs)
	require.Zero(t, p.asked, "the command went into the conversation")
}

func TestDispatchHearsWhatBecameOfAPersonsMessage(t *testing.T) {
	t.Parallel()
	post := dispatchFrame(t, "a direct post: the post that starts the session's conversation")
	postID := readDispatchEvent(post.Payload).Payload.ID
	toThisSession := func(_, message, delivery map[string]any) {
		message["direct_session_id"], delivery["mode"], delivery["attempt"] = hubSession, "steer", 2
	}
	for _, row := range []struct {
		name    string
		e       listenerwire.Envelope
		change  func(event, message, delivery map[string]any)
		refused string
		want    string
	}{
		{"a message", fromPerson(t, "d1", "ana@example.com", "Please start."), asDelivery("steer"), "", "PUT /api/v2/messages/d1/deliveries/2/state {" + self + `,"state":"saved"}`},
		{"a post to the session", post, toThisSession, "", "PUT /api/v2/comments/" + postID + "/deliveries/2/state {" + self + `,"state":"saved"}`},
		{"a refused message", fromPerson(t, "d1", "ana@example.com", "/plan this"), asDelivery("steer"), "plan_mode",
			"POST /api/v2/messages/d1/replies {" + self + `,"attempt":2,"error":"it begins with /plan, and an agent of Legion does not go into plan mode. It does not go in when you send it again"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			dispatch := &dispatched{}
			p := startPod(t, dispatch)
			if row.refused != "" {
				p.mu.Lock()
				p.never["d1"] = row.refused
				p.mu.Unlock()
			}
			p.begin()
			p.sendEvent(t, row.e, row.change)
			if row.refused == "" {
				p.awaitWaiting(t, 1)
				p.save()
			}
			p.awaitConfirmed(t)
			requireCalls(t, []string{row.want}, dispatch.all())
		})
	}
}

func TestWhatRunsNoCommandGoesInAsWords(t *testing.T) {
	t.Parallel()
	shell := func(h *hub) {
		h.shell = func() (any, *acp.RequestError) { return legionacp.ShellResult{Ended: legionacp.ShellExit}, nil }
	}
	asCommand := func(_, message, _ map[string]any) { message["body"] = "!git status" }
	for _, row := range []struct {
		name, frame string
		change      func(*hub)
	}{
		{"a message to many sessions", "a broadcast's copy to the session", shell},
		{"a program with the person's login", "a message that an agent wrote with a person's login", shell},
		{"a launcher that runs no commands", personsMessage, func(*hub) {}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := startErrandPod(t, http.NotFoundHandler(), row.change)
			p.begin()
			p.sendEvent(t, dispatchFrame(t, row.frame), asCommand)
			testwait.Eventually(t, "the message to wait in the launcher", func() bool {
				p.mu.Lock()
				defer p.mu.Unlock()
				return len(p.waiting) == 1
			})
			p.mu.Lock()
			defer p.mu.Unlock()
			require.Empty(t, p.runs)
			require.Contains(t, p.hub.texts[p.waiting[0]], "!git status")
		})
	}
}

func TestTheCommandOfAText(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{"!printf hi": "printf hi", "!!printf hi": "!printf hi", "!   printf hi  ": "printf hi", " !printf hi": "", "!": "", "!\n": "", "Why?": ""} {
		require.Equal(t, want, commandOf(body), "the command of %q", body)
	}
}
