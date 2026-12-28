package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func (rig *messageRecipientRig) mentionAttempts(t *testing.T, commentID string) []model.CommentDelivery {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `
		select `+inboxsql.CommentDeliveryColumns+` from comment_deliveries where comment_id = $1 order by target, attempt
	`, commentID)
	if err != nil {
		t.Fatalf("read the attempts of comment %s: %v", commentID, err)
	}
	attempts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.CommentDelivery, error) { return scanCommentDelivery(row) })
	if err != nil {
		t.Fatalf("read the attempts of comment %s: %v", commentID, err)
	}
	return attempts
}

func mentioning(targets ...string) map[string]any {
	mentions := make([]map[string]string, len(targets))
	for index, target := range targets {
		mentions[index] = map[string]string{"target": target}
	}
	return map[string]any{"body": "Please look at this.", "mentions": mentions}
}

func naming(sessionID string) string {
	return "Please look at this, [@Someone](dispatch://agent/" + sessionID + ")."
}

func requireComment(t *testing.T, response *httptest.ResponseRecorder, status int) model.Comment {
	t.Helper()
	if response.Code != status {
		t.Fatalf("write a comment: %d %s, want %d", response.Code, response.Body.String(), status)
	}
	return decodeBody[model.Comment](t, response)
}

func (rig *messageRecipientRig) requireFailedMention(t *testing.T, commentID, session string, attempts int) {
	t.Helper()
	awaitIntentsSettled(t, rig.database, commentID)
	stored := rig.mentionAttempts(t, commentID)
	if len(stored) != attempts {
		t.Fatalf("the mention of %s holds %d attempts %+v, want %d", session, len(stored), stored, attempts)
	}
	failure := contracts.NoLiveSession + " " + session
	for _, attempt := range stored {
		if attempt.State != model.DeliveryStateFailed || attempt.SessionID != nil || attempt.EnvelopeID != nil ||
			deref(attempt.Error) != failure || deref(attempt.ResolveError) != failure {
			t.Fatalf("an attempt of the mention of %s is %+v, want the final failure of a session that nobody started", session, attempt)
		}
	}
	rig.requireLoggedReason(t, commentID, session)
}

func (rig *messageRecipientRig) commentReadings(t *testing.T, writer messageWriter, issue, comment string) map[string]string {
	t.Helper()
	read := func(path string) string { return readingOf(writer.send(t, http.MethodGet, path, nil)) }
	nodes := writer.send(t, http.MethodGet, "/api/v2/nodes?limit=200&person="+url.QueryEscape(writer.name), nil)
	node := readingOf(nodes)
	if nodes.Code == http.StatusOK {
		items := decodeBody[struct {
			Items []personNode `json:"items"`
		}](t, nodes).Items
		encoded, err := json.Marshal(slices.DeleteFunc(items, func(item personNode) bool { return item.ID != comment }))
		if err != nil {
			t.Fatal(err)
		}
		node = string(encoded)
	}
	return map[string]string{
		"the comment":              read("/api/v2/comments/" + comment),
		"the issue's comments":     read("/api/v2/issues/" + issue + "/comments"),
		"the v1 issue's comments":  read("/api/v1/issues/" + issue + "/comments"),
		"the issue's comment feed": eventsOfFamily(t, writer.send(t, http.MethodGet, "/api/v1/issues/"+issue+"/events?limit=50", nil), "comment."),
		"the graph":                rig.graphOf(t, comment),
		"the writer's node":        node,
	}
}

func TestAMentionOfAHiddenSessionReadsAsOneOfAMissingSession(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true})
	mentioned := func(t *testing.T, writer messageWriter, session string) map[string]string {
		issue := rig.newIssue(t)
		answer := writer.send(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", mentioning("session:"+session))
		comment := requireComment(t, answer, http.StatusCreated)
		rig.requireFailedMention(t, comment.ID, session, 1)
		retry := writer.send(t, http.MethodPost, "/api/v2/comments/"+comment.ID+"/deliveries",
			map[string]any{"delivery": "btw", "target": "session:" + session})
		if retry.Code != http.StatusCreated {
			t.Fatalf("retry the mention of %s: %d %s", session, retry.Code, retry.Body.String())
		}
		rig.requireFailedMention(t, comment.ID, session, 2)
		readings := rig.commentReadings(t, writer, issue, comment.ID)
		readings["the answer"], readings["the retry"] = readingOf(answer), readingOf(retry)
		for name, text := range readings {
			readings[name] = readingWithout(text, issue, session)
		}
		return readings
	}
	for _, writer := range rig.everyWriter() {
		t.Run(writer.name, func(t *testing.T) {
			requireSameReadings(t, mentioned(t, writer, recipientInVault), mentioned(t, writer, recipientMissing))
		})
	}
	rig.requireNothingReached(t)
}

