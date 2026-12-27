package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	commentPath = "comments"
	messagePath = "messages"
)

func markedComment(t *testing.T, rig *inventoryRig, mode string, targets ...string) string {
	t.Helper()
	mentions := make([]map[string]any, len(targets))
	for index, target := range targets {
		mentions[index] = map[string]any{"target": target}
	}
	return writtenPostID(t, "a comment with mentions", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
		map[string]any{"body": "Please review the plan.", "delivery": mode, "mentions": mentions}, "alice"), http.StatusCreated)
}

func pressRetry(t *testing.T, rig *inventoryRig, route, post, mode string) int {
	t.Helper()
	return retriedAttempt(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/"+route+"/"+post+"/deliveries",
		map[string]any{"delivery": mode}, "alice"))
}

func retriedAttempt(t *testing.T, retried *httptest.ResponseRecorder) int {
	t.Helper()
	if retried.Code != http.StatusCreated {
		t.Fatalf("the Retry: status=%d body=%s, want 201", retried.Code, retried.Body.String())
	}
	return decodeBody[struct {
		Attempt int `json:"attempt"`
	}](t, retried).Attempt
}

func answerAttempt(t *testing.T, rig *inventoryRig, route, post, session string, attempt int, answer map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"actor": map[string]any{"kind": "session", "id": session}, "attempt": attempt}
	for name, value := range answer {
		body[name] = value
	}
	return bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/"+route+"/"+post+"/reply", body)
}

func editBody(t *testing.T, rig *inventoryRig, post, body string) {
	t.Helper()
	if edited := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+post, map[string]any{"body": body}, "alice"); edited.Code != http.StatusOK {
		t.Fatalf("edit %s: status=%d body=%s, want 200", post, edited.Code, edited.Body.String())
	}
}

func failFirstAttempts(t *testing.T, rig *inventoryRig, post string, targets int64) {
	t.Helper()
	execRows(t, rig.database, targets, `update comment_deliveries set state = 'failed', error = 'refused' where comment_id = $1 and attempt = 1`, post)
	execRows(t, rig.database, targets, `update delivery_intents set state = 'failed', settled_at = now() where post_id = $1 and attempt = 1`, post)
}

func sendFacts(t *testing.T, database *store.Store, post, target string, attempt int) string {
	t.Helper()
	return readText(t, database, `
		select format('version %s, retry %s, unknown %s', case when text_version_set then coalesce(text_version::text, 'none') else 'unset' end,
		              coalesce(person_retry, false)::text, coalesce(unknown_result, false)::text)
		from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3
	`, post, target, attempt)
}

type wantedSend struct {
	post, target, mode string
	attempt            int
	event              int64
	version            string
	retry              bool
	number             *int
}

func (w wantedSend) delivery() contracts.DispatchCommentDelivery {
	eventKey := fmt.Sprintf("dispatch-%d", w.event)
	delivery := contracts.DispatchCommentDelivery{
		Attempt: w.attempt, Mode: w.mode, CommentID: w.post, Target: w.target, EventKey: eventKey,
		EventID: markTuple("dispatch-comment:v1:", `["%s","%s",%d,"%s","%s"]`, w.post, w.target, w.attempt, w.mode, w.version),
	}
	if w.retry {
		number := "null"
		if w.number != nil {
			number = fmt.Sprint(*w.number)
		}
		delivery.Retry, delivery.RetryNumber = true, w.number
		delivery.RetryKey = markTuple("dispatch-retry:v1:", `["%s","%s","%s","%s",%s]`, eventKey, w.target, w.mode, w.version, number)
	}
	return delivery
}

func deliveriesOf(frames []sessionFrame) []contracts.DispatchCommentDelivery {
	deliveries := make([]contracts.DispatchCommentDelivery, len(frames))
	for index, frame := range frames {
		deliveries[index] = frame.Delivery
	}
	return deliveries
}

func requireDeliveries(t *testing.T, what string, frames []sessionFrame, want ...wantedSend) {
	t.Helper()
	wanted := make([]contracts.DispatchCommentDelivery, len(want))
	for index, send := range want {
		wanted[index] = send.delivery()
	}
	if got := asJSON(t, deliveriesOf(frames)); got != asJSON(t, wanted) {
		t.Errorf("%s: the listener was sent the delivery parts\n  %s\nwant\n  %s", what, got, asJSON(t, wanted))
	}
}

