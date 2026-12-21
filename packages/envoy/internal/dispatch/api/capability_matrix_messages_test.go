package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The projects of the messages family's states: matrixMessages, public, and
// matrixMessagesPrivate, private and owned by brokerTestPerson.
const (
	matrixMessages        = "MXMSG"
	matrixMessagesPrivate = "MXMSGP"
)

// The issues the messages family's fill files in matrixMessages, by their number there, and the
// one it files in matrixMessagesPrivate, matrixMessagesPrivate-1.
const (
	matrixMessagedIssue = iota + 1
	matrixOtherMessagedIssue
	matrixClosedMessagedIssue
)

// matrixMessagedKey is the key of the issue numbered number in matrixMessages.
func matrixMessagedKey(number int) string {
	return matrixMessages + "-" + strconv.Itoa(number)
}

// The messages the messages family's fill writes, each under the id matrixMessageID gives its
// number. On matrixMessagedIssue unless named: the message replies answer, a message of
// matrixOtherMessagedIssue, a message its author deleted, a direct message to matrixRecipient,
// then the messages the corrections ask about: one by brokerTestSession, one by
// capabilityActingSession, one by brokerTestPerson, a direct message by brokerTestSession, one by
// brokerTestSession it deleted, one of matrixMessagesPrivate-1, one a body naming another session
// asks about, and a direct message whose node names brokerTestPerson its one party, each of the
// last five by brokerTestSession; and last, one by brokerTestPerson sent to matrixRecipient.
const (
	matrixRootMessage = iota + 1
	matrixOtherIssueMessage
	matrixWithdrawnMessage
	matrixDirectMessage
	matrixSessionMessage
	matrixActingMessage
	matrixPersonMessage
	matrixSessionDirectMessage
	matrixSessionWithdrawnMessage
	matrixPrivateMessage
	matrixMismatchMessage
	matrixStatedDirectMessage
	matrixTargetedIssueMessage
)

// matrixMessageID is the id of the message numbered number.
func matrixMessageID(number int) string {
	return chosenID("e55a6e00", number)
}

// matrixRecipient is the session the direct messages go to, the one sessionListener serves.
const matrixRecipient = "s1"

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "messages",
	private: matrixMessagesPrivate,
	public:  matrixMessages,
	options: func(t *testing.T) testServerOptions {
		return testServerOptions{envoyURL: matrixMessagesListener(t, nil).URL}
	},
	fill:  fillCapabilityMatrixMessages,
	cases: capabilityMatrixMessagesCases,
})

func TestCapabilityMatrixMessages(t *testing.T) {
	t.Parallel()
	runCapabilityMatrix(t, "messages")
	// A delivery reply's replier and a send's recipient are the Envoy listener's to say, which no
	// transaction may wrap (packages/envoy/AGENTS.md): every check of the family, by every class,
	// makes no call of it.
	t.Run("listener", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int64
		family := capabilityMatrixFamilies["messages"]
		family.options = func(t *testing.T) testServerOptions {
			return testServerOptions{envoyURL: matrixMessagesListener(t, &calls).URL}
		}
		rig := newCapabilityMatrixRig(t, capabilityMatrixFixture(t), family, "browser")
		for _, class := range rig.classes {
			for _, each := range capabilityMatrixMessagesCases {
				if answered := rig.send(t, class, capabilityRequest(class, each.tool, each.targets, each.policy), nil); answered.response.Code != http.StatusOK {
					t.Errorf("%s on %s as %s: the check answered %d %s, want 200", each.tool, each.state, class.name, answered.response.Code, answered.response.Body)
				}
			}
		}
		if made := calls.Load(); made != 0 {
			t.Errorf("the family's checks made %d calls of the Envoy listener, want none", made)
		}
	})
}

