package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	matrixMessages        = "MXMSG"
	matrixMessagesPrivate = "MXMSGP"
)

const (
	matrixMessagedIssue = iota + 1
	matrixOtherMessagedIssue
	matrixClosedMessagedIssue
)

func matrixMessagedKey(number int) string {
	return matrixMessages + "-" + strconv.Itoa(number)
}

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
	matrixSessionConversationMessage
	matrixLaterBuildsPost
)

func matrixMessageID(number int) string {
	return chosenID("e55a6e00", number)
}

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "messages",
	private: matrixMessagesPrivate,
	public:  matrixMessages,
	options: func(t *testing.T) testServerOptions {
		return testServerOptions{envoyURL: liveSessionListener(t).URL}
	},
	fill:  fillCapabilityMatrixMessages,
	cases: capabilityMatrixMessagesCases,
	tests: []func(*testing.T){TestCapabilityMatrixMessages1, TestCapabilityMatrixMessages2},
	unreadableTests: []func(*testing.T){
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfMessages,
	},
})

func TestCapabilityMatrixMessages1(t *testing.T) {
	fillCapabilityMatrixAlone(t, "messages")
	t.Parallel()
	runCapabilityMatrix(t, "messages")
}

func TestCapabilityMatrixMessages2(t *testing.T) {
	fillCapabilityMatrixAlone(t, "messages")
	t.Parallel()
	runCapabilityMatrix(t, "messages")
}

func TestTheChecksOfMessagesCallNoListener(t *testing.T) {
	fillCapabilityMatrixAlone(t, "messages")
	t.Parallel()
	var calls atomic.Int64
	family := capabilityMatrixFamilies["messages"]
	family.options = func(t *testing.T) testServerOptions {
		return testServerOptions{envoyURL: matrixMessagesListener(t, &calls).URL}
	}
	rig := newCapabilityMatrixRig(t, family, "browser")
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
}