func answersMaybeStored(path string, _ []byte) (int, any) {
	if path != "/v1/messages/send" {
		return 0, nil
	}
	return http.StatusServiceUnavailable, map[string]any{"error": "the send may be stored", "code": listenerwire.CodeMaybeStored}
}

func losesItsAnswer(path string, _ []byte) (int, any) {
	if path != "/v1/messages/send" {
		return 0, nil
	}
	panic(http.ErrAbortHandler)
}

func holdsEachSend() func(string, []byte) (int, any) {
	var mu sync.Mutex
	held := map[string]string{}
	return func(path string, body []byte) (int, any) {
		var send listenerwire.SendRequest
		var frame sessionFrame
		if path != "/v1/messages/send" || json.Unmarshal(body, &send) != nil || send.Payload == nil ||
			json.Unmarshal([]byte(*send.Payload), &frame) != nil {
			return 0, nil
		}
		id := strings.Join([]string{send.TargetSession, frame.Delivery.CommentID, frame.Delivery.Target, frame.Delivery.Mode}, "|")
		if frame.Delivery.RetryNumber != nil {
			id += "|" + frame.Delivery.RetryKey
		}
		mu.Lock()
		defer mu.Unlock()
		first, repeat := held[id]
		if !repeat {
			first = frame.Delivery.EventID
			held[id] = first
		}
		return http.StatusOK, map[string]any{
			"event_id": first, "recipient": send.TargetSession, "recipient_state": "live", "state": "connected", "duplicate": repeat,
		}
	}
}

func TestASendIsMarkedByItsPostsFormAndItsTargetsFirstEvent(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const target = "session:s-beta"
	moved := movedMessages(t, rig, "session:s-alpha")[0]
	document := createProjectDocument(t, rig.handler, "PAIR", "Release notes", "# Release notes\n").ID
	onIssue, old, asked := markedComment(t, rig, "btw", target), markedComment(t, rig, "btw", target), markedComment(t, rig, "btw", target)
	execRows(t, rig.database, 1, `update comments set send_key_form = null where id = $1`, old)
	execRows(t, rig.database, 1, `update comment_deliveries set requested_by = '{"kind":"user","id":"alice"}' where comment_id = $1`, asked)
	onDocument := writtenPostID(t, "a comment on a document", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments",
		map[string]any{"body": "Please review the notes.", "delivery": "btw", "mentions": []map[string]any{{"target": target}}}, "alice"), http.StatusCreated)
	reply := movedReply(t, rig, moved, "btw", target)
	message := createIssueMessage(t, rig.handler, rig.issue, map[string]any{
		"body": "Please check the plan.", "target": target, "delivery": "btw",
	}, "alice").ID
	marked := func(post string) contracts.DispatchCommentDelivery {
		return wantedSend{post: post, target: target, mode: "btw", attempt: 1, event: postEventID(t, rig.database, post, "comment.created")}.delivery()
	}
	const versioned, unversioned = "version none, retry false, unknown false", "version unset, retry false, unknown false"
	for _, row := range []struct {
		name, post, key, event, facts string
		delivery                      contracts.DispatchCommentDelivery
	}{
		{"a comment with the comment form", onIssue, onIssue + ":session:s-beta:btw", "comment.created", versioned, marked(onIssue)},
		{"a comment whose first attempt names who asked for it", asked, asked + ":session:s-beta:btw", "comment.created", versioned, marked(asked)},
		{"a comment on a document", onDocument, onDocument + ":session:s-beta:btw", "comment.created", versioned, marked(onDocument)},
		{"a reply in a moved thread", reply, reply + ":btw", "comment.created", versioned, marked(reply)},
		{"a comment that records no form", old, old + ":session:s-beta:btw", "comment.created", unversioned,
			contracts.DispatchCommentDelivery{Attempt: 1, Mode: "btw", CommentID: old, Target: target}},
		{"a message that a message route writes", message, message + ":btw", "message.created", unversioned,
			contracts.DispatchCommentDelivery{Attempt: 1, Mode: "btw"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			mark := rig.listened.sentCount()
			relayIntentsOnce(t, rig, row.post, model.IntentPostComment, model.IntentPostMessage)
			frames := sentFrames(t, rig, mark)
			if len(frames) != 1 || frames[0].session != "s-beta" || frames[0].key != row.key || frames[0].Event.Type != row.event {
				t.Fatalf("the send is %s, want one %s to s-beta under %s", asJSON(t, describeFrames(frames)), row.event, row.key)
			}
			if got, want := asJSON(t, frames[0].Delivery), asJSON(t, row.delivery); got != want {
				t.Errorf("the send's delivery part is\n  %s\nwant\n  %s", got, want)
			}
			if got := sendFacts(t, rig.database, row.post, target, 1); got != row.facts {
				t.Errorf("the attempt stores %q, want %q", got, row.facts)
			}
		})
	}
}

