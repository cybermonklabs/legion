package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheAnswersRouteListsATakenDirectPostAndAMovedDirectMessage: v1 GET /agents/S/answers, its
// after read and its v2 row list a person's new direct post to S, which S took, and a person's
// moved direct message to S, whose attempt to S, copied with it, S had taken, each with its body,
// to the person and to a credential that names another session, as main lists a direct message
// (readableMessage). A reader that sends targeted_comments gets both as comments marked targeted. One
// that does not gets the moved message, which the base's message frame brought to S, as a message
// marked targeted, and the direct post, like a mention of S, as a comment with no mark.
// A flag value other than one true or false is 400 INVALID_QUERY on each read.
func TestTheAnswersRouteListsATakenDirectPostAndAMovedDirectMessage(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	cursor := decodeBody[displaymodel.SessionAnswersResponse](t,
		dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents/"+directSession+"/answers", nil, "alice")).Cursor
	if cursor == "" {
		t.Fatal("the first read answered no cursor")
	}

	postText := directText("A new direct post S takes.")
	post := rig.post(t, "v1", directSession, postText)
	if taken := rig.take(t, "v1", post, 1, directSession, nil); taken.Code != http.StatusOK {
		t.Fatalf("S's take of the direct post: status=%d body=%s", taken.Code, taken.Body.String())
	}

	movedText := directText("A base direct message S took.")
	moved := rig.carriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, "session:"+directSession, directSession, model.DeliveryStateSent, movedText)
	seedExec(t, rig.database, "the base's take of the moved message's attempt", `
		update message_deliveries set accepted_at = now(), accepted_as = 'user_turn' where message_id = $1`, moved)
	seedExec(t, rig.database, "the base's send receipt of the moved message's attempt", `
		with receipt as (
			insert into events (seq, type, actor, payload, notify, published_at)
			values (0, 'message.delivery', '{"kind":"user","id":"alice"}',
			        jsonb_build_object('message_id', $1::text, 'attempt', 1, 'delivery', 'steer', 'session_id', $2::text,
			                           'target', 'session:' || $2, 'state', 'sent'), false, now())
			returning id
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, state, settled_at, receipt_event_id)
		select 'message', $1::uuid, 'session:' || $2, 1, $2, 'direct', 'steer', $1::text || ':steer', 'sent', now(), id from receipt`,
		moved, directSession)
	mentionText := directText("An issue post sent to S.")
	mention := decodeMentionedComment(t, postMentionedComment(t, rig.handler, rig.issue, map[string]any{
		"body": mentionText, "mentions": []map[string]any{{"target": "session:" + directSession}},
	}))
	awaitIntentsSettled(t, rig.database, mention.ID)

	type shape struct {
		kind     string
		targeted bool
	}
	texts := map[string]string{post: postText, moved: movedText, mention.ID: mentionText}
	other := rig.sessionToken(strangerSession, false)
	for _, caller := range []struct {
		name string
		read func(t *testing.T, path string) *httptest.ResponseRecorder
	}{
		{"the person", func(t *testing.T, path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
		}},
		{"a credential that names another session", func(t *testing.T, path string) *httptest.ResponseRecorder {
			return rig.asSession(t, other, http.MethodGet, path, nil)
		}},
	} {
		flagged := map[string]shape{post: {model.SessionAnswerKindComment, true}, moved: {model.SessionAnswerKindComment, true}}
		unflagged := map[string]shape{post: {model.SessionAnswerKindComment, false}, moved: {model.SessionAnswerKindMessage, true}}
		if caller.name == "the person" {
			flagged[mention.ID] = shape{model.SessionAnswerKindComment, true}
			unflagged[mention.ID] = shape{model.SessionAnswerKindComment, false}
		}
		for _, read := range []string{"v1", "v1 after", "v2", "v1 with no flag", "v1 after with no flag", "v2 with no flag"} {
			t.Run(fmt.Sprintf("%s, %s", caller.name, read), func(t *testing.T) {
				query, want := url.Values{"targeted_comments": {"true"}}, flagged
				read, noFlag := strings.CutSuffix(read, " with no flag")
				if noFlag {
					query, want = url.Values{}, unflagged
				}
				path := "/api/v1/agents/" + directSession + "/answers"
				switch read {
				case "v1 after":
					query.Set("after", cursor)
				case "v2":
					path = "/api/v2/agents/" + directSession + "/answers"
				}
				path += "?" + query.Encode()
				response := caller.read(t, path)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
				}
				var items []displaymodel.SessionAnswerWithTrees
				switch read {
				case "v1":
					items = decodeBody[displaymodel.SessionAnswersResponse](t, response).Items
				case "v1 after":
					items = decodeBody[displaymodel.SessionAnswersChanges](t, response).Changed
				case "v2":
					items = decodeBody[sessionAnswersV2](t, response).Items
				}
				got := map[string]shape{}
				for _, item := range items {
					if _, seeded := want[item.ID]; !seeded {
						continue
					}
					got[item.ID] = shape{item.Kind, item.Targeted}
					if item.Text != texts[item.ID] {
						t.Errorf("%s comes with the text %q, want %q", item.ID, item.Text, texts[item.ID])
					}
				}
				if len(got) != len(want) {
					t.Fatalf("GET %s lists %v, want %v: %s", path, got, want, response.Body.String())
				}
				for id, wanted := range want {
					if got[id] != wanted {
						t.Errorf("GET %s gives %s as %+v, want %+v", path, id, got[id], wanted)
					}
				}
			})
		}
	}
	for _, path := range []string{
		"/api/v1/agents/" + directSession + "/answers?targeted_comments=yes",
		"/api/v1/agents/" + directSession + "/answers?" + url.Values{"after": {cursor}, "targeted_comments": {"yes"}}.Encode(),
		"/api/v2/agents/" + directSession + "/answers?targeted_comments=yes",
	} {
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusBadRequest || responseCode(t, response) != "INVALID_QUERY" {
			t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_QUERY", path, response.Code, response.Body.String())
		}
	}
}
