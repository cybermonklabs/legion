package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// objectsIn are the objects of an answer that is picks, wherever they stand in it, without what stands inside them.
func objectsIn(t *testing.T, answer []byte, is func(object map[string]any) bool) []map[string]any {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(answer, &decoded); err != nil {
		t.Fatalf("decode %s: %v", answer, err)
	}
	var found []map[string]any
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, item := range value {
				walk(item)
			}
		case map[string]any:
			if is(value) {
				found = append(found, value)
				return
			}
			for _, item := range value {
				walk(item)
			}
		}
	}
	walk(decoded)
	return found
}

// deliveryIn is the one delivery of a post in an answer, without the ids and times that differ between any two.
func deliveryIn(t *testing.T, what string, answer []byte, post string) map[string]any {
	t.Helper()
	found := objectsIn(t, answer, func(object map[string]any) bool {
		_, delivery := object["reply_id"]
		return delivery && (object["comment_id"] == post || object["message_id"] == post)
	})
	if len(found) != 1 {
		t.Fatalf("%s holds %d deliveries of %s, want one: %s", what, len(found), post, answer)
	}
	delivery := maps.Clone(found[0])
	for _, own := range []string{"comment_id", "message_id", "envelope_id", "created_at", "accepted_at"} {
		delete(delivery, own)
	}
	return delivery
}

var deliveredKinds = []string{"comments", "messages"}

// sendTo is the body of a comment that mentions the agent, or of a message to it.
func (scene *writerScene) sendTo(kind string) map[string]any {
	if kind == "comments" {
		return map[string]any{"body": "@shown, is it ready?", "mentions": []map[string]any{{"target": "session:" + readShown}}}
	}
	return map[string]any{"body": "Is it ready?", "target": "session:" + readShown, "delivery": "btw"}
}

func (scene *writerScene) deliver(t *testing.T, kind string) string {
	t.Helper()
	if kind == "comments" {
		return scene.posts.comment(t, scene.sendTo(kind), "alice")
	}
	return scene.posts.message(t, scene.sendTo(kind), "alice")
}

func (scene *writerScene) answer(t *testing.T, kind, credential, post string) string {
	t.Helper()
	return scene.write(t, credential, http.MethodPost, "/api/v1/"+kind+"/"+post+"/reply", map[string]any{"attempt": 1, "body": "It is, says " + credential + "."})
}

// TestADeliveryNamesNoReplyThatHidesItsWriter: a person mentions the agent in three comments on a public issue and sends
// it three messages there. It answers one of each with the hidden credential and one with the open one, and leaves one
// alone. A reader outside the private project reads the first delivery as the third.
func TestADeliveryNamesNoReplyThatHidesItsWriter(t *testing.T) {
	t.Parallel()
	scene := newWriterScene(t)
	type posts struct{ hidden, open, alone string }
	sent, replies := map[string]posts{}, map[string]posts{}
	for _, kind := range deliveredKinds {
		asked := posts{hidden: scene.deliver(t, kind), open: scene.deliver(t, kind), alone: scene.deliver(t, kind)}
		sent[kind] = asked
		replies[kind] = posts{hidden: scene.answer(t, kind, hiddenCredential, asked.hidden), open: scene.answer(t, kind, openCredential, asked.open)}
	}
	// A reply that comes before the outcome of its delivery stands in the receipt of that delivery.
	for _, comment := range []string{sent["comments"].hidden, sent["comments"].open} {
		attempt := settledCommentDeliveries(t, scene.database, comment)[0]
		accessWrite(t, scene.database, "the receipt of an answered delivery", func(tx pgx.Tx) error {
			_, err := scene.deps.Events.Append(t.Context(), tx, commentDeliveryReceipt(
				model.Comment{ID: comment, IssueKey: &scene.posts.issue}, model.Actor{Kind: "user", ID: "alice"}, attempt))
			return err
		})
	}

	judge := func(what string, kind string, hidden, open, alone []byte, seesReply bool) {
		t.Helper()
		asked, replied := sent[kind], replies[kind]
		answered, left := deliveryIn(t, what, hidden, asked.hidden), deliveryIn(t, what, alone, asked.alone)
		if got := deliveryIn(t, what, open, asked.open)["reply_id"]; got != replied.open || left["reply_id"] != nil {
			t.Errorf("%s: the open reply is %v and that of the delivery left alone %v, want %s and none", what, got, left["reply_id"], replied.open)
		}
		if seesReply && answered["reply_id"] != replied.hidden {
			t.Errorf("%s: the hidden reply is %v, want %s", what, answered["reply_id"], replied.hidden)
		}
		if !seesReply && !reflect.DeepEqual(answered, left) {
			t.Errorf("%s: the delivery with a hidden reply reads %v, want it as the one left alone: %v", what, answered, left)
		}
	}
	require := func(when string, reader writerReader, sees bool) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			for _, kind := range deliveredKinds {
				what := when + ", " + version + " " + kind + " for " + reader.name
				one := func(post string) []byte {
					return reader.read(t, "/api/"+version+"/"+kind+"/"+post).Body.Bytes()
				}
				judge(what+", alone", kind, one(sent[kind].hidden), one(sent[kind].open), one(sent[kind].alone), sees)

				list := reader.read(t, "/api/"+version+"/issues/"+scene.posts.issue+"/"+kind).Body.Bytes()
				written := objectsIn(t, list, func(object map[string]any) bool { return object["id"] == replies[kind].hidden })
				if len(written) != 1 {
					t.Fatalf("%s: the list holds the hidden reply %d times, want once: %s", what, len(written), list)
				}
				// Readers with one sight share a kept list, so in it the agent reads its own hidden entry as they do.
				author, _ := written[0]["author"].(map[string]any)
				seesWriter := author["id"] == readShown
				if seesWriter != sees && reader.name != agentItself {
					t.Errorf("%s: the list shows the writer of the hidden reply: %t, want %t", what, seesWriter, sees)
				}
				judge(what+", in the list", kind, list, list, list, seesWriter)
			}
			events := reader.read(t, "/api/"+version+"/issues/"+scene.posts.issue+"/events").Body.String()
			for reply, want := range map[string]bool{replies["comments"].open: true, replies["comments"].hidden: sees} {
				if named := strings.Contains(events, `"reply_id":"`+reply+`"`); named != want {
					t.Errorf("%s, the events on %s for %s name the reply %s: %t, want %t", when, version, reader.name, reply, named, want)
				}
			}
		}
	}
	readers := scene.readers()
	for _, reader := range readers {
		if reader.inside || reader.name == followerReaders[0].login {
			require("with nothing private", reader, true)
		}
	}
	scene.makePrivate(t)
	for _, reader := range readers {
		require("with the project private", reader, reader.inside)
	}
}