func TestARetryThroughTheMessageRouteSendsTheCommentsOwnNumber(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const target = "session:s-beta"
	reply := movedReply(t, rig, movedMessages(t, rig, "session:s-alpha")[0], "btw", "session:s-alpha", target)
	failFirstAttempts(t, rig, reply, 2)
	execRows(t, rig.database, 1, `delete from comment_mentions where comment_id = $1 and target = 'session:s-alpha'`, reply)
	if attempt := pressRetry(t, rig, messagePath, reply, "steer"); attempt != 3 {
		t.Fatalf("the message Retry answered attempt %d, want the post's third", attempt)
	}
	created, mark := postEventID(t, rig.database, reply, "comment.created"), rig.listened.sentCount()
	relayIntentsOnce(t, rig, reply, model.IntentPostMessage)
	frames := sentFrames(t, rig, mark)
	requireDeliveries(t, "the message Retry", frames,
		wantedSend{post: reply, target: target, mode: "steer", attempt: 2, event: created, retry: true})
	if len(frames) == 1 && (frames[0].Event.Type != "comment.created" || frames[0].key != reply+":steer") {
		t.Errorf("the message Retry was sent as %s under %s, want the comment's frame under %s:steer", frames[0].Event.Type, frames[0].key, reply)
	}
	requireMovedAttempts(t, "after the message Retry", rig.database, reply,
		"session:s-alpha/1=1 btw failed: refused", "session:s-beta/1=2 btw failed: refused", "session:s-beta/2=3 steer sent")
}

func TestARetryThatTakesAPendingAttemptSendsTheTextOfItsPress(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const target = "session:s-beta"
	moved := movedMessages(t, rig, "session:s-alpha")[0]
	for _, route := range []string{commentPath, messagePath} {
		for _, mode := range []string{"steer", "aside"} {
			t.Run(route+" in "+mode, func(t *testing.T) {
				reply := movedReply(t, rig, moved, "steer", target)
				created, mark := postEventID(t, rig.database, reply, "comment.created"), rig.listened.sentCount()
				rig.listened.answerWith(answersMaybeStored)
				relayIntentsOnce(t, rig, reply, model.IntentPostComment)
				requireDeliveries(t, "the first try", sentFrames(t, rig, mark),
					wantedSend{post: reply, target: target, mode: "steer", attempt: 1, event: created})
				if got, want := sendFacts(t, rig.database, reply, target, 1), "version none, retry false, unknown true"; got != want {
					t.Errorf("after the first try the attempt stores %q, want %q", got, want)
				}
				editBody(t, rig, reply, "Can you take the third part?")
				lapseAttempt(t, rig.database, reply, target, 1)
				execRows(t, rig.database, 1, `update comment_deliveries set session_id = null where comment_id = $1`, reply)
				if attempt := pressRetry(t, rig, route, reply, mode); attempt != 1 {
					t.Fatalf("the Retry answered attempt %d, want the pending attempt 1", attempt)
				}
				if got, want := sendFacts(t, rig.database, reply, target, 1), "version unset, retry true, unknown true"; got != want {
					t.Errorf("after the press the attempt stores %q, want %q", got, want)
				}
				wantIntent := fmt.Sprintf("%s %s:%s", mode, reply, mode)
				for _, got := range enterPostAttemptAddresses(t, rig.database, `
					select format('%s %s', delivery, dedupe_id) from delivery_intents where post_id = $1 and state = 'pending'
				`, reply) {
					if got != wantIntent {
						t.Errorf("an intent that names the attempt has the mode and key %q, want %q", got, wantIntent)
					}
				}
				rig.listened.answerWith(nil)
				mark = rig.listened.sentCount()
				relayIntentsOnce(t, rig, reply, model.IntentPostComment, model.IntentPostMessage)
				requireDeliveries(t, "the Retry", sentFrames(t, rig, mark), wantedSend{
					post: reply, target: target, mode: mode, attempt: 1, event: created,
					version: textVersionOf(t, rig.database, reply), retry: true,
				})
				requireMovedAttempts(t, "after the Retry", rig.database, reply, "session:s-beta/1=1 "+mode+" sent")
			})
		}
	}
}