func matrixMessagesListener(t *testing.T, calls *atomic.Int64) *httptest.Server {
	t.Helper()
	live := true
	sent := []map[string]any{}
	serve := sessionListenerHandler(t, &live, &sent)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		serve(w, r)
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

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
	recipient := "session:" + unreadableRowRecipient
	ownSession := "session:" + brokerTestSession
	for number, message := range []struct {
		issue, target *string
		author        model.Actor
		body          string
	}{
		matrixRootMessage:                {&posted, nil, person, "The message the matrix's replies answer."},
		matrixOtherIssueMessage:          {new(matrixMessagedKey(matrixOtherMessagedIssue)), nil, person, "A message of another issue."},
		matrixWithdrawnMessage:           {&posted, nil, person, "A message its author deletes."},
		matrixDirectMessage:              {nil, &recipient, person, "Where is the dashboard?"},
		matrixSessionMessage:             {&posted, nil, session, "A message the broker's session wrote."},
		matrixActingMessage:              {&posted, nil, acting, "A message the acting session wrote."},
		matrixPersonMessage:              {&posted, nil, person, "A message the person wrote."},
		matrixSessionDirectMessage:       {nil, &recipient, session, "A direct message the broker's session wrote."},
		matrixSessionWithdrawnMessage:    {&posted, nil, session, "A message the broker's session deletes."},
		matrixPrivateMessage:             {&private, nil, session, "A message of a private issue."},
		matrixMismatchMessage:            {&posted, nil, session, "A message a body naming another session asks about."},
		matrixStatedDirectMessage:        {nil, &recipient, session, "A direct message whose conversation is the person's."},
		matrixTargetedIssueMessage:       {&posted, &recipient, person, "A message of the issue sent to a session."},
		matrixSessionConversationMessage: {nil, &ownSession, person, "A direct message to the broker's session."},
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
		switch number {
		case matrixStatedDirectMessage:
			err = writeStatedMessage(fill, id, message.author, []string{"person:" + brokerTestPerson}, insert, id, message.issue, author, message.body, message.target)
		case matrixSessionConversationMessage:
			err = writeStatedMessage(fill, id, message.author, graphstore.ThreadParties(message.author, message.target), insert, id, message.issue, author, message.body, message.target)
		default:
			err = fill.exec("message "+id, insert, id, message.issue, author, message.body, message.target)
		}
		if err != nil {
			return err
		}
		if message.target != nil {
			if err := fill.exec("the first attempt of message "+id, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
				values ($1::uuid, 1, 'btw', $2, 'sent', $3::jsonb)`, id, strings.TrimPrefix(*message.target, "session:"), author); err != nil {
				return err
			}
		}
	}
	if err := fill.exec("the drop of comments_one_owner", `alter table comments drop constraint if exists comments_one_owner`); err != nil {
		return err
	}
	if err := fill.exec("a later build's post", `insert into comments (id, author, body) values ($1::uuid, '{"kind":"user","id":"alice"}', 'A post of a later build.')`,
		matrixMessageID(matrixLaterBuildsPost)); err != nil {
		return err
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

var (
	matrixActingAuthor = map[string]matrixWant{
		"writing-personal": wantAllowed(), "shared-agent": wantAllowed(), "service-token": wantAllowed(),
	}
	matrixPersonAuthor = map[string]matrixWant{"browser": wantAllowed()}
)

func matrixSessionAuthorWant(want matrixWant) func(credentialClass) matrixWant {
	return matrixMessagesWant(matrixIssuesGate, wantDenied("NOT_AUTHOR"), map[string]matrixWant{
		"person-broker": want, "project-scoped": want, "box-sign-in": want,
	})
}

var matrixUnreadableTarget = map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE")}

var matrixDirectCorrection = matrixMessagesWant(matrixIssuesGate, wantTargetHidden(), map[string]matrixWant{
	"project-scoped": wantDenied("PROJECT_SCOPE"),
})

var matrixStatedDirectCorrection = matrixMessagesWant(matrixIssuesGate, wantDenied("NOT_AUTHOR"), map[string]matrixWant{
	"person-broker": wantDenied("NOT_AN_ISSUE_MESSAGE"), "box-sign-in": wantDenied("NOT_AN_ISSUE_MESSAGE"),
	"project-scoped": wantDenied("PROJECT_SCOPE"),
})

var matrixPrivateMessageCorrection = matrixMessagesWant(matrixIssuesGate, wantTargetNotReadable(), map[string]matrixWant{
	"browser": wantDenied("NOT_AUTHOR"), "project-scoped": wantDenied("PROJECT_SCOPE"),
})

var (
	matrixPostBody = map[string]any{"body": "A post the matrix makes."}
	matrixEditBody = map[string]any{"body": "An edit the matrix makes."}
)

var matrixLaterPostAtCall = matrixWant{verdict: "at-call", reason: "RULE_AT_CALL", code: "RECOVERY_UNREADABLE",
	status: http.StatusServiceUnavailable, callCode: "RECOVERY_UNREADABLE"}

var matrixLaterPostReply = capabilityMatrixCase{tool: "dispatch_message", state: "delivery-reply-to-a-later-builds-post",
	targets: map[string]string{"in_reply_to": matrixMessageID(matrixLaterBuildsPost)}, withheld: matrixPostBody,
	added: map[string]any{"attempt": 1},
	want: matrixMessagesWant(matrixIssuesGate, matrixLaterPostAtCall, map[string]matrixWant{
		"browser": wantDenied("REPLY_FORBIDDEN"), "writing-personal": wantTargetHidden(),
		"shared-agent": wantTargetHidden(), "service-token": wantTargetHidden(),
	}),
	delegated:  &matrixLaterPostAtCall,
	restricted: &matrixLaterPostAtCall,
}

func TestAReplyToALaterBuildsPostIsDecidedAtTheCallWhileNoProjectIsPrivate(t *testing.T) {
	fillCapabilityMatrixAlone(t, "messages")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["messages"], "browser")
	leaveNoPrivateProject(t, rig.capabilityRig)
	reply := matrixLaterPostReply
	reply.want = matrixMessagesWant(matrixIssuesGate, matrixLaterPostAtCall, map[string]matrixWant{"browser": wantDenied("REPLY_FORBIDDEN")})
	reply.delegated = new(wantDenied("DELEGATION_ONLY_TOKEN"))
	for _, class := range rig.classes {
		capabilityMatrixRig{capabilityRig: rig.capabilityRig, class: class}.run(t, reply)
	}
}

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
	{tool: "dispatch_message", state: "reply-to-an-id-in-quotes",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"in_reply_to": `"` + matrixMessageID(matrixRootMessage) + `"`},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixIssuesGate, wantDenied("MESSAGE_INPUT"), nil),
		restricted: matrixBodyBeforeTheTarget("MESSAGE_INPUT")},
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
		targets: map[string]string{"in_reply_to": matrixMessageID(matrixTargetedIssueMessage)}, withheld: matrixPostBody,
		added: map[string]any{"attempt": 1},
		want: matrixMessagesWant(matrixIssuesGate, wantRuleAtCall("REPLY_FORBIDDEN"), map[string]matrixWant{
			"browser": wantDenied("REPLY_FORBIDDEN"),
		}),
		restricted: new(wantTargetNotReadable())},
	{tool: "dispatch_message", state: "delivery-reply-in-its-sessions-conversation",
		targets: map[string]string{"in_reply_to": matrixMessageID(matrixSessionConversationMessage)}, withheld: matrixPostBody,
		added: map[string]any{"attempt": 1},
		want: matrixMessagesWant(matrixIssuesGate, wantRuleAtCall("REPLY_FORBIDDEN"), map[string]matrixWant{
			"browser": wantDenied("REPLY_FORBIDDEN"), "writing-personal": wantTargetNotReadable(),
			"shared-agent": wantTargetNotReadable(), "service-token": wantTargetNotReadable(),
		}),
		delegated:  new(wantRuleAtCall("DELEGATION_ONLY_TOKEN")),
		restricted: new(wantRuleAtCall("REPLY_FORBIDDEN"))},
	{tool: "dispatch_message", state: "delivery-reply-to-a-missing-message",
		targets: map[string]string{"in_reply_to": capabilityMissingID}, withheld: matrixPostBody,
		want:      matrixMessagesWant(matrixIssuesGate, wantTargetNotReadable(), map[string]matrixWant{"browser": wantDenied("REPLY_FORBIDDEN")}),
		delegated: new(wantTargetNotReadable())},
	matrixLaterPostReply,
	{tool: "dispatch_message", state: "persons-reply-in-a-targeted-thread",
		targets: map[string]string{"issue": matrixMessagedKey(matrixMessagedIssue)}, policy: map[string]any{"in_reply_to": matrixMessageID(matrixTargetedIssueMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixIssuesGate, wantAllowed(), nil)},
	{tool: "dispatch_message", state: "in-the-delegated-project",
		targets: map[string]string{"issue": capabilityTitled}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixIssuesGate, wantAllowed(), nil), delegated: &matrixDelegatedAllowed,
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_message", state: "in-the-delegated-project-replying-to-another-projects-message",
		targets: map[string]string{"issue": capabilityTitled}, policy: map[string]any{"in_reply_to": matrixMessageID(matrixRootMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixIssuesGate, wantDenied("MESSAGE_INPUT"), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},

	{tool: "dispatch_send_to_agent", state: "send", traced: true,
		targets: map[string]string{"session": unreadableRowRecipient}, policy: map[string]any{"delivery": "btw"}, withheld: matrixPostBody,
		want: matrixMessagesWant(matrixPersonRouteGate, wantAllowed(), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-in-its-conversation",
		targets: map[string]string{"session": unreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "in_reply_to": matrixMessageID(matrixDirectMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixPersonRouteGate,
			matrixWant{verdict: "at-call", reason: "TARGET_NOT_READABLE", status: http.StatusCreated}, nil)},
	{tool: "dispatch_send_to_agent", state: "reply-outside-its-conversation",
		targets: map[string]string{"session": unreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "in_reply_to": matrixMessageID(matrixRootMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixPersonRouteGate, wantDenied("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-to-an-id-as-a-urn",
		targets: map[string]string{"session": unreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "in_reply_to": "urn:uuid:" + matrixMessageID(matrixStatedDirectMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixPersonRouteGate, wantDenied("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-in-a-readable-conversation",
		targets: map[string]string{"session": unreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "in_reply_to": matrixMessageID(matrixStatedDirectMessage)},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixPersonRouteGate, wantAllowed(), nil)},
	{tool: "dispatch_send_to_agent", state: "reply-to-a-missing-message",
		targets: map[string]string{"session": unreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "in_reply_to": capabilityMissingID},
		withheld: matrixPostBody, want: matrixMessagesWant(matrixPersonRouteGate, wantDenied("MESSAGE_INPUT"), nil)},
	{tool: "dispatch_send_to_agent", state: "body-holding-an-ask-block",
		targets: map[string]string{"session": unreadableRowRecipient}, policy: map[string]any{"delivery": "btw", "body": theDecisionBlock},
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