// TestAKeptCommentListNamesNoReplyThatHidesItsWriter: each list is read twice, so that the second answer is the kept one.
// The agent then answers another mention, which changes one row of the kept list.
func TestAKeptCommentListNamesNoReplyThatHidesItsWriter(t *testing.T) {
	t.Parallel()
	scene := newWriterScene(t)
	early, late := scene.deliver(t, "comments"), scene.deliver(t, "comments")
	replies := map[string]string{early: scene.answer(t, "comments", hiddenCredential, early)}
	require := func(when string) {
		t.Helper()
		for login, sees := range map[string]bool{brokerTestPerson: true, followerReaders[0].login: when == "with nothing private"} {
			for _, version := range []string{"v1", "v2"} {
				path := "/api/" + version + "/issues/" + scene.posts.issue + "/comments"
				for _, way := range []string{"built", "kept"} {
					before := scene.served.listAnswers.answered()
					response := dispatchRequest(t, scene.handler, http.MethodGet, path, nil, login)
					requireTaken(t, login+" reads "+path, response, http.StatusOK)
					if kept := scene.served.listAnswers.answered() != before; way == "kept" && !kept {
						t.Fatalf("%s, the second read of %s as %s was built again, want the kept answer", when, path, login)
					}
					for comment, reply := range replies {
						var want any
						if sees {
							want = reply
						}
						if got := deliveryIn(t, path, response.Body.Bytes(), comment)["reply_id"]; got != want {
							t.Errorf("%s, the %s %s names %v to %s as the reply, want %v", when, way, path, got, login, want)
						}
					}
				}
			}
		}
	}
	require("with nothing private")
	scene.makePrivate(t)
	require("with the project private")
	replies[late] = scene.answer(t, "comments", hiddenCredential, late)
	require("after a second hidden reply")
}

// TestARepeatedSendNamesNoReplyThatHidesItsWriter: a person outside the private project repeats, under its key, a send
// that the agent has answered.
func TestARepeatedSendNamesNoReplyThatHidesItsWriter(t *testing.T) {
	t.Parallel()
	scene := newWriterScene(t)
	type send struct{ version, kind, credential string }
	posts, replies := map[send]string{}, map[send]string{}
	press := func(sent send) *httptest.ResponseRecorder {
		t.Helper()
		response := keyedRequest(t, scene.handler, http.MethodPost, "/api/"+sent.version+"/issues/"+scene.posts.issue+"/"+sent.kind,
			scene.sendTo(sent.kind), followerReaders[0].login, "press "+sent.version+" "+sent.kind+" "+sent.credential)
		requireTaken(t, "send with a key", response, http.StatusCreated)
		return response
	}
	for _, version := range []string{"v1", "v2"} {
		for _, kind := range deliveredKinds {
			for _, credential := range []string{openCredential, hiddenCredential} {
				sent := send{version, kind, credential}
				posts[sent] = createdID(t, press(sent))
				awaitIntentsSettled(t, scene.database, posts[sent])
				replies[sent] = scene.answer(t, kind, credential, posts[sent])
			}
		}
	}
	require := func(when string, seesHidden bool) {
		t.Helper()
		for sent, reply := range replies {
			response := press(sent)
			if !replayed(response) {
				t.Fatalf("%s, the repeat of %v ran again", when, sent)
			}
			var want any
			if seesHidden || sent.credential == openCredential {
				want = reply
			}
			if got := deliveryIn(t, "the repeat", response.Body.Bytes(), posts[sent])["reply_id"]; got != want {
				t.Errorf("%s, the repeat of %v names %v as the reply, want %v", when, sent, got, want)
			}
		}
	}
	require("with nothing private", true)
	scene.makePrivate(t)
	require("with the project private", false)
}