func TestACommentRetryInAnotherModeReplacesALapsedAttempt(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	storetest.ArmRelease1Mapping(t, rig.database)
	const target = "session:s-beta"
	for _, row := range []struct {
		name     string
		formless bool
		attempt  int
		want     []string
		receipts []string
	}{
		{"of a comment with the comment form", false, 2, []string{
			"session:s-beta/1 steer s-beta failed: " + supersededByModeChangeText, "session:s-beta/2 aside s-beta pending",
		}, []string{"comment.delivery"}},
		{"of a comment that records no form", true, 1, []string{"session:s-beta/1 steer s-beta pending"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			comment := markedComment(t, rig, "steer", target)
			if row.formless {
				execRows(t, rig.database, 1, `update comments set send_key_form = null where id = $1`, comment)
			}
			rig.listened.answerWith(answersMaybeStored)
			relayIntentsOnce(t, rig, comment, model.IntentPostComment)
			rig.listened.answerWith(nil)
			lapseAttempt(t, rig.database, comment, target, 1)
			if attempt := pressRetry(t, rig, commentPath, comment, "aside"); attempt != row.attempt {
				t.Errorf("the Retry answered attempt %d, want %d", attempt, row.attempt)
			}
			if got := enterPostAttemptAddresses(t, rig.database, `
				select format('%s/%s %s %s %s%s', target, attempt, delivery, session_id, state, coalesce(': ' || error, ''))
				from comment_deliveries where comment_id = $1 order by attempt
			`, comment); !slices.Equal(got, row.want) {
				t.Errorf("after the Retry the attempts are %q, want %q", got, row.want)
			}
			if got := receiptTypes(t, rig.database, comment); !slices.Equal(got, row.receipts) {
				t.Errorf("the Retry appended the receipts %q, want %q", got, row.receipts)
			}
		})
	}
}

func TestARetryAfterASessionsErrorHasItsNumber(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const target = "session:s-beta"
	moved := movedMessages(t, rig, "session:s-alpha")[0]
	for _, row := range []struct{ route, post string }{
		{commentPath, markedComment(t, rig, "steer", target)},
		{messagePath, movedReply(t, rig, moved, "steer", target)},
	} {
		t.Run(row.route, func(t *testing.T) {
			created := postEventID(t, rig.database, row.post, "comment.created")
			relayIntentsOnce(t, rig, row.post, model.IntentPostComment)
			if errored := answerAttempt(t, rig, commentPath, row.post, "s-beta", 1, map[string]any{"error": "I cannot take it."}); errored.Code != http.StatusOK {
				t.Fatalf("the session's error: status=%d body=%s, want 200", errored.Code, errored.Body.String())
			}
			for _, retry := range []struct {
				mode    string
				attempt int
				number  *int
			}{{"steer", 2, new(2)}, {"steer", 3, new(2)}, {"aside", 4, nil}} {
				if attempt := pressRetry(t, rig, row.route, row.post, retry.mode); attempt != retry.attempt {
					t.Fatalf("the Retry in %s answered attempt %d, want %d", retry.mode, attempt, retry.attempt)
				}
				mark := rig.listened.sentCount()
				relayIntentsOnce(t, rig, row.post, model.IntentPostComment, model.IntentPostMessage)
				requireDeliveries(t, fmt.Sprintf("Retry %d in %s", retry.attempt, retry.mode), sentFrames(t, rig, mark), wantedSend{
					post: row.post, target: target, mode: retry.mode, attempt: retry.attempt, event: created, retry: true, number: retry.number,
				})
			}
		})
	}
}

