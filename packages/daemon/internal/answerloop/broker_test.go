package answerloop

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// brokerDispatch stands in front of the rig's Dispatch stand-in and holds each write to the two
// rules Dispatch holds a reply to. A token the broker issued proves one session of its own, and a
// body actor that names any other writer is 403 ACTOR_SESSION_MISMATCH
// (packages/envoy/internal/dispatch/api/server.go, bearerSessionActor); a token that proves no
// session, as the shared token, leaves the writer to the body. A reply to a delivery attempt
// (POST /api/v1/messages/{id}/reply, POST /api/v1/comments/{id}/reply) is taken only from the
// session the attempt went to, and is 403 REPLY_FORBIDDEN from any other (message_delivery.go,
// answerMessageDelivery; comment_delivery.go, replyComment). Every read, and every write both
// rules take, goes on to the stand-in, which records it; a refused write reaches nothing.
type brokerDispatch struct {
	*httptest.Server
	mu      sync.Mutex
	refused []string
}

// newBrokerDispatch puts a brokerDispatch in front of behind. proves maps each broker token to the
// session it proves, and attempt is the session every delivery attempt went to.
func newBrokerDispatch(t *testing.T, behind string, proves map[string]string, attempt string) *brokerDispatch {
	t.Helper()
	target, err := url.Parse(behind)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	b := &brokerDispatch{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			proxy.ServeHTTP(w, r)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("%s %s body: %v", r.Method, r.URL.Path, err)
		}
		var body struct {
			Actor *struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"actor"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("%s %s body: %v", r.Method, r.URL.Path, err)
		}
		writer := ""
		if body.Actor != nil && body.Actor.Kind == "session" {
			writer = body.Actor.ID
		}
		delivery := strings.HasSuffix(r.URL.Path, "/reply") &&
			(strings.HasPrefix(r.URL.Path, "/api/v1/messages/") || strings.HasPrefix(r.URL.Path, "/api/v1/comments/"))
		proven, broker := proves[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		switch {
		case broker && writer != proven:
			b.refuse(w, r, "ACTOR_SESSION_MISMATCH", fmt.Sprintf("the token proves %s, and the actor names %s", proven, writer))
			return
		case delivery && writer != attempt:
			b.refuse(w, r, "REPLY_FORBIDDEN", fmt.Sprintf("the attempt went to %s, and the reply is %s's", attempt, writer))
			return
		}
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(b.Close)
	return b
}

// refuse answers r 403 with Dispatch's code and keeps the refusal.
func (b *brokerDispatch) refuse(w http.ResponseWriter, r *http.Request, code, why string) {
	b.mu.Lock()
	b.refused = append(b.refused, fmt.Sprintf("%s %s: 403 %s (%s)", r.Method, r.URL.Path, code, why))
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": why})
}

// refusals are the writes refused so far, in order.
func (b *brokerDispatch) refusals() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.refused...)
}

// Under dispatch_token_broker the daemon holds one Dispatch credential of its own, its broker
// token, which proves legion-daemon:<project> alone, and its client writes as that session
// (dispatch.WritesAs). A stopped agent's answer still posts as that agent: Sami chose RFC 8693
// delegation over posting as the daemon (dispatch://INFRA-1484/ask/940ad5e6-d175-41d6-87dd-5922857edcb5),
// and dispatch://INFRA-7881 builds it. So each of the loop's four Dispatch replies (to a message's
// delivery, to a mention's delivery, on an ask's thread and in a comment thread) must be taken by
// a Dispatch that holds a broker token to its own session and a delivery's reply to the attempt's
// session, and stored as the agent's. Each reply is its stopped agent's one question on a rig of
// its own, since a reply the loop cannot post holds every later question of its conversation. The
// shared token, which proves no session, is the control: the same replies are taken as the
// agent's, so a refusal under the broker is the broker's rule and nothing else of the stand-in.
// On main the loop sends the daemon's broker token with the agent named in the body, Dispatch
// refuses each reply 403 ACTOR_SESSION_MISMATCH, which is no permanent refusal
// (dispatch.PermanentRefusal), so nothing is posted and the question waits to be posted again at
// every pass; config's answersOffUnderBroker keeps the loop off under the broker for that reason.
// When INFRA-7881 has the loop trade for the agent's delegation token, this test gains the broker
// the trade asks and the token it answers.
func TestUnderTheBrokerEachReplyIsTakenAsTheAgent(t *testing.T) {
	daemon := dispatch.DaemonSession("LEGION-9")
	routes := []struct {
		name    string
		handoff intake.Handoff
		path    string
	}{
		{name: "a message", handoff: messageHandoff("ses_tester", "m-1", 1, "Why?"), path: "/api/v1/messages/m-1/reply"},
		{name: "a mention", path: "/api/v1/comments/c-1/reply", handoff: dispatchHandoff("ses_tester", frame("comment.created", person, new("LEGION-9"),
			map[string]any{"id": "c-1", "issue_key": "LEGION-9", "body": "@tester why?"},
			map[string]any{"attempt": 2, "mode": "btw", "comment_id": "c-1", "target": "role:" + string(testerToken)}))},
		{name: "a reply on the agent's ask", path: "/api/v1/issues/LEGION-9/comments", handoff: dispatchHandoff("ses_tester", bare("comment.created", person,
			new("LEGION-9"), map[string]any{"id": "c-2", "issue_key": "LEGION-9", "body": "Why A?", "ask_id": askID}))},
		{name: "a reply in the agent's comment thread", handoff: threadReplyHandoff("ses_tester", "c-3", "Why B?"), path: "/api/v1/issues/LEGION-9/comments"},
	}
	for _, credential := range []struct {
		name    string
		token   string
		options []dispatch.Option
	}{
		{name: "the shared token, which proves no session", token: "shared-token"},
		{name: "the daemon's broker token, which proves legion-daemon:LEGION", token: "daemon-broker-token",
			options: []dispatch.Option{dispatch.WritesAs(daemon)}},
	} {
		for _, route := range routes {
			t.Run(credential.name+"/"+route.name, func(t *testing.T) {
				r := newRig(t)
				front := newBrokerDispatch(t, r.dispatch.URL, map[string]string{"daemon-broker-token": daemon}, "ses_tester")
				r.cfg.Dispatch = dispatch.New(front.URL, dispatch.BearerTransport(credential.token, nil), credential.options...)
				r.restart()
				r.conversation("ses_tester", testerToken, 0)
				r.receive(route.handoff)
				r.drain()
				if refused := front.refusals(); len(refused) > 0 {
					t.Errorf("Dispatch refused the reply %d times:\n%s", len(refused), strings.Join(refused, "\n"))
				}
				if q := r.only(); q.State != store.QuestionPosted {
					t.Errorf("question %s is %s; want posted", q.Identity, q.State)
				}
				posts := r.dispatch.posts()
				if len(posts) != 1 || posts[0].Path != route.path {
					t.Fatalf("Dispatch took %s; want one reply at POST %s", describe(posts), route.path)
				}
				if actor, _ := posts[0].Body["actor"].(map[string]any); actor["kind"] != "session" || actor["id"] != "ses_tester" {
					t.Errorf("the reply was taken as %v; want the stopped agent's session ses_tester", actor)
				}
			})
		}
	}
}