func (rig *messageRecipientRig) requireAddressesNothing(t *testing.T, askID, session string) {
	t.Helper()
	if intents := intentsOf(t, rig.database, askID); len(intents) != 0 {
		t.Errorf("the question that names %s left the relay the intents %+v, want none", session, intents)
	}
	var addressed, attempts int
	if err := rig.database.Pool.QueryRow(t.Context(), writesAddressedTo, session).Scan(&addressed); err != nil {
		t.Fatalf("read what is addressed to %s: %v", session, err)
	}
	if err := rig.database.Pool.QueryRow(t.Context(), `select (select count(*) from comment_deliveries) + (select count(*) from message_deliveries)`).Scan(&attempts); err != nil {
		t.Fatalf("count the delivery attempts: %v", err)
	}
	if addressed != 0 || attempts != 0 {
		t.Errorf("the question that names %s addresses it %d times and holds %d delivery attempts, want none", session, addressed, attempts)
	}
}

func TestAQuestionThatNamesAHiddenSessionReadsAsOneThatNamesAMissingSession(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true})
	asked := func(t *testing.T, writer messageWriter, session string) map[string]string {
		issue := rig.newIssue(t)
		answer := writer.send(t, http.MethodPost, "/api/v2/issues/"+issue+"/asks", map[string]any{"question": naming(session)})
		if answer.Code != http.StatusCreated {
			t.Fatalf("ask a question that names %s: %d %s", session, answer.Code, answer.Body.String())
		}
		ask := decodeBody[struct {
			ID         string                `json:"id"`
			State      string                `json:"state"`
			Recipients model.WriteRecipients `json:"write_recipients"`
		}](t, answer)
		if ask.State != "open" {
			t.Errorf("the question that names %s starts %q, want open", session, ask.State)
		}
		for _, recipient := range ask.Recipients.Items {
			if recipient.ID == session || deref(recipient.SessionID) == session {
				t.Errorf("the question that names %s counts it among its recipients: %+v", session, recipient)
			}
		}
		rig.requireAddressesNothing(t, ask.ID, session)

		written := decodeBody[map[string]any](t, answer)
		if advice, held := written["advice"].(map[string]any); held {
			// The related items are the questions that this test asked before, so they differ by its order.
			delete(advice, "suggestions")
		}
		encoded, err := json.Marshal(written)
		if err != nil {
			t.Fatal(err)
		}
		read := func(path string) string { return readingOf(writer.send(t, http.MethodGet, path, nil)) }
		readings := map[string]string{
			"the answer":             string(encoded),
			"the question":           read("/api/v2/asks/" + ask.ID + "?include=thread"),
			"the v1 question":        read("/api/v1/asks/" + ask.ID),
			"the followers":          read("/api/v1/asks/" + ask.ID + "/followers"),
			"the issue's questions":  read("/api/v2/issues/" + issue + "/asks"),
			"the issue's event feed": eventsOfFamily(t, writer.send(t, http.MethodGet, "/api/v1/issues/"+issue+"/events?limit=50", nil), "ask."),
			"the graph":              rig.graphOf(t, ask.ID),
		}
		for name, text := range readings {
			readings[name] = withoutGenerated(strings.ReplaceAll(text, issue, "<issue>"), session)
		}
		return readings
	}
	for _, writer := range rig.everyWriter() {
		t.Run(writer.name, func(t *testing.T) {
			requireSameReadings(t, asked(t, writer, recipientInVault), asked(t, writer, recipientMissing))
		})
	}
	rig.requireNothingReached(t)
	rig.accessDown.Store(true)
	for _, login := range []string{recipientOutside, recipientLimited} {
		t.Run(login+" while no registration can be read", func(t *testing.T) {
			requireSameReadings(t, asked(t, rig.person(login), recipientInVault), asked(t, rig.person(login), recipientMissing))
		})
	}
}

