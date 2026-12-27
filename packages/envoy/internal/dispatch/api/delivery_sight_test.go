package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const holderTitle = "The holder"

// deliveredPosts are posts of an insider on an issue of OPEN that the holder of one role received.
type deliveredPosts struct {
	issue, message, comment, ask, reply string
}

func (rig *messageRecipientRig) deliverTo(t *testing.T, role, holder string) deliveredPosts {
	t.Helper()
	insider, target := rig.person(recipientInsider), "role:"+role
	posts := deliveredPosts{issue: rig.newIssue(t)}
	on := "/api/v1/issues/" + posts.issue
	posts.message = requireCreatedMessage(t, insider.send(t, http.MethodPost, on+"/messages", messageTo(target))).ID
	posts.comment = requireComment(t, insider.send(t, http.MethodPost, on+"/comments", mentioning(target)), http.StatusCreated).ID
	asked := sessionRequest(t, rig.handler, http.MethodPost, on+"/asks", map[string]any{
		"question": "Which build?", "asked_of": recipientOutside, "actor": sessionActor(),
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask %s: %d %s", recipientOutside, asked.Code, asked.Body.String())
	}
	posts.ask = decodeBody[model.Ask](t, asked).ID
	reply := mentioning(target)
	reply["ask_id"], reply["turn"] = posts.ask, "human"
	reply["actor"] = map[string]string{"kind": "session", "id": "session-that-replies"}
	token := mintPersonalToken(t, rig.handler, recipientInsider, "replies on "+posts.issue, nil).Token
	posts.reply = requireComment(t, agentRequest(t, rig.handler, http.MethodPost, on+"/comments", reply, token), http.StatusCreated).ID

	awaitRelayAndOutboxIdle(t, rig.database)
	for _, attempt := range messageAttempts(t, rig.database, posts.message) {
		if attempt.State != model.DeliveryStateSent || attempt.SessionID != holder {
			t.Fatalf("the insider's message is %+v, want it sent to %s", attempt, holder)
		}
	}
	for _, comment := range []string{posts.comment, posts.reply} {
		for _, attempt := range rig.mentionAttempts(t, comment) {
			if attempt.State != model.DeliveryStateSent || deref(attempt.SessionID) != holder {
				t.Fatalf("the insider's comment is %+v, want it sent to %s", attempt, holder)
			}
		}
	}
	return posts
}

func (posts deliveredPosts) reads() []string {
	return []string{
		"/api/v1/issues/" + posts.issue + "/messages", "/api/v2/issues/" + posts.issue + "/messages",
		"/api/v1/messages/" + posts.message, "/api/v2/messages/" + posts.message,
		"/api/v1/issues/" + posts.issue + "/comments", "/api/v2/issues/" + posts.issue + "/comments",
		"/api/v1/comments/" + posts.comment, "/api/v2/comments/" + posts.comment,
		"/api/v1/asks/" + posts.ask, "/api/v2/asks/" + posts.ask + "?include=thread",
	}
}

func inboxReads() []string {
	return []string{"/api/v1/inbox?assignee=me", "/api/v2/me/inbox"}
}

func (rig *messageRecipientRig) requireNamesHolder(t *testing.T, login, holder string, paths ...string) {
	t.Helper()
	for _, path := range paths {
		read := rig.person(login).send(t, http.MethodGet, path, nil)
		if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), holder) {
			t.Errorf("%s reads %s as %s, want it to name %s", login, path, readingOf(read), holder)
		}
	}
}

func requireNamesNoHolder(t *testing.T, what string, response *httptest.ResponseRecorder, holder string) {
	t.Helper()
	if response.Code >= http.StatusBadRequest {
		t.Fatalf("%s: %s", what, readingOf(response))
	}
	body := response.Body.String()
	for _, name := range []string{holder, holderTitle, "envelope-"} {
		if strings.Contains(body, name) {
			t.Errorf("%s names %q, want nothing of a session that the reader may not see: %s", what, name, body)
		}
	}
	if !strings.Contains(body, `"state":"`+model.DeliveryStateSent+`"`) {
		t.Errorf("%s says of no delivery that it was sent: %s", what, body)
	}
	var value any
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("%s is not JSON: %v", what, err)
	}
	var check func(any)
	check = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, item := range value {
				check(item)
			}
		case map[string]any:
			if _, delivery := value["envelope_id"]; delivery {
				if value["envelope_id"] != nil {
					t.Errorf("%s names an envelope in a hidden session: %v", what, value)
				}
				var wantSession any
				if _, message := value["message_id"]; message {
					wantSession = ""
				}
				if session, present := value["session_id"]; !present || session != wantSession {
					t.Errorf("%s has session_id=%v (present=%t), want %v: %v", what, session, present, wantSession, value)
				}
			}
			for _, item := range value {
				check(item)
			}
		}
	}
	check(value)
}