func TestARetryOfAnEditedTextGoesOutAgainWithItsNumber(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const target = "session:s-beta"
	moved := movedMessages(t, rig, "session:s-alpha")[0]
	for _, route := range []string{commentPath, messagePath} {
		for _, edited := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, edited %t", route, edited), func(t *testing.T) {
				reply := movedReply(t, rig, moved, "steer", target)
				created := postEventID(t, rig.database, reply, "comment.created")
				rig.listened.answerWith(holdsEachSend())
				relayIntentsOnce(t, rig, reply, model.IntentPostComment)
				if edited {
					editBody(t, rig, reply, "Can you take the third part?")
				}
				if attempt := pressRetry(t, rig, route, reply, "steer"); attempt != 2 {
					t.Fatalf("the Retry answered attempt %d, want 2", attempt)
				}
				mark := rig.listened.sentCount()
				relayIntentsOnce(t, rig, reply, model.IntentPostComment, model.IntentPostMessage)
				retry := wantedSend{
					post: reply, target: target, mode: "steer", attempt: 2, event: created,
					version: textVersionOf(t, rig.database, reply), retry: true,
				}
				want, state := []wantedSend{retry}, "sent, duplicate true"
				if edited {
					numbered := retry
					numbered.number = new(2)
					want, state = append(want, numbered), "sent, duplicate false"
				}
				requireDeliveries(t, "the Retry", sentFrames(t, rig, mark), want...)
				if got := readText(t, rig.database, `
					select format('%s, duplicate %s', state, duplicate::text) from comment_deliveries where comment_id = $1 and attempt = 2
				`, reply); got != state {
					t.Errorf("the Retry reads %q, want %q", got, state)
				}
			})
		}
	}
}

func TestAnUnknownResultStaysOnTheAttempt(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const target = "session:s-beta"
	moved := movedMessages(t, rig, "session:s-alpha")[0]
	for _, row := range []struct {
		name, route string
		attempt     int
		first       func(string, []byte) (int, any)
	}{
		{"a comment's send that may be stored, then refused", commentPath, 1, answersMaybeStored},
		{"a comment's send whose answer is lost, then refused", commentPath, 1, losesItsAnswer},
		{"a message Retry's send that may be stored, then refused", messagePath, 2, answersMaybeStored},
		{"a message Retry's send whose answer is lost, then refused", messagePath, 2, losesItsAnswer},
		{"a send that is refused at once", commentPath, 1, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			reply := movedReply(t, rig, moved, "steer", target)
			if row.route == messagePath {
				failFirstAttempts(t, rig, reply, 1)
				pressRetry(t, rig, messagePath, reply, "steer")
			}
			if row.first != nil {
				rig.listened.answerWith(row.first)
				relayIntentsOnce(t, rig, reply, model.IntentPostComment, model.IntentPostMessage)
			}
			rig.listened.answerWith(refuseSendsTo("s-beta"))
			relayIntentsOnce(t, rig, reply, model.IntentPostComment, model.IntentPostMessage)
			if got, want := readText(t, rig.database, `
				select format('%s, unknown %s', state, coalesce(unknown_result, false)::text)
				from comment_deliveries where comment_id = $1 and attempt = $2
			`, reply, row.attempt), fmt.Sprintf("failed, unknown %t", row.first != nil); got != want {
				t.Errorf("after the refusal the attempt reads %q, want %q", got, want)
			}
		})
	}
}

func TestTheNamedSessionOrItsSuccessorAnswersAnAttemptThatReachedNobody(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const target = "session:s-beta"
	moved := movedMessages(t, rig, "session:s-alpha")[0]
	rig.listened.answerWith(func(path string, _ []byte) (int, any) {
		if path != "/v1/sessions/s-beta/successors" {
			return 0, nil
		}
		return http.StatusOK, map[string]any{"session_id": "s-beta", "principal": "", "successors": []string{"s-gamma"}}
	})
	stored := func(t *testing.T, post string) string {
		return readText(t, rig.database, `
			select format('%s by %s, answered %s', state, coalesce(session_id, 'nobody'), (reply_id is not null)::text)
			from comment_deliveries where comment_id = $1 and attempt = 1
		`, post)
	}
	for _, route := range []string{commentPath, messagePath} {
		for _, session := range []string{"s-beta", "s-gamma"} {
			t.Run(route+" by "+session, func(t *testing.T) {
				reply := movedReply(t, rig, moved, "steer", target)
				failFirstAttempts(t, rig, reply, 1)
				refused := answerAttempt(t, rig, route, reply, "s-alpha", 1, map[string]any{"body": "Not mine."})
				if refused.Code != http.StatusForbidden || responseCode(t, refused) != "REPLY_FORBIDDEN" {
					t.Errorf("a third session's answer: status=%d body=%s, want 403 REPLY_FORBIDDEN", refused.Code, refused.Body.String())
				}
				if got, want := stored(t, reply), "failed by nobody, answered false"; got != want {
					t.Errorf("after a third session's answer the attempt reads %q, want %q", got, want)
				}
				first := writtenPostID(t, "the answer", answerAttempt(t, rig, route, reply, session, 1, map[string]any{"body": "I took it."}), http.StatusCreated)
				if got, want := stored(t, reply), "sent by "+session+", answered true"; got != want {
					t.Errorf("after the answer the attempt reads %q, want %q", got, want)
				}
				again := writtenPostID(t, "the second answer", answerAttempt(t, rig, route, reply, session, 1, map[string]any{"body": "I took it twice."}), http.StatusOK)
				if again != first {
					t.Errorf("a second answer got %s, want the first answer %s", again, first)
				}
			})
		}
	}
	t.Run("a comment that records no form keeps its rule", func(t *testing.T) {
		comment := markedComment(t, rig, "steer", target)
		execRows(t, rig.database, 1, `update comments set send_key_form = null where id = $1`, comment)
		failFirstAttempts(t, rig, comment, 1)
		refused := answerAttempt(t, rig, commentPath, comment, "s-beta", 1, map[string]any{"body": "I took it."})
		if refused.Code != http.StatusForbidden || responseCode(t, refused) != "REPLY_FORBIDDEN" {
			t.Errorf("the answer: status=%d body=%s, want 403 REPLY_FORBIDDEN", refused.Code, refused.Body.String())
		}
	})
}