func TestAnEditThatNamesAHiddenSessionReadsAsOneThatNamesAMissingSession(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true})
	writer := rig.person(recipientOutside)
	edited := func(session string) map[string]string {
		issue := rig.newIssue(t)
		comment := requireComment(t, writer.send(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments",
			map[string]any{"body": "Please look at this."}), http.StatusCreated)
		answer := writer.send(t, http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]any{"body": naming(session)})
		requireComment(t, answer, http.StatusOK)
		rig.requireFailedMention(t, comment.ID, session, 1)
		readings := rig.commentReadings(t, writer, issue, comment.ID)
		readings["the edit's answer"] = readingOf(answer)
		for name, text := range readings {
			readings[name] = readingWithout(text, issue, session)
		}
		return readings
	}
	requireSameReadings(t, edited(recipientInVault), edited(recipientMissing))
	rig.requireNothingReached(t)
}

func TestAWithheldMentionWaitsForItsWritersRetry(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{relay: true})
	writer := rig.person(recipientOutside)
	comment := requireComment(t, writer.send(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/comments",
		mentioning("session:"+recipientInVault)), http.StatusCreated)
	rig.requireFailedMention(t, comment.ID, recipientInVault, 1)

	seedMember(t, rig.database, rig.storeDeps(), recipientOutside, "full", "VAULT")
	rig.requireNothingReached(t)
	rig.requireFailedMention(t, comment.ID, recipientInVault, 1)

	if retry := writer.send(t, http.MethodPost, "/api/v2/comments/"+comment.ID+"/deliveries",
		map[string]any{"delivery": "btw"}); retry.Code != http.StatusCreated {
		t.Fatalf("retry after the grant: %d %s", retry.Code, retry.Body.String())
	}
	awaitRelayAndOutboxIdle(t, rig.database)
	attempts := rig.mentionAttempts(t, comment.ID)
	if len(attempts) != 2 || attempts[1].State != model.DeliveryStateSent || deref(attempts[1].SessionID) != recipientInVault {
		t.Errorf("the attempts after the grant are %+v, want the second sent to %s", attempts, recipientInVault)
	}
	if targets := rig.sends.targets(); !slices.Equal(targets, []string{recipientInVault}) {
		t.Errorf("the listener was sent the comment for %v, want the retry alone", targets)
	}
}

func TestAHiddenMentionLeavesTheOthersOfItsCommentAlone(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{})
	const openRole = "reviewer-of-the-open"
	rig.hold(openRole, recipientInOpen)
	hidden, open, vacant, held := "session:"+recipientInVault, "session:"+recipientInOpen, "role:"+recipientVacantRole, "role:"+openRole
	for login, reached := range map[string]string{recipientOutside: model.DeliveryStateFailed, recipientInsider: model.DeliveryStateSent} {
		t.Run(login, func(t *testing.T) {
			comment := requireComment(t, rig.person(login).send(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/comments",
				mentioning(hidden, open, vacant, held, "person:"+recipientElsewhere)), http.StatusCreated)
			rig.relayOnce(t, comment.ID)
			states, holder := map[string]string{}, ""
			for _, attempt := range rig.mentionAttempts(t, comment.ID) {
				states[attempt.Target] = attempt.State
				if attempt.Target == held {
					holder = deref(attempt.SessionID)
				}
			}
			want := map[string]string{
				hidden: reached, open: model.DeliveryStateSent, vacant: model.DeliveryStateFailed, held: model.DeliveryStateSent,
			}
			if !maps.Equal(states, want) || holder != recipientInOpen {
				t.Errorf("the comment's mentions end as %v with %q for the held role, want %v with %s", states, holder, want, recipientInOpen)
			}
			unread := rig.person(recipientElsewhere).send(t, http.MethodGet, "/api/v1/me/replies", nil)
			if !slices.ContainsFunc(decodeBody[displaymodel.MyRepliesResponse](t, unread).Rows, func(row displaymodel.MyReplyRow) bool {
				return row.ThreadID == comment.ID
			}) {
				t.Errorf("the Inbox of the person whom the comment mentions is %d %s, want the comment in it", unread.Code, unread.Body.String())
			}
		})
	}
}

