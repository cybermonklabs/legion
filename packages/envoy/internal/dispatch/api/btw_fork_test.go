package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/legionsession"
	"github.com/sjawhar/envoy/legionacp"
)

const c11Writer = "01a2b285-88ff-7899-9a69-abf06f23c420"

type c11ForkClient struct {
	legionsession.Client
	ask func(context.Context, uuid.UUID, legionsession.BTWQuestion) (legionacp.BTWResult, error)
}

func (c c11ForkClient) BTW(ctx context.Context, id uuid.UUID, q legionsession.BTWQuestion) (legionacp.BTWResult, error) {
	return c.ask(ctx, id, q)
}

func (c c11ForkClient) Close(context.Context, uuid.UUID, string) error {
	panic("dispatching a side question must not close the source")
}

func TestHarnessRegistrationMustNameItsOwnSession(t *testing.T) {
	for _, tc := range []struct {
		marker       string
		found, valid bool
	}{
		{"oh-my-pi", false, false},
		{"agentsession:broken", true, false},
		{"agentsession:" + uuid.NewString(), true, false},
		{"agentsession:" + c11Writer, true, true},
	} {
		id, found := harnessInstance(c11Writer, tc.marker)
		if found != tc.found || (id != uuid.Nil) != tc.valid {
			t.Errorf("marker %q identified %s, %v; want valid=%t and found=%t", tc.marker, id, found, tc.valid, tc.found)
		}
	}
}

func TestBTWAsksAFork(t *testing.T) {
	for _, tc := range []struct {
		name, reply        string
		forbidden, mention bool
	}{
		{"answer", "The isolated answer.", false, false},
		{"restricted_asker", operatorBTWText, true, false},
		{"comment_mention", "A reply to the comment.", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var envoySends atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					envoySends.Add(1)
					http.Error(w, "a harness BTW must not go over Envoy", http.StatusBadRequest)
					return
				}
				if r.URL.Path != "/v1/registry/"+c11Writer {
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"session_id": c11Writer, "title": "C11 writer", "state": "live",
					"client_instance_id": "agentsession:" + c11Writer, "capabilities": []string{"btw"},
				})
			}))
			t.Cleanup(listener.Close)
			handler, db, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, relay: true})
			called := make(chan legionsession.BTWQuestion, 3)
			served.deps.HarnessSessions = c11ForkClient{ask: func(_ context.Context, target uuid.UUID, q legionsession.BTWQuestion) (legionacp.BTWResult, error) {
				if target.String() != c11Writer {
					t.Errorf("the fork targeted %s, not the writer", target)
				}
				called <- q
				if tc.forbidden {
					return legionacp.BTWResult{}, legionsession.ErrForbidden
				}
				return legionacp.BTWResult{SessionID: uuid.NewString(), Code: "done", Answer: tc.reply, Seq: 9}, nil
			}}
			issue := createInteractionIssue(t, handler, "BTW", "Ask the harness writer", "before")
			var id, question, query string
			if tc.mention {
				post := createThreadComment(t, handler, issue.Key, map[string]any{
					"body": "[@writer](dispatch://agent/" + c11Writer + ") Where is the release note?", "delivery": "btw",
				}, "alice")
				id, question = post.ID, post.Body
				query = `select reply.body, reply.author->>'id'
					from comment_deliveries delivery join comments reply on reply.id=delivery.reply_id
					where delivery.comment_id=$1 and delivery.attempt=1`
			} else {
				post := createIssueMessage(t, handler, issue.Key, map[string]any{
					"body": "Where is the release note?", "target": "session:" + c11Writer, "delivery": "btw",
				}, "alice")
				id, question = post.ID, post.Body
				query = `select reply.body, reply.author->>'id'
					from message_deliveries delivery join messages reply on reply.id=delivery.reply_id
					where delivery.message_id=$1 and delivery.attempt=1`
			}
			select {
			case q := <-called:
				if q.ActingFor != "person:alice" || q.DeliveryID != "btw:"+id || q.Deadline != sideQuestionWait || q.Question != question {
					t.Fatalf("the relay sent the wrong question: %+v", q)
				}
			case <-t.Context().Done():
				t.Fatal("no BTW was sent to the harness")
			case <-time.After(5 * time.Second):
				t.Fatal("no BTW was sent to the harness")
			}
			if tc.mention {
				settledCommentDeliveries(t, db, id)
			} else {
				settledMessageDelivery(t, db, id, 1)
			}
			var body, author string
			if err := db.Pool.QueryRow(t.Context(), query, id).Scan(&body, &author); err != nil || body != tc.reply || author != c11Writer {
				t.Fatalf("the original delivery has reply %q by %q: %v", body, author, err)
			}
			if got := envoySends.Load(); got != 0 {
				t.Fatalf("the harness BTW reached Envoy %d times", got)
			}
		})
	}
}

func TestSideQuestionRoute(t *testing.T) {
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	token := "only-the-c11-session-can-ask"
	claims := liveNamedToken(caller.jkt)
	claims.Session = c11Writer
	rig.broker.Says(token, claims)
	request := func(id string) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/agents/"+id+"/side-question", token,
			map[string]any{"question": "Does it wait?", "schema": "yes_no", "deadline_ms": 2000}))
	}
	if got := request(c11Writer); got.Code != http.StatusServiceUnavailable {
		t.Fatalf("without a harness got %d: %s", got.Code, got.Body)
	}
	var questions []legionsession.BTWQuestion
	answer := "Yes, it waits on the person."
	timeout := false
	fork := uuid.New()
	rig.served.deps.HarnessSessions = c11ForkClient{ask: func(ctx context.Context, target uuid.UUID, q legionsession.BTWQuestion) (legionacp.BTWResult, error) {
		questions = append(questions, q)
		if target.String() != c11Writer {
			t.Errorf("question targeted %s", target)
		}
		if timeout {
			<-ctx.Done()
			return legionacp.BTWResult{}, ctx.Err()
		}
		return legionacp.BTWResult{SessionID: fork.String(), Code: "done", Answer: answer, Seq: 9}, nil
	}}
	if got := request(uuid.NewString()); got.Code != http.StatusForbidden || len(questions) != 0 {
		t.Fatalf("another session got %d and %d calls: %s", got.Code, len(questions), got.Body)
	}
	got := request(c11Writer)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"answer":"yes"`) || !strings.Contains(got.Body.String(), fork.String()) {
		t.Fatalf("yes/no answer = %d: %s", got.Code, got.Body)
	}
	if len(questions) != 1 || questions[0].ActingFor != "session:"+c11Writer ||
		!strings.HasSuffix(questions[0].Question, "Answer with one word: yes or no.") || questions[0].Deadline != 2*time.Second {
		t.Fatalf("the harness received %+v", questions)
	}
	answer = "maybe"
	if got := request(c11Writer); got.Code != http.StatusBadGateway || !strings.Contains(got.Body.String(), "SIDE_QUESTION_UNPARSED") || !strings.Contains(got.Body.String(), "maybe") {
		t.Fatalf("unparsed answer = %d: %s", got.Code, got.Body)
	}
	timeout = true
	began := time.Now()
	if got := request(c11Writer); got.Code != http.StatusGatewayTimeout || !strings.Contains(got.Body.String(), "SIDE_QUESTION_TIMEOUT") || time.Since(began) > 3*time.Second {
		t.Fatalf("timeout answer = %d after %v: %s", got.Code, time.Since(began), got.Body)
	}
}