func TestAnErrorNamesTheSessionThatGaveIt(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	moved := movedMessages(t, rig, "session:s-alpha")[0]
	for _, route := range []string{commentPath, messagePath} {
		for _, row := range []struct {
			name, want string
			failed     bool
		}{
			{"after the attempt failed", "failed refused by s-beta", true},
			{"before Dispatch recorded the send", "failed I cannot take it. by s-beta", false},
		} {
			t.Run(route+" "+row.name, func(t *testing.T) {
				reply := movedReply(t, rig, moved, "steer", "session:s-beta")
				if row.failed {
					failFirstAttempts(t, rig, reply, 1)
				}
				errored := answerAttempt(t, rig, route, reply, "s-beta", 1, map[string]any{"error": "I cannot take it."})
				if errored.Code != http.StatusOK {
					t.Fatalf("the session's error: status=%d body=%s, want 200", errored.Code, errored.Body.String())
				}
				relayIntentsOnce(t, rig, reply, model.IntentPostComment, model.IntentPostMessage)
				if got := readText(t, rig.database, `
					select format('%s %s by %s', state, error, coalesce(error_session_id, 'nobody'))
					from comment_deliveries where comment_id = $1 and attempt = 1
				`, reply); got != row.want {
					t.Errorf("after the error the attempt reads %q, want %q", got, row.want)
				}
			})
		}
	}
}

func TestAMessageRetryIsNotSentOnceTheMentionIsGone(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	reply := movedReply(t, rig, movedMessages(t, rig, "session:s-alpha")[0], "steer", "session:s-beta")
	failFirstAttempts(t, rig, reply, 1)
	pressRetry(t, rig, messagePath, reply, "steer")
	execRows(t, rig.database, 1, `delete from comment_mentions where comment_id = $1`, reply)
	mark := rig.listened.sentCount()
	relayIntentsOnce(t, rig, reply, model.IntentPostMessage)
	requireDeliveries(t, "the Retry of a removed mention", sentFrames(t, rig, mark))
	requireMovedAttempts(t, "after the relay", rig.database, reply,
		"session:s-beta/1=1 steer failed: refused", "session:s-beta/2=2 steer failed: "+undeliverableMentionGone)
}