func TestOnlyASessionThatAWriteNamesOrAddsRefusesIt(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{})
	person, agent := rig.person(recipientOutside), rig.personlessAgent()
	question := func(writer messageWriter) string {
		answer := writer.send(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/asks", map[string]any{"question": "Should we ship?"})
		if answer.Code != http.StatusCreated {
			t.Fatalf("%s asks: %d %s", writer.name, answer.Code, answer.Body.String())
		}
		return decodeBody[model.Ask](t, answer).ID
	}
	ofTheAgent, ofThePerson := question(agent), question(person)
	seedExec(t, rig.database, "a follower of the person's question", `insert into ask_followers (ask_id, session_id) values ($1, $2)`,
		ofThePerson, recipientInOpen)
	inThread := func(ask string) map[string]any { return map[string]any{"body": "The build is green.", "ask_id": ask} }
	rig.accessDown.Store(true)
	for _, row := range []struct {
		name   string
		writer messageWriter
		body   map[string]any
		want   int
	}{
		{"a reply that a follower gets", person, inThread(ofThePerson), http.StatusCreated},
		{"an agent's comment in no question's thread", agent, map[string]any{"body": "The build is green."}, http.StatusCreated},
		{"an agent's reply to the question that it follows", agent, inThread(ofTheAgent), http.StatusCreated},
		{"an agent's reply that makes it a follower", agent, inThread(ofThePerson), http.StatusServiceUnavailable},
		{"a comment that mentions a session", person, mentioning("session:" + recipientInOpen), http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := row.writer.send(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", row.body)
			if answer.Code != row.want {
				t.Errorf("while no registration can be read it answers %d %s, want %d", answer.Code, answer.Body.String(), row.want)
			}
		})
	}
}

// runOutbox publishes the rig's events, and reads each receiving registration from the rig's listener.
// rigRoles answers the outbox with the role holders of the rig, each of which is live.
type rigRoles struct {
	claimedRole
	rig *messageRecipientRig
}

func (roles rigRoles) RoleClaim(_ context.Context, role string) (envoystore.RoleClaim, error) {
	return envoystore.RoleClaim{HolderSessionID: roles.rig.holderOf(role)}, nil
}

func (rig *messageRecipientRig) runOutbox(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(store.WithSystemWork(context.Background()))
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(withRecipientAccess(outbox.Deps{
			Store: rig.database, Publisher: rig.published, Broker: rig.served.deps.Events, Listen: rig.database.Pool.Listener,
			RoleClaims: rigRoles{rig: rig}, Sessions: rigRoles{rig: rig}, RecipientCredential: rig.served.receivingActor,
		})).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the outbox to stop once cancelled", stopped)
	})
}

type answerEvent struct {
	ID        int64
	Published bool
	Tries     int
}