func TestADeliveryNamesItsSessionOnlyToWhoeverSeesIt(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true})
	posts := rig.deliverTo(t, recipientVaultRole, recipientInVault)
	rig.requireNamesHolder(t, recipientInsider, recipientInVault, posts.reads()...)
	for _, writer := range rig.everyWriter() {
		t.Run(writer.name, func(t *testing.T) {
			for _, path := range posts.reads() {
				requireNamesNoHolder(t, path, writer.send(t, http.MethodGet, path, nil), recipientInVault)
			}
		})
	}
	outsider := rig.person(recipientOutside)
	for _, path := range inboxReads() {
		requireNamesNoHolder(t, path, outsider.send(t, http.MethodGet, path, nil), recipientInVault)
	}
	for _, change := range []string{"resolve", "reopen"} {
		answer := outsider.send(t, http.MethodPost, "/api/v1/comments/"+posts.comment+"/"+change, map[string]any{})
		if answer.Code != http.StatusOK {
			t.Fatalf("%s the insider's comment: %d %s", change, answer.Code, answer.Body.String())
		}
		requireNamesNoHolder(t, "the answer to "+change, answer, recipientInVault)
	}
}

func TestADeliveryForgetsASessionThatBecomesHidden(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true, everythingPublic: true})
	posts := rig.deliverTo(t, recipientVaultRole, recipientInVault)
	rig.requireNamesHolder(t, recipientOutside, recipientInVault, append(posts.reads(), inboxReads()...)...)

	target := "role:" + recipientVaultRole
	hiddenFrom := []string{recipientOutside, recipientLimited, recipientElsewhere}
	for _, login := range hiddenFrom[1:] {
		seedMember(t, rig.database, rig.storeDeps(), login, "full", "")
	}
	type keyedWrite struct {
		login, name, path, key string
		body                   map[string]any
	}
	var writes []keyedWrite
	for _, login := range append(hiddenFrom, recipientInsider) {
		writer := rig.person(login)
		message := requireCreatedMessage(t, writer.send(t, http.MethodPost, "/api/v2/issues/"+posts.issue+"/messages", messageTo(target)))
		comment := requireComment(t, writer.send(t, http.MethodPost, "/api/v2/issues/"+posts.issue+"/comments", mentioning(target)), http.StatusCreated)
		writes = append(writes,
			keyedWrite{login, "a message", "/api/v2/issues/" + posts.issue + "/messages", uuid.NewString(), messageTo(target)},
			keyedWrite{login, "a message's retry", "/api/v2/messages/" + message.ID + "/deliveries", uuid.NewString(), map[string]any{"delivery": "btw"}},
			keyedWrite{login, "a comment's retry", "/api/v2/comments/" + comment.ID + "/deliveries", uuid.NewString(), map[string]any{"delivery": "btw", "target": target}})
	}
	awaitRelayAndOutboxIdle(t, rig.database)
	send := func(write keyedWrite) *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPost, write.path, write.body, write.login, write.key)
	}
	for _, write := range writes {
		answer := send(write)
		if answer.Code != http.StatusCreated || !strings.Contains(answer.Body.String(), recipientInVault) {
			t.Fatalf("%s of %s answers %s while everything is public, want 201 naming %s", write.name, write.login, readingOf(answer), recipientInVault)
		}
	}

	hideSocketProject(t, rig.liveSocketRig)
	seedMember(t, rig.database, rig.storeDeps(), recipientLimited, "restricted", "OPEN")
	rig.addCellar(t)
	for _, login := range hiddenFrom {
		paths := posts.reads()
		if login == recipientOutside {
			paths = append(paths, inboxReads()...)
		}
		for _, path := range paths {
			requireNamesNoHolder(t, path+" as "+login, rig.person(login).send(t, http.MethodGet, path, nil), recipientInVault)
		}
	}
	for _, write := range writes {
		repeat := send(write)
		what := "the repeat of " + write.name + " of " + write.login
		if repeat.Code != http.StatusCreated || repeat.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
			t.Fatalf("%s answers %s with the headers %v, want its kept 201", what, readingOf(repeat), repeat.Header())
		}
		if write.login != recipientInsider {
			requireNamesNoHolder(t, what, repeat, recipientInVault)
		} else if !strings.Contains(repeat.Body.String(), recipientInVault) {
			t.Errorf("%s answers %s, want it to name %s", what, readingOf(repeat), recipientInVault)
		}
	}
	rig.requireNamesHolder(t, recipientInsider, recipientInVault, posts.reads()...)
}