func TestARetryOfAnAnsweredSideQuestionIsNotSentAgain(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	moved := movedMessages(t, rig, "session:s-alpha")[0]
	answered := map[string]any{"body": "Yes, it is ready."}
	for _, row := range []struct {
		name, route, mode string
		answer            map[string]any
		then              func(t *testing.T, post, reply string)
		sends             int
	}{
		{"through the comment route", commentPath, "btw", answered, nil, 0},
		{"through the message route", messagePath, "btw", answered, nil, 0},
		{"in another mode", commentPath, "steer", answered, nil, 1},
		{"after an error", commentPath, "btw", map[string]any{"error": "I cannot say."}, nil, 1},
		{"after an edit", commentPath, "btw", answered, func(t *testing.T, post, _ string) {
			editBody(t, rig, post, "Is the second part ready too?")
		}, 1},
		{"72 hours after the answer", commentPath, "btw", answered, func(t *testing.T, _, reply string) {
			execRows(t, rig.database, 1, `update comments set created_at = now() - interval '73 hours' where id = $1`, reply)
		}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := movedReply(t, rig, moved, "btw", "session:s-beta")
			relayIntentsOnce(t, rig, post, model.IntentPostComment)
			response := answerAttempt(t, rig, commentPath, post, "s-beta", 1, row.answer)
			if response.Code != http.StatusCreated && response.Code != http.StatusOK {
				t.Fatalf("the session's answer: status=%d body=%s", response.Code, response.Body.String())
			}
			if row.then != nil {
				row.then(t, post, decodeBody[struct {
					ID string `json:"id"`
				}](t, response).ID)
			}
			pressRetry(t, rig, row.route, post, row.mode)
			mark := rig.listened.sentCount()
			relayIntentsOnce(t, rig, post, model.IntentPostComment, model.IntentPostMessage)
			if sends := rig.listened.sentCount() - mark; sends != row.sends {
				t.Errorf("the Retry was sent %d times, want %d", sends, row.sends)
			}
			if got, want := readText(t, rig.database, `
				select format('%s, duplicate %s', state, duplicate::text) from comment_deliveries where comment_id = $1 and attempt = 2
			`, post), fmt.Sprintf("sent, duplicate %t", row.sends == 0); got != want {
				t.Errorf("the Retry reads %q, want %q", got, want)
			}
		})
	}
}

func TestARetryThatASessionAsksForIsMarkedAsAPersons(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const target = "session:s-beta"
	moved := movedMessages(t, rig, "session:s-alpha")[0]
	for _, route := range []string{commentPath, messagePath} {
		t.Run(route, func(t *testing.T) {
			reply := movedReply(t, rig, moved, "steer", target)
			failFirstAttempts(t, rig, reply, 1)
			retriedAttempt(t, bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/"+route+"/"+reply+"/deliveries",
				map[string]any{"delivery": "steer", "actor": map[string]any{"kind": "session", "id": "s-alpha"}}))
			mark := rig.listened.sentCount()
			relayIntentsOnce(t, rig, reply, model.IntentPostComment, model.IntentPostMessage)
			requireDeliveries(t, "the session's Retry", sentFrames(t, rig, mark), wantedSend{
				post: reply, target: target, mode: "steer", attempt: 2, event: postEventID(t, rig.database, reply, "comment.created"), retry: true,
			})
		})
	}
}