func (rig *messageRecipientRig) awaitAnswerEvent(t *testing.T, askID, what string, reached func(answerEvent) bool) answerEvent {
	t.Helper()
	return testwait.Until(t, "the outbox "+what+" the answer of question "+askID, func() (answerEvent, bool) {
		var event answerEvent
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select id, published_at is not null, attempt_count from events
			where type = 'ask.answered' and payload->>'id' = $1 order by id desc limit 1
		`, askID).Scan(&event.ID, &event.Published, &event.Tries); err != nil {
			t.Fatalf("read the answer of question %s: %v", askID, err)
		}
		return event, reached(event)
	})
}

// requireAnswerCopies checks how many copies of the question's answer each session's own subject got, and how many wait for
// the next holder of each role.
func (rig *messageRecipientRig) requireAnswerCopies(t *testing.T, askID string, want map[string]int) {
	t.Helper()
	event := rig.awaitAnswerEvent(t, askID, "publishes", func(event answerEvent) bool { return event.Published })
	got := map[string]int{}
	rig.published.mu.Lock()
	defer rig.published.mu.Unlock()
	for name := range want {
		role, waits := strings.CutPrefix(name, "role:")
		got[name] = 0
		for index, item := range rig.published.items {
			subject := rig.published.subjects[index]
			if item.EventID != fmt.Sprintf("dispatch-%d", event.ID) {
				continue
			}
			if waits && item.Topic == contracts.RoleTopicPrefix+role && !strings.HasPrefix(subject, contracts.AgentTopicPrefix) ||
				!waits && subject == contracts.LegacyAgentSubject(name) {
				got[name]++
			}
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("the answer of question %s reached %v, want %v", askID, got, want)
	}
}

func (rig *messageRecipientRig) answerIn(t *testing.T, version, login, askID, text string) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"selected": []string{"Ship"}, "text": text, "expected_edited_at": nil}
	if version == "v1" {
		return rig.person(login).send(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer", body)
	}
	body["state"] = "answered"
	return rig.person(login).send(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", body)
}

func TestAnAnswerReachesNoHiddenSessionThatItNames(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{})
	rig.runOutbox(t)
	outsider := rig.person(recipientOutside)
	for _, version := range []string{"v1", "v2"} {
		for _, unread := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, registrations unread: %t", version, unread), func(t *testing.T) {
				defer rig.accessDown.Store(false)
				asks, readings := map[string]string{}, map[string]map[string]string{}
				for _, session := range []string{recipientInVault, recipientMissing} {
					issue := rig.newIssue(t)
					askID := createChangeableAsk(t, rig.handler, issue).ID
					rig.accessDown.Store(unread)
					answer := rig.answerIn(t, version, recipientOutside, askID, naming(session)+" "+naming(recipientInOpen))
					if answer.Code != http.StatusOK {
						t.Fatalf("an answer that names %s: %d %s, want 200", session, answer.Code, answer.Body.String())
					}
					if unread {
						if event := rig.awaitAnswerEvent(t, askID, "tries", func(event answerEvent) bool { return event.Published || event.Tries > 0 }); event.Published {
							t.Errorf("the answer that names %s is done with while no registration can be read, want it kept", session)
						}
					}
					rig.accessDown.Store(false)
					asks[session], readings[session] = askID, map[string]string{
						"the answer":      readingOf(answer),
						"the question":    readingOf(outsider.send(t, http.MethodGet, "/api/v2/asks/"+askID+"?include=thread", nil)),
						"the v1 question": readingOf(outsider.send(t, http.MethodGet, "/api/v1/asks/"+askID, nil)),
						"the event":       eventsOfFamily(t, outsider.send(t, http.MethodGet, "/api/v1/issues/"+issue+"/events?limit=50", nil), "ask.answered"),
					}
					for name, text := range readings[session] {
						readings[session][name] = readingWithout(text, issue, session)
					}
					if want := `"named_targets":["session:<session>","session:` + recipientInOpen + `"]`; !strings.Contains(readings[session]["the event"], want) {
						t.Errorf("the event of the answer that names %s is %s, want %s in it", session, readings[session]["the event"], want)
					}
				}
				requireSameReadings(t, readings[recipientInVault], readings[recipientMissing])
				rig.requireAnswerCopies(t, asks[recipientInVault], map[string]int{recipientInVault: 0, recipientInOpen: 1})
				rig.requireAnswerCopies(t, asks[recipientMissing], map[string]int{recipientMissing: 1, recipientInOpen: 1})
			})
		}
	}

	t.Run("its writer sees the session", func(t *testing.T) {
		askID := createChangeableAsk(t, rig.handler, rig.issue).ID
		if answer := rig.answerIn(t, "v1", recipientInsider, askID, naming(recipientInVault)); answer.Code != http.StatusOK {
			t.Fatalf("answer: %d %s", answer.Code, answer.Body.String())
		}
		rig.requireAnswerCopies(t, askID, map[string]int{recipientInVault: 1})
	})
	const role = "role:" + recipientVaultRole
	for _, tc := range []struct {
		name, writer string
		routed       bool
		want         map[string]int
	}{
		{"a role whose holder its writer sees", recipientInsider, false, map[string]int{recipientInVault: 1, role: 0}},
		{"a role whose holder is hidden from its writer", recipientOutside, false, map[string]int{recipientInVault: 0, role: 1}},
		{"a role that the issue's route names too", recipientOutside, true, map[string]int{recipientInVault: 1, role: 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := rig.newIssue(t)
			if tc.routed {
				seedExec(t, rig.database, "the issue's route", `update issues set route = $2 where key = $1`, issue, role)
			}
			askID := createChangeableAsk(t, rig.handler, issue).ID
			text := "Please look at this, [@Reviewer](dispatch://role/" + recipientVaultRole + ")."
			if answer := rig.answerIn(t, "v1", tc.writer, askID, text); answer.Code != http.StatusOK {
				t.Fatalf("answer: %d %s", answer.Code, answer.Body.String())
			}
			rig.requireAnswerCopies(t, askID, tc.want)
		})
	}
	t.Run("the hidden session follows the question", func(t *testing.T) {
		askID := createChangeableAsk(t, rig.handler, rig.issue).ID
		seedExec(t, rig.database, "the hidden follower", `insert into ask_followers (ask_id, session_id) values ($1, $2)`, askID, recipientInVault)
		if answer := rig.answerIn(t, "v1", recipientOutside, askID, naming(recipientInVault)); answer.Code != http.StatusOK {
			t.Fatalf("answer: %d %s", answer.Code, answer.Body.String())
		}
		rig.requireAnswerCopies(t, askID, map[string]int{recipientInVault: 1})
	})
}

func TestAnAnswerIsRefusedByASessionItNamesThatMayNotReadTheQuestion(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{})
	rig.runOutbox(t)
	question := func(t *testing.T) string {
		answer := rig.person(recipientInsider).send(t, http.MethodPost, "/api/v1/issues/"+rig.vaultIssue+"/asks", map[string]any{
			"question": "Should we ship?", "options": []map[string]string{{"label": "Ship"}, {"label": "Hold"}},
		})
		if answer.Code != http.StatusCreated {
			t.Fatalf("ask on an issue of VAULT: %d %s", answer.Code, answer.Body.String())
		}
		return decodeBody[model.Ask](t, answer).ID
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			defer rig.accessDown.Store(false)
			askID := question(t)
			refused := rig.answerIn(t, version, recipientInsider, askID, naming(recipientInOpen))
			if refused.Code != http.StatusForbidden || responseCode(t, refused) != "SESSION_OUTSIDE_PROJECT" {
				t.Errorf("an answer that names a session outside VAULT: %d %s, want 403 SESSION_OUTSIDE_PROJECT", refused.Code, refused.Body.String())
			}
			if recorded := answeredParties(t, rig.database, askID); len(recorded) != 0 {
				t.Fatalf("the refused answer appended %+v, want nothing written", recorded)
			}
			rig.accessDown.Store(true)
			if taken := rig.answerIn(t, version, recipientInsider, askID, naming(recipientInOpen)); taken.Code != http.StatusOK {
				t.Fatalf("the same answer while no registration can be read: %d %s, want 200", taken.Code, taken.Body.String())
			}
			rig.accessDown.Store(false)
			rig.requireAnswerCopies(t, askID, map[string]int{recipientInOpen: 0})
		})
	}
	t.Run("a follower that the answer does not name", func(t *testing.T) {
		askID := question(t)
		seedExec(t, rig.database, "a follower outside VAULT", `insert into ask_followers (ask_id, session_id) values ($1, $2)`, askID, recipientInOpen)
		if taken := rig.answerIn(t, "v1", recipientInsider, askID, "Ship it."); taken.Code != http.StatusOK {
			t.Fatalf("an answer that a follower may not read: %d %s, want 200", taken.Code, taken.Body.String())
		}
		rig.requireAnswerCopies(t, askID, map[string]int{recipientInOpen: 0})
	})
}

func TestAnAnswerThatNamesALimitedPersonsSessionIsRefusedWhileEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	const session = "session-of-a-limited-person"
	rig := newMessageRecipientRig(t, messageRecipientOptions{
		everythingPublic: true,
		registered:       map[string]listenerwire.SessionCredential{session: {Person: recipientLimited, Projects: []string{"OPEN"}, Broker: true}},
	})
	seedMember(t, rig.database, rig.storeDeps(), recipientLimited, "restricted", "OPEN")
	for issue, want := range map[string]int{rig.vaultIssue: http.StatusForbidden, rig.issue: http.StatusOK} {
		askID := createChangeableAsk(t, rig.handler, issue).ID
		answer := rig.answerIn(t, "v1", recipientOutside, askID, naming(session))
		if answer.Code != want || want == http.StatusForbidden && responseCode(t, answer) != "SESSION_OUTSIDE_PROJECT" {
			t.Errorf("a full member's answer on %s that names the session: %d %s, want %d", issue, answer.Code, answer.Body.String(), want)
		}
		if want == http.StatusForbidden && len(answeredParties(t, rig.database, askID)) != 0 {
			t.Errorf("the refused answer on %s is stored", issue)
		}
	}
}

func TestAWriteToASessionIsRefusedWhereNoListenerIsConfigured(t *testing.T) {
	t.Parallel()
	rig := newMessageRecipientRig(t, messageRecipientOptions{})
	rig.served.deps.Envoy = nil
	before := eventHead(t, rig.database)
	written := rig.person(recipientInsider).send(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/messages", messageTo("session:"+recipientInOpen))
	if written.Code != http.StatusServiceUnavailable || responseCode(t, written) != "ENVOY_UNAVAILABLE" {
		t.Errorf("a message to a session whose registration cannot be read: %d %s, want 503 ENVOY_UNAVAILABLE", written.Code, written.Body.String())
	}
	if after := eventHead(t, rig.database); after != before {
		t.Errorf("the refused message moved the event log from %d to %d", before, after)
	}
}