// matrixMessagesListener is a stand-in Envoy listener for which matrixRecipient is live
// (sessionListenerHandler), counting each call it takes in calls where calls is not nil.
func matrixMessagesListener(t *testing.T, calls *atomic.Int64) *httptest.Server {
	t.Helper()
	live := true
	sent := []map[string]any{}
	serve := sessionListenerHandler(t, &live, &sent)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		serve(w, r)
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

// fillCapabilityMatrixMessages files the messages family's states: its two projects, the issues
// of matrixMessages and the one of matrixMessagesPrivate, the close of matrixClosedMessagedIssue,
// the messages in the order of their constants, each targeted one with its first attempt sent and
// matrixStatedDirectMessage with its node, the two deletes, and then matrixMessagesPrivate made
// private.
func fillCapabilityMatrixMessages(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixMessages, matrixMessagesPrivate} {
		requireTaken(t, "create project "+project, fill.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	for _, issue := range []struct{ project, title, key string }{
		{matrixMessages, "An issue the matrix posts on", matrixMessagedKey(matrixMessagedIssue)},
		{matrixMessages, "An issue whose message a reply on another issue names", matrixMessagedKey(matrixOtherMessagedIssue)},
		{matrixMessages, "A closed issue the matrix posts on", matrixMessagedKey(matrixClosedMessagedIssue)},
		{matrixMessagesPrivate, "A private issue whose message the matrix edits", matrixMessagesPrivate + "-1"},
	} {
		body := map[string]any{"project": issue.project, "title": issue.title, "force": true}
		if created := createdIssue(t, "file "+issue.key, fill.asPerson(t, http.MethodPost, "/api/v1/issues", body)); created.Key != issue.key {
			return fmt.Errorf("filed %s, want %s", created.Key, issue.key)
		}
	}
	closed := matrixMessagedKey(matrixClosedMessagedIssue)
	requireTaken(t, "close "+closed, fill.asPerson(t, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}), http.StatusOK)
	person := model.Actor{Kind: "user", ID: brokerTestPerson}
	session := model.Actor{Kind: "session", ID: brokerTestSession}
	acting := model.Actor{Kind: "session", ID: capabilityActingSession}
	posted := matrixMessagedKey(matrixMessagedIssue)
	private := matrixMessagesPrivate + "-1"
	recipient := "session:" + matrixRecipient
	for number, message := range []struct {
		issue, target *string
		author        model.Actor
		body          string
	}{
		matrixRootMessage:             {&posted, nil, person, "The message the matrix's replies answer."},
		matrixOtherIssueMessage:       {new(matrixMessagedKey(matrixOtherMessagedIssue)), nil, person, "A message of another issue."},
		matrixWithdrawnMessage:        {&posted, nil, person, "A message its author deletes."},
		matrixDirectMessage:           {nil, &recipient, person, "Where is the dashboard?"},
		matrixSessionMessage:          {&posted, nil, session, "A message the broker's session wrote."},
		matrixActingMessage:           {&posted, nil, acting, "A message the acting session wrote."},
		matrixPersonMessage:           {&posted, nil, person, "A message the person wrote."},
		matrixSessionDirectMessage:    {nil, &recipient, session, "A direct message the broker's session wrote."},
		matrixSessionWithdrawnMessage: {&posted, nil, session, "A message the broker's session deletes."},
		matrixPrivateMessage:          {&private, nil, session, "A message of a private issue."},
		matrixMismatchMessage:         {&posted, nil, session, "A message a body naming another session asks about."},
		matrixStatedDirectMessage:     {nil, &recipient, session, "A direct message whose conversation is the person's."},
		matrixTargetedIssueMessage:    {&posted, &recipient, person, "A message of the issue sent to a session."},
	} {
		if number == 0 {
			continue
		}
		author, err := json.Marshal(message.author)
		if err != nil {
			return err
		}
		id := matrixMessageID(number)
		insert := `insert into messages (id, issue_key, author, body, target) values ($1::uuid, $2, $3::jsonb, $4, $5)`
		if number == matrixStatedDirectMessage {
			err = writeStatedMessage(fill, id, message.author, []string{"person:" + brokerTestPerson}, insert, id, message.issue, author, message.body, message.target)
		} else {
			err = fill.exec("message "+id, insert, id, message.issue, author, message.body, message.target)
		}
		if err != nil {
			return err
		}
		if message.target != nil {
			if err := fill.exec("the first attempt of message "+id, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
				values ($1::uuid, 1, 'btw', $2, 'sent', $3::jsonb)`, id, matrixRecipient, author); err != nil {
				return err
			}
		}
	}
	requireTaken(t, "delete the person's message", fill.asPerson(t, http.MethodDelete, "/api/v1/messages/"+matrixMessageID(matrixWithdrawnMessage), nil), http.StatusOK)
	withdrawn := httptest.NewRecorder()
	fill.handler.ServeHTTP(withdrawn, brokerRequest(t, http.MethodDelete, "/api/v1/messages/"+matrixMessageID(matrixSessionWithdrawnMessage),
		map[string]any{"actor": session}, "Bearer agent-token", ""))
	requireTaken(t, "delete the session's message", withdrawn, http.StatusOK)
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixMessagesPrivate, brokerTestPerson, person); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixMessagesPrivate, model.ProjectPrivate, person); err != nil {
		return err
	}
	return tx.Commit(fill.ctx)
}

// writeStatedMessage writes message id's row by insert with args, and with it the node a message's
// write states (planMessageNode), naming parties and author: queued before the row and its cause
// after it (graphstore.QueueNodes, graphstore.QueueCaused), in one transaction, with no event, since
// the fill records none (graphstore.NoEvent). The node is dated with the row's created_at.
func writeStatedMessage(fill capabilityMatrixFill, id string, author model.Actor, parties []string, insert string, args ...any) error {
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	var at time.Time
	if err := tx.QueryRow(fill.ctx, `select now()`).Scan(&at); err != nil {
		return fmt.Errorf("read the time of message %s: %w", id, err)
	}
	node := graphstore.PlanUncaused([]graphstore.Node{graphstore.Created(graphstore.MessageNode(id, "", parties, author, at))}, nil)
	if err := store.RunWrite(fill.ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, node)
		b.Queue("message "+id, insert, args...)
		graphstore.QueueCaused(b, node, graphstore.NoEvent)
		return nil
	}); err != nil {
		return fmt.Errorf("write message %s and its node: %w", id, err)
	}
	return tx.Commit(fill.ctx)
}

// matrixMessagesWant is the messages family's want of class: gate's denial where gate names the
// class, else its own want in byClass, else writer.
func matrixMessagesWant(gate map[string]matrixWant, writer matrixWant, byClass map[string]matrixWant) func(credentialClass) matrixWant {
	return func(class credentialClass) matrixWant {
		if want, gated := gate[class.name]; gated {
			return want
		}
		if want, named := byClass[class.name]; named {
			return want
		}
		return writer
	}
}

// matrixPersonRouteGate is matrixIssuesGate on a route that declares the person scope: each class
// whose credential does not hold it is refused 403 OAUTH_SCOPE_REQUIRED (gateRouteScopes) before
// the signed-in person's rule.
var matrixPersonRouteGate = map[string]matrixWant{
	"read-only-broker":   wantDenied("READ_ONLY_TOKEN"),
	"cut":                wantDenied("READ_ONLY_TOKEN"),
	"read-only-personal": wantDenied("READ_ONLY_TOKEN"),
	"results-only":       wantDenied("RESULTS_ONLY_TOKEN"),
	"approve-only":       wantDenied("APPROVE_ONLY_TOKEN"),
	"service-broker":     wantDenied("OAUTH_SCOPE_REQUIRED"),
	"project-scoped":     wantDenied("OAUTH_SCOPE_REQUIRED"),
	"shared-agent":       wantDenied("OAUTH_SCOPE_REQUIRED"),
	"service-token":      wantDenied("OAUTH_SCOPE_REQUIRED"),
}

// The classes allowed to correct a message by its author: capabilityActingSession's, which each
// class that proves no session names, and brokerTestPerson's, which the browser sign-in is.
var (
	matrixActingAuthor = map[string]matrixWant{
		"writing-personal": wantAllowed(), "shared-agent": wantAllowed(), "service-token": wantAllowed(),
	}
	matrixPersonAuthor = map[string]matrixWant{"browser": wantAllowed()}
)

// matrixSessionAuthorWant is a correction of a message by brokerTestSession, which a broker token
// proves: refused 403 NOT_AUTHOR to each other writer, and want to each class that writes as that
// session.
func matrixSessionAuthorWant(want matrixWant) func(credentialClass) matrixWant {
	return matrixMessagesWant(matrixIssuesGate, wantDenied("NOT_AUTHOR"), map[string]matrixWant{
		"person-broker": want, "project-scoped": want, "box-sign-in": want,
	})
}

// matrixUnreadableTarget is the answer of a target no class but the browser sign-in reads: the
// project-scoped class is refused 403 PROJECT_SCOPE by the project check, as for a missing one.
var matrixUnreadableTarget = map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE")}

// matrixDirectCorrection is a correction of matrixSessionDirectMessage, a direct message by
// brokerTestSession whose node the fill does not write. A conversation whose parties nothing
// states passes no viewer once a project is private (access.PartyClause), so each class, the
// classes writing as its author included, is answered as for a missing message, but the
// project-scoped class, which the project check refuses 403 PROJECT_SCOPE first, as a missing
// one.
var matrixDirectCorrection = matrixMessagesWant(matrixIssuesGate, wantTargetHidden(), map[string]matrixWant{
	"project-scoped": wantDenied("PROJECT_SCOPE"),
})

// matrixStatedDirectCorrection is a correction of matrixStatedDirectMessage, a direct message by
// brokerTestSession whose node names brokerTestPerson its one party, so every viewer that is not a
// restricted member reads it (access.PartyClause): refused 403 PROJECT_SCOPE to the project-scoped
// class by the project check, 409 NOT_AN_ISSUE_MESSAGE to each other class that writes as that
// session, and 403 NOT_AUTHOR to each other writer, whose author rule comes first
// (messageCorrectionRefusal).
var matrixStatedDirectCorrection = matrixMessagesWant(matrixIssuesGate, wantDenied("NOT_AUTHOR"), map[string]matrixWant{
	"person-broker": wantDenied("NOT_AN_ISSUE_MESSAGE"), "box-sign-in": wantDenied("NOT_AN_ISSUE_MESSAGE"),
	"project-scoped": wantDenied("PROJECT_SCOPE"),
})

// matrixPrivateMessageCorrection is a correction of a message of the private project, which the
// broker's session wrote and only the browser sign-in reads: 403 NOT_AUTHOR to the browser
// sign-in, 403 PROJECT_SCOPE to the project-scoped class by the project check, and to each other
// class, the classes writing as its author included, the answer of a missing message, which the
// call gives before its author rule.
var matrixPrivateMessageCorrection = matrixMessagesWant(matrixIssuesGate, wantTargetNotReadable(), map[string]matrixWant{
	"browser": wantDenied("NOT_AUTHOR"), "project-scoped": wantDenied("PROJECT_SCOPE"),
})

// The prose the call carries and the check leaves out, as a client sends no prose to a check.
var (
	matrixPostBody = map[string]any{"body": "A post the matrix makes."}
	matrixEditBody = map[string]any{"body": "An edit the matrix makes."}
)

// capabilityMatrixMessagesCases are the messages family's cases: a message on an issue and a
// delivery reply (dispatch_message's two rows), a send to a session, and a message's edit and
// delete, each on the states the census's rules of their routes refuse on.
var capabilityMatrixMessagesCases = []capabilityMatrixCase{
	{tool: "dispatch_message", state: "post", traced: true,
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixIssuesGate, wantAllowed(), nil)},
	{tool: "dispatch_message", state: "reply", traced: true,
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"in_reply_to": matrixMessageID(matrixRootMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixIssuesGate, wantAllowed(), nil)},
	{tool: "dispatch_message", state: "reply-to-another-issues-message",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"in_reply_to": matrixMessageID(matrixOtherIssueMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixIssuesGate, wantDenied("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_message", state: "reply-to-a-deleted-message",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"in_reply_to": matrixMessageID(matrixWithdrawnMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixIssuesGate, wantDenied("POST_DELETED"), nil)},
	{tool: "dispatch_message", state: "on-a-closed-issue",
		targets: map[string]string{"issue": matrixMessagedKey(matrixClosedMessagedIssue)}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixIssuesGate, wantAllowed(), nil)},
	{tool: "dispatch_message", state: "on-a-private-issue",
		targets: map[string]string{"issue": matrixMessagesPrivate + "-1"}, withheld: matrixPostBody,
		want:   matrixMessagesWant(matrixIssuesGate, wantTargetNotReadable(), map[string]matrixWant{"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE")}),
		unseen: &matrixUnseenTarget},
	{tool: "dispatch_message", state: "on-a-missing-issue",
		targets: map[string]string{"issue": matrixMessagedKey(999)}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixIssuesGate, wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_message", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixIssuesGate, wantAllowed(), matrixProvingSession)},
	{tool: "dispatch_message", state: "blank-body",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"body": "   "},
		want:       matrixMessagesWant(matrixIssuesGate, wantDenied("INVALID_MESSAGE"), nil),
		restricted: matrixBodyBeforeTheTarget("INVALID_MESSAGE")},
	{tool: "dispatch_message", state: "body-holding-an-ask-block",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"body": theDecisionBlock},
		want:       matrixMessagesWant(matrixIssuesGate, wantDenied("DECISION_BLOCK_IN_BODY"), nil),
		restricted: matrixBodyBeforeTheTarget("DECISION_BLOCK_IN_BODY")},
	{tool: "dispatch_message", state: "delivery-reply",
		targets: map[string]string{"in_reply_to": matrixMessageID(matrixDirectMessage)}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixIssuesGate, wantDenied("REPLY_FORBIDDEN"), nil),
		// A delivery reply's body is refused before the message it replies to is read.
		restricted: new(wantDenied("REPLY_FORBIDDEN"))},
	{tool: "dispatch_message", state: "delivery-reply-to-a-missing-message",
		targets: map[string]string{"in_reply_to": capabilityMissingID}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixIssuesGate, wantTargetNotReadable(), map[string]matrixWant{"browser": wantDenied("REPLY_FORBIDDEN")})},
	// A person's reply that names no target goes where its thread's root went (threadRootDelivery),
	// so the browser sign-in's reply is a targeted send, which reads its attempt again under the
	// send's claim after the commit (messageSendAtCall); a session's reply takes no target.
	{tool: "dispatch_message", state: "persons-reply-in-a-targeted-thread",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"in_reply_to": matrixMessageID(matrixTargetedIssueMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixIssuesGate, wantAllowed(), map[string]matrixWant{"browser": wantRuleAtCall("NOT_FOUND")})},
	// Messages on capabilityTitled, an issue of brokerTestProject, the one project the delegated
	// class's token names: the delegation admits the post, and refuses the delegated class a reply
	// to a message of another project (delegatedTargetRefusal), which every other class meets as a
	// reply to another issue's message.
	{tool: "dispatch_message", state: "in-the-delegated-project",
		targets: map[string]string{"issue": capabilityTitled}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixIssuesGate, wantAllowed(), nil), delegated: &matrixDelegatedAllowed},
	{tool: "dispatch_message", state: "in-the-delegated-project-replying-to-another-projects-message",
		targets: map[string]string{"issue": capabilityTitled}, policy: map[string]any{"in_reply_to": matrixMessageID(matrixRootMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixIssuesGate, wantDenied("MESSAGE_INPUT"), nil)},

	// A send to a session is targeted, so its settle's read of the attempt under its claim is the
	// call's alone (messageSendAtCall).
	{tool: "dispatch_send_to_agent", state: "send", traced: true,
		targets: map[string]string{"session": matrixRecipient}, policy: map[string]any{"delivery": "btw"}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixPersonRouteGate, wantRuleAtCall("NOT_FOUND"), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-in-its-conversation",
		targets: map[string]string{"session": matrixRecipient}, policy: map[string]any{"delivery": "btw", "in_reply_to": matrixMessageID(matrixDirectMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixPersonRouteGate, wantRuleAtCall("NOT_FOUND"), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-outside-its-conversation",
		targets: map[string]string{"session": matrixRecipient}, policy: map[string]any{"delivery": "btw", "in_reply_to": matrixMessageID(matrixRootMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixPersonRouteGate, wantDenied("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_send_to_agent", state: "body-holding-an-ask-block",
		targets: map[string]string{"session": matrixRecipient}, policy: map[string]any{"delivery": "btw", "body": theDecisionBlock},
		want: matrixMessagesWant(matrixPersonRouteGate, wantDenied("DECISION_BLOCK_IN_BODY"), nil)},

	{tool: "dispatch_edit_message", state: "own-session-message", traced: true,
		targets: map[string]string{"message": matrixMessageID(matrixSessionMessage)}, withheld: matrixEditBody,
		want: matrixSessionAuthorWant(wantAllowed())},
	{tool: "dispatch_edit_message", state: "own-acting-message",
		targets: map[string]string{"message": matrixMessageID(matrixActingMessage)}, withheld: matrixEditBody,
		want: matrixMessagesWant(matrixIssuesGate, wantDenied("NOT_AUTHOR"), matrixActingAuthor)},
	{tool: "dispatch_edit_message", state: "own-person-message",
		targets: map[string]string{"message": matrixMessageID(matrixPersonMessage)}, withheld: matrixEditBody,
		want: matrixMessagesWant(matrixIssuesGate, wantDenied("NOT_AUTHOR"), matrixPersonAuthor)},
	{tool: "dispatch_edit_message", state: "direct-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionDirectMessage)}, withheld: matrixEditBody,
		want: matrixDirectCorrection},
	{tool: "dispatch_edit_message", state: "stated-direct-message",
		targets: map[string]string{"message": matrixMessageID(matrixStatedDirectMessage)}, withheld: matrixEditBody,
		want: matrixStatedDirectCorrection},
	{tool: "dispatch_edit_message", state: "deleted-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionWithdrawnMessage)}, withheld: matrixEditBody,
		want: matrixSessionAuthorWant(wantDenied("POST_DELETED"))},
	{tool: "dispatch_edit_message", state: "missing-message",
		targets: map[string]string{"message": capabilityMissingID}, withheld: matrixEditBody,
		want: matrixMessagesWant(matrixIssuesGate, wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_edit_message", state: "private-message",
		targets: map[string]string{"message": matrixMessageID(matrixPrivateMessage)}, withheld: matrixEditBody,
		want: matrixPrivateMessageCorrection},
	{tool: "dispatch_edit_message", state: "actor-of-another-session",
		targets: map[string]string{"message": matrixMessageID(matrixMismatchMessage)}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession}, withheld: matrixEditBody,
		want: matrixMessagesWant(matrixIssuesGate, wantDenied("NOT_AUTHOR"), matrixProvingSession)},
	{tool: "dispatch_edit_message", state: "blank-body",
		targets: map[string]string{"message": matrixMessageID(matrixSessionMessage)}, policy: map[string]any{"body": "   "},
		want: matrixMessagesWant(matrixIssuesGate, wantDenied("INVALID_MESSAGE"), nil)},
	{tool: "dispatch_edit_message", state: "body-holding-an-ask-block",
		targets: map[string]string{"message": matrixMessageID(matrixSessionMessage)}, policy: map[string]any{"body": theDecisionBlock},
		want: matrixMessagesWant(matrixIssuesGate, wantDenied("DECISION_BLOCK_IN_BODY"), nil)},

	{tool: "dispatch_delete_message", state: "own-session-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionMessage)},
		want:    matrixSessionAuthorWant(wantAllowed())},
	{tool: "dispatch_delete_message", state: "own-acting-message",
		targets: map[string]string{"message": matrixMessageID(matrixActingMessage)},
		want:    matrixMessagesWant(matrixIssuesGate, wantDenied("NOT_AUTHOR"), matrixActingAuthor)},
	{tool: "dispatch_delete_message", state: "own-person-message",
		targets: map[string]string{"message": matrixMessageID(matrixPersonMessage)},
		want:    matrixMessagesWant(matrixIssuesGate, wantDenied("NOT_AUTHOR"), matrixPersonAuthor)},
	{tool: "dispatch_delete_message", state: "direct-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionDirectMessage)},
		want:    matrixDirectCorrection},
	{tool: "dispatch_delete_message", state: "stated-direct-message",
		targets: map[string]string{"message": matrixMessageID(matrixStatedDirectMessage)},
		want:    matrixStatedDirectCorrection},
	{tool: "dispatch_delete_message", state: "deleted-message",
		targets: map[string]string{"message": matrixMessageID(matrixSessionWithdrawnMessage)},
		want:    matrixSessionAuthorWant(wantDenied("POST_DELETED"))},
	{tool: "dispatch_delete_message", state: "actor-of-another-session",
		targets: map[string]string{"message": matrixMessageID(matrixMismatchMessage)}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixMessagesWant(matrixIssuesGate, wantDenied("NOT_AUTHOR"), matrixProvingSession)},
	{tool: "dispatch_delete_message", state: "missing-message",
		targets: map[string]string{"message": capabilityMissingID},
		want:    matrixMessagesWant(matrixIssuesGate, wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_delete_message", state: "private-message",
		targets: map[string]string{"message": matrixMessageID(matrixPrivateMessage)},
		want:    matrixPrivateMessageCorrection},
}

var _ = capabilityMatrixStates{
	"api.sessionActorOf": {cases: []string{"dispatch_message/actor-of-another-session",
		"dispatch_edit_message/actor-of-another-session", "dispatch_delete_message/actor-of-another-session"}},
	"api.notTheAuthorRefusal":      {cases: []string{"dispatch_edit_message/own-acting-message", "dispatch_delete_message/own-acting-message"}},
	"api.messageCorrectionRefusal": {cases: []string{"dispatch_edit_message/stated-direct-message", "dispatch_delete_message/stated-direct-message"}},
	"api.withdrawnMessageRefusal": {cases: []string{"dispatch_message/reply-to-a-deleted-message",
		"dispatch_edit_message/deleted-message", "dispatch_delete_message/deleted-message"}},
	"POST /api/v2/agents/{session_id}/messages api.withdrawnMessageRefusal": {noFixture: "a reply on this route names a message " +
		"of a direct conversation, which no write of this server deletes: a message's delete refuses one 409 NOT_AN_ISSUE_MESSAGE"},
	"api.loadMessageReplyParent": {cases: []string{"dispatch_message/reply-to-another-issues-message", "dispatch_send_to_agent/reply-outside-its-conversation"}},
	"api.bearerCallerRefusal":    {cases: []string{"dispatch_message/delivery-reply"}},
	"api.deliveryReplyRefusal":   {cases: []string{"dispatch_message/delivery-reply"}},
	"api.scanMessageDelivery":    {cases: []string{"dispatch_send_to_agent/send", "dispatch_message/persons-reply-in-a-targeted-thread"}},
	"api.scanMessage": {noFixture: "the path's message is read first, on the pool before the correction's transaction opens " +
		"(requireReadMessageV2), which refuses one no row holds (404 MESSAGE_NOT_FOUND, or 403 PROJECT_SCOPE to a credential that " +
		"names a project), and no statement of this server deletes a message, so the message it reads exists"},

	// The rules a delivery reply runs past deliveryReplyRefusal.
	"api.server.deliveredMessage": {noInput: "dispatch_message declares no attempt, so its binding of " +
		"POST /api/v2/messages/{id}/replies is refused 403 REPLY_FORBIDDEN (deliveryReplyRefusal) before it"},
	"api.deliveryAttemptOf": {noInput: "dispatch_message declares no attempt, so its binding of " +
		"POST /api/v2/messages/{id}/replies is refused 403 REPLY_FORBIDDEN (deliveryReplyRefusal) before it"},
	"api.commandOutcomeRefusal": {noInput: "dispatch_message declares no attempt and no command_outcome, so its binding of " +
		"POST /api/v2/messages/{id}/replies is refused 403 REPLY_FORBIDDEN (deliveryReplyRefusal) before it"},
	"api.followUpBlockRefusal": {noInput: "dispatch_message declares no attempt and no in_reply_to_block, so its binding of " +
		"POST /api/v2/messages/{id}/replies is refused 403 REPLY_FORBIDDEN (deliveryReplyRefusal) before it"},
	"api.commandOutcomeFollowUpRefusal": {noInput: "dispatch_message declares no attempt and no command_outcome, so its binding of " +
		"POST /api/v2/messages/{id}/replies is refused 403 REPLY_FORBIDDEN (deliveryReplyRefusal) before it"},
	"POST /api/v2/messages/{id}/replies api.scanMessage": {noInput: "dispatch_message declares no attempt, so its binding of " +
		"POST /api/v2/messages/{id}/replies is refused 403 REPLY_FORBIDDEN (deliveryReplyRefusal) before it"},
	"POST /api/v2/messages/{id}/replies api.scanMessageDelivery": {noInput: "dispatch_message declares no attempt, so its binding of " +
		"POST /api/v2/messages/{id}/replies is refused 403 REPLY_FORBIDDEN (deliveryReplyRefusal) before it"},

	// The rules of a reply that names a block of the item it answers, which no tool spec declares
	// (in_reply_to_block, reply_to_block) and no command binding of a route the census covers binds.
	"api.server.planReplyBlock":   {noInput: "no tool spec declares in_reply_to_block or reply_to_block, the block planReplyBlock reads"},
	"api.namedBlock.setQuote":     {noInput: "no tool spec declares in_reply_to_block or reply_to_block, the block whose quote it reads"},
	"pmdoc.Parse":                 {noInput: "it is reached only through planReplyBlock, whose block no tool spec declares"},
	"pmdoc.QuoteFinder.FindPlain": {noInput: "it is reached only through planReplyBlock, whose block no tool spec declares"},
	"refs.CurrentItemBlockText":   {noInput: "it is reached only through planReplyBlock, whose block no tool spec declares"},
	"refs.PlanItemIfOwed":         {noInput: "it is reached only through planReplyBlock, whose block no tool spec declares"},

	"itemblocks.Check": {cases: []string{"dispatch_message/body-holding-an-ask-block", "dispatch_send_to_agent/body-holding-an-ask-block",
		"dispatch_edit_message/body-holding-an-ask-block"}},

	// The plans of a post's body that the census reads beneath an entry of another package.
	"refs.PlanItemIndex": {noFixture: "the refusals the census finds beneath it are pmdoc's parse refusals, which the split of " +
		"the body it plans drops (itemblocks.Split reads the blank-line fallback where the parse refuses), so it returns none of them"},
	"refs.PlanNewItemIndex": {noFixture: "the refusals the census finds beneath it are pmdoc's parse refusals, which the split of " +
		"the body it plans drops (itemblocks.Split reads the blank-line fallback where the parse refuses), so it returns none of them"},

	"POST /api/v2/agents/{session_id}/messages api.routeScopeRefusal": {noFixture: "the row's OAuth scopes hold the caller to " +
		"the person scope before its handler (gateRouteScopes), so actingPerson's own check refuses no caller that reaches it"},
	"PATCH /api/v2/messages/{id} api.routeScopeRefusal": {noFixture: "correctionActor reaches actingPerson only for a credential " +
		"that holds the person scope"},
	"DELETE /api/v2/messages/{id} api.routeScopeRefusal": {noFixture: "correctionActor reaches actingPerson only for a credential " +
		"that holds the person scope"},
	"POST /api/v2/agents/{session_id}/messages api.actingPersonOf": {noInput: "the row declares no query, so no planned step names " +
		"the session parameter actingPersonOf refuses for naming another session than the credential proved"},
	"PATCH /api/v2/messages/{id} api.actingPersonOf": {noInput: "the row declares no query, so no planned step names the session " +
		"parameter actingPersonOf refuses for naming another session than the credential proved"},
	"DELETE /api/v2/messages/{id} api.actingPersonOf": {noInput: "the row declares no query, so no planned step names the session " +
		"parameter actingPersonOf refuses for naming another session than the credential proved"},
}