func TestACachedCommentListForgetsASessionThatBecomesHidden(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true})
	seedExec(t, rig.database, "leave the holder unrecorded", `delete from agent_sessions where id = $1`, recipientInOpen)
	const role = "reviewer-of-the-open"
	rig.hold(role, recipientInOpen)
	posts := rig.deliverTo(t, role, recipientInOpen)
	lists := []string{"/api/v1/issues/" + posts.issue + "/comments", "/api/v2/issues/" + posts.issue + "/comments"}
	read := func(path, etag string) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodGet, path, nil, recipientOutside)
		request.Header.Set("If-None-Match", etag)
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		return response
	}
	etags := map[string]string{}
	for _, path := range lists {
		first := rig.person(recipientOutside).send(t, http.MethodGet, path, nil)
		if !strings.Contains(first.Body.String(), recipientInOpen) {
			t.Fatalf("%s reads as %s before the session is recorded, want it named", path, readingOf(first))
		}
		etags[path] = listETagOf(t, first, path)
		if again := read(path, etags[path]); again.Code != http.StatusNotModified {
			t.Fatalf("an unchanged %s answers %d, want 304", path, again.Code)
		}
	}

	seedExec(t, rig.database, "record the holder in VAULT", `
		insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys) values ($1, 'VAULT', false, array['VAULT'])
	`, recipientInOpen)
	for _, path := range lists {
		changed := read(path, etags[path])
		if changed.Code != http.StatusOK {
			t.Fatalf("%s answers %d once its session is hidden, want 200", path, changed.Code)
		}
		requireNamesNoHolder(t, path, changed, recipientInOpen)
	}
}

func TestAFailureNamesItsSessionOnlyToWhoeverSeesIt(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true})
	posts := rig.deliverTo(t, recipientVaultRole, recipientInVault)
	failure := "session " + recipientInVault + " (" + holderTitle + ") does not advertise steer"
	seedExec(t, rig.database, "fail the message's attempt", `
		update message_deliveries set state = 'failed', session_id = '', envelope_id = null, error = $2 where message_id = $1::uuid
	`, posts.message, failure)
	seedExec(t, rig.database, "fail the comments' attempts", `
		update comment_deliveries set state = 'failed', session_id = null, envelope_id = null, error = $2, resolve_error = $2
		where comment_id = any($1::uuid[])
	`, []string{posts.comment, posts.reply}, failure)

	for _, path := range posts.reads() {
		hidden := rig.person(recipientOutside).send(t, http.MethodGet, path, nil).Body.String()
		if strings.Contains(hidden, recipientInVault) || strings.Contains(hidden, holderTitle) {
			t.Errorf("%s tells an outsider which session failed: %s", path, hidden)
		}
		if !strings.Contains(hidden, `"state":"failed"`) || strings.Contains(hidden, `"error":""`) {
			t.Errorf("%s does not tell an outsider that the delivery failed: %s", path, hidden)
		}
		if shown := rig.person(recipientInsider).send(t, http.MethodGet, path, nil).Body.String(); !strings.Contains(shown, failure) {
			t.Errorf("%s hides the failure from a member who sees the session: %s", path, shown)
		}
	}
}

func TestAFailureQuotesATitleOnlyToWhoeverMayReadIt(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true})
	const role = "reviewer-of-the-open"
	rig.hold(role, recipientInOpen)
	posts := rig.deliverTo(t, role, recipientInOpen)
	failure := "session " + recipientInOpen + " (" + holderTitle + ") does not advertise steer"
	seedExec(t, rig.database, "fail the message's attempt", `
		update message_deliveries set state = 'failed', envelope_id = null, error = $2 where message_id = $1::uuid
	`, posts.message, failure)
	seedExec(t, rig.database, "fail the comments' attempts", `
		update comment_deliveries set state = 'failed', envelope_id = null, error = $2, resolve_error = $2 where comment_id = any($1::uuid[])
	`, []string{posts.comment, posts.reply}, failure)
	read := func(login, path, etag string) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodGet, path, nil, login)
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		return response
	}
	etags := map[string]string{}
	for _, path := range posts.reads() {
		first := read(recipientOutside, path, "")
		if !strings.Contains(first.Body.String(), failure) {
			t.Errorf("%s hides a failure from a reader of its session's title: %s", path, readingOf(first))
		}
		if strings.HasSuffix(path, "/comments") {
			etags[path] = listETagOf(t, first, path)
		}
	}

	seedExec(t, rig.database, "write the session's title under VAULT", `
		insert into session_titles (session_id, title, titled_at, writer_actor)
		values ($1, $2, now(), jsonb_build_object('kind', 'session', 'id', $1::text, 'project', 'VAULT'))
	`, recipientInOpen, holderTitle)
	for _, path := range posts.reads() {
		untitled := read(recipientOutside, path, etags[path])
		body := untitled.Body.String()
		if untitled.Code != http.StatusOK || strings.Contains(body, holderTitle) {
			t.Errorf("%s quotes a title to a reader who may not read it: %s", path, readingOf(untitled))
		}
		if !strings.Contains(body, recipientInOpen) || !strings.Contains(body, `"error":"`+hiddenDeliveryError+`"`) {
			t.Errorf("%s hides more than the title: %s", path, readingOf(untitled))
		}
		if shown := read(recipientInsider, path, ""); !strings.Contains(shown.Body.String(), failure) {
			t.Errorf("%s hides the failure from a member who may read the title: %s", path, readingOf(shown))
		}
	}
}