func TestAKeptSendNamesItsPostAndTheCopyThatHoldsIt(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const envelope, sequence = "kept-copy", 41
	role := "legion-pair-" + strings.ToLower(rig.issue) + "-planner"
	moved := movedMessages(t, rig, "session:s-alpha")[0]
	execRows(t, rig.database, 0, `
		create function test_kept_sequence_follows_envelope() returns trigger language plpgsql as $$
		begin
			if new.envelope_id is distinct from old.envelope_id and new.kept_sequence is not distinct from old.kept_sequence then
				new.kept_sequence := null;
			end if;
			return new;
		end $$
	`)
	execRows(t, rig.database, 0, `
		create trigger test_kept_sequence_follows_envelope before update on comment_deliveries
		for each row execute function test_kept_sequence_follows_envelope()
	`)
	rig.listened.answerWith(func(path string, _ []byte) (int, any) {
		switch path {
		case "/v1/roles/" + role:
			return http.StatusNotFound, listenerwire.RoleRefusal{Error: "no holder for role " + role, Reason: "unclaimed", Answering: true}
		case "/v1/messages/publish":
			return http.StatusAccepted, map[string]any{"event_id": envelope, "kept": true, "kept_until": 1, "kept_sequence": sequence}
		}
		return 0, nil
	})
	comment := func(*testing.T) (string, int) { return markedComment(t, rig, "steer", "role:"+role), 1 }
	retry := func(t *testing.T) (string, int) {
		reply := movedReply(t, rig, moved, "steer", "role:"+role)
		failFirstAttempts(t, rig, reply, 1)
		return reply, pressRetry(t, rig, messagePath, reply, "steer")
	}
	message := func(t *testing.T) (string, int) {
		return createIssueMessage(t, rig.handler, rig.issue, map[string]any{
			"body": "Who takes the release?", "target": "role:" + role, "delivery": "steer",
		}, "alice").ID, 1
	}
	expired := model.KeptDeliveryExpiredError(false)
	for _, row := range []struct {
		name, kind string
		write      func(*testing.T) (string, int)
		ended      int
		want       string
	}{
		{"a comment's mention", listenerwire.DispatchPostComment, comment, 0, "queued in kept-copy at 41"},
		{"a message Retry of a mention", listenerwire.DispatchPostComment, retry, 0, "queued in kept-copy at 41"},
		{"a message", listenerwire.DispatchPostMessage, message, 0, "queued in kept-copy at 41"},
		{"a mention whose copy has ended", listenerwire.DispatchPostComment, comment, sequence, "failed in nothing at nothing: " + expired},
		{"a message Retry whose copy has ended", listenerwire.DispatchPostComment, retry, sequence, "failed in nothing at nothing: " + expired},
		{"a mention whose earlier copy has ended", listenerwire.DispatchPostComment, comment, sequence - 1, "queued in kept-copy at 41"},
	} {
		t.Run(row.name, func(t *testing.T) {
			post, attempt := row.write(t)
			if row.ended != 0 {
				execRows(t, rig.database, 1, `
					insert into kept_delivery_copy_expiries (envelope_id, role, post_kind, post_id, copy_sequence, forward_unconfirmed)
					values ($1, $2, $3, $4, $5, false)
				`, envelope, role, row.kind, post, row.ended)
			}
			published := len(rig.listened.publishes())
			relayIntentsOnce(t, rig, post, model.IntentPostComment, model.IntentPostMessage)
			kept := rig.listened.publishes()[published:]
			if len(kept) != 1 || kept[0].DispatchPost == nil || *kept[0].DispatchPost != (listenerwire.DispatchPost{Kind: row.kind, ID: post}) {
				t.Fatalf("the kept send is %s, want one that names the %s %s", asJSON(t, kept), row.kind, post)
			}
			if got := readText(t, rig.database, `
				select format('%s in %s at %s%s', state, coalesce(envelope_id, 'nothing'), coalesce(kept_sequence::text, 'nothing'), coalesce(': ' || error, ''))
				from comment_deliveries where comment_id = $1 and attempt = $2
			`, post, attempt); got != row.want {
				t.Errorf("the attempt reads %q, want %q", got, row.want)
			}
		})
	}
}

func TestAnUnmigratedDatabaseKeepsOldSendsAndRetries(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.Open(t))
	comment := markedComment(t, rig, "btw", "session:s-beta")
	message := createIssueMessage(t, rig.handler, rig.issue, map[string]any{
		"body": "Please check the plan.", "target": "session:s-beta", "delivery": "steer",
	}, "alice").ID
	mark := rig.listened.sentCount()
	relayIntentsOnce(t, rig, comment, model.IntentPostComment)
	relayIntentsOnce(t, rig, message, model.IntentPostMessage)
	if got, want := asJSON(t, deliveriesOf(sentFrames(t, rig, mark))), asJSON(t, []contracts.DispatchCommentDelivery{
		{Attempt: 1, Mode: "btw", CommentID: comment, Target: "session:s-beta"},
		{Attempt: 1, Mode: "steer"},
	}); got != want {
		t.Errorf("the sends on an unmigrated database are\n  %s\nwant\n  %s", got, want)
	}
	if errored := answerAttempt(t, rig, commentPath, comment, "s-beta", 1, map[string]any{"error": "I cannot take it."}); errored.Code != http.StatusOK {
		t.Fatalf("the comment error: status=%d body=%s, want 200", errored.Code, errored.Body.String())
	}
	if attempt := pressRetry(t, rig, commentPath, comment, "steer"); attempt != 2 {
		t.Fatalf("the comment Retry answered attempt %d, want 2", attempt)
	}
	if attempt := pressRetry(t, rig, messagePath, message, "aside"); attempt != 2 {
		t.Fatalf("the message Retry answered attempt %d, want 2", attempt)
	}
	mark = rig.listened.sentCount()
	relayIntentsOnce(t, rig, comment, model.IntentPostComment)
	relayIntentsOnce(t, rig, message, model.IntentPostMessage)
	frames := sentFrames(t, rig, mark)
	if len(frames) != 2 || frames[0].key != comment+":session:s-beta:btw" || frames[0].Delivery.EventKey != "" ||
		frames[1].key != message+":aside" || frames[1].Delivery.EventKey != "" {
		t.Errorf("the Retries on an unmigrated database sent %s, want unmarked sends under old keys", asJSON(t, describeFrames(frames)))
	}
}
