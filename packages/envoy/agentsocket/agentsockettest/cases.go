package agentsockettest

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
)

// The sessions of the cases: A is agentsessiontest.SessionA and B is agentsessiontest.SessionB.
const (
	sessionA = agentsessiontest.SessionA
	sessionB = agentsessiontest.SessionB
)

// Session is a GET /session answer naming session, with extra JSON members (",\"k\":v" form)
// appended.
func Session(session, extra string) Answer {
	return Answer{Body: `{"session":"` + session + `"` + extra + `}`}
}

// NewReconnectCase is required cases C6 and C7: a socket whose GET /session answers A, then B,
// then A again, each in an assigned turn. A client that bound A, lost the socket and reached it
// again must refuse every call with SESSION_CHANGED, return none of B's messages and write nothing.
func NewReconnectCase(t testing.TB) *Server {
	t.Helper()
	s := New(t)
	turn := `,"turn_mode":"assigned"`
	s.Script(http.MethodGet, "/session", Session(sessionA, turn), Session(sessionB, turn), Session(sessionA, turn))
	s.Script(http.MethodGet, "/inbox", Answer{Body: `{"messages":[{"id":"m-1","from":"agent:` + sessionB + `","text":"for B"}]}`})
	return s
}

// FirstBindingStarts are the first GET /session answers of required case C8 that bind nothing: a
// refusal (no_session), an answer with no session, and the answers of SessionRefusals.
func FirstBindingStarts() []Answer {
	starts := []Answer{{Status: http.StatusServiceUnavailable, Body: `{"code":"no_session","error":"waiting"}`}, {Body: `{"session":""}`}}
	for _, refusal := range SessionRefusals() {
		starts = append(starts, refusal.Answer)
	}
	return starts
}

// RefusedReason is Envoy's reason in the refused answer of SessionRefusals.
const RefusedReason = "Envoy refuses the reply address subagent~QQ~task: its owner is not this session"

// SessionRefusal is one refusal of local contract draft 11 that applies nothing: its Method and
// Route, the Request body that draws it (empty for a GET), the Answer, and the error's Code,
// Status, Detail (Envoy's text) and whether a second try can help. In SessionRefusals it answers
// GET /session for a subagent whose reply address cannot be registered: the client binds
// nothing, and the caller sends nothing. In RoleRefusals it answers POST /role: no role is taken,
// and the write is not sent again. Refusals gives every route of each code.
type SessionRefusal struct {
	Name      string
	Method    string
	Route     string
	Request   string
	Answer    Answer
	Code      string
	Status    int
	Detail    string
	Retryable bool
}

// SessionRefusals are draft 11's refused (403) with Envoy's reason, which stays the same at a
// second try, and not_connected (503), after which a second try can help.
func SessionRefusals() []SessionRefusal {
	return []SessionRefusal{
		{
			Name: "refused", Method: http.MethodGet, Route: "/session",
			Answer: Answer{Status: http.StatusForbidden, Body: `{"code":"refused","error":"` + RefusedReason + `"}`},
			Code:   "refused", Status: http.StatusForbidden, Detail: RefusedReason,
		},
		{
			Name: "not_connected", Method: http.MethodGet, Route: "/session",
			Answer: Answer{Status: http.StatusServiceUnavailable, Body: `{"code":"not_connected","error":"Envoy does not answer"}`},
			Code:   "not_connected", Status: http.StatusServiceUnavailable, Detail: "Envoy does not answer", Retryable: true,
		},
	}
}

// RefusedRole is the role that the POST /role of each RoleRefusals answer asks for.
const RefusedRole = "infra-helper"

// FixedRoleText is the text of the role_fixed answer of RoleRefusals: draft 11's own example, for
// an agent that Legion gave the role infra-lead.
const FixedRoleText = "Legion gave this agent the role infra-lead, and it stays"

// RefusedRoleReason is Envoy's reason in the refused answer of RoleRefusals, in the form of the
// listener's refusal of a role of no project of the session (edgeRoleRefusal in
// cmd/listener/project_scope.go).
const RefusedRoleReason = "role " + RefusedRole + " is not claimed or read here: it works for no project of research"

// RoleRefusals are draft 11's answers to POST /role {"role":RefusedRole} that take no role:
// role_fixed (409) with the contract's example text, for a role that Legion gave at the start;
// refused (403) with Envoy's reason; and not_connected (503), for a role asked without a connection
// to Envoy, when nothing is saved. Only after not_connected can a second try help.
func RoleRefusals() []SessionRefusal {
	request := `{"role":"` + RefusedRole + `"}`
	return []SessionRefusal{
		{
			Name: "role_fixed", Method: http.MethodPost, Route: "/role", Request: request,
			Answer: Answer{Status: http.StatusConflict, Body: `{"code":"role_fixed","error":"` + FixedRoleText + `"}`},
			Code:   "role_fixed", Status: http.StatusConflict, Detail: FixedRoleText,
		},
		{
			Name: "refused", Method: http.MethodPost, Route: "/role", Request: request,
			Answer: Answer{Status: http.StatusForbidden, Body: `{"code":"refused","error":"` + RefusedRoleReason + `"}`},
			Code:   "refused", Status: http.StatusForbidden, Detail: RefusedRoleReason,
		},
		{
			Name: "not_connected", Method: http.MethodPost, Route: "/role", Request: request,
			Answer: Answer{Status: http.StatusServiceUnavailable, Body: `{"code":"not_connected","error":"Envoy does not answer"}`},
			Code:   "not_connected", Status: http.StatusServiceUnavailable, Detail: "Envoy does not answer", Retryable: true,
		},
	}
}

// InvalidSubscription is one invalid (400) answer of draft 11 to a POST /subscribe that names
// Topic: a definite refusal with Envoy's text, Detail. Nothing is applied, and a second try gets
// the same answer.
type InvalidSubscription struct {
	Name, Topic, Detail string
}

// InvalidSubscriptions are draft 11's invalid answers for a role's topic, whose mail goes to the
// role's holder, and for another agent's inbox, B's.
func InvalidSubscriptions() []InvalidSubscription {
	role, inbox := "notifications.role.example-lead", "notifications.agent."+sessionB
	return []InvalidSubscription{
		{"a role's topic", role, role + " is a role's topic: its mail goes to who has the role, so take the role"},
		{"another agent's inbox", inbox, inbox + " is another agent's inbox: its mail goes to that agent only"},
	}
}

// NewInvalidSubscriptionCase starts a socket whose GET /session answers A and whose POST
// /subscribe answers c's invalid refusal.
func NewInvalidSubscriptionCase(t testing.TB, c InvalidSubscription) *Server {
	t.Helper()
	s := New(t)
	s.Script(http.MethodGet, "/session", Session(sessionA, ""))
	s.Script(http.MethodPost, "/subscribe", Answer{Status: http.StatusBadRequest, Body: `{"code":"invalid","error":"` + c.Detail + `"}`})
	return s
}

// NewFirstBindingCase is case C8 for one refused start: GET /session answers start, then A, then
// B. The refused start writes nothing; of two concurrent first writes after it, one binds A and
// writes once, and the other is refused with SESSION_CHANGED and writes nothing.
func NewFirstBindingCase(t testing.TB, start Answer) *Server {
	t.Helper()
	s := New(t)
	s.Script(http.MethodGet, "/session", start, Session(sessionA, ""), Session(sessionB, ""))
	s.Script(http.MethodPost, "/subscribe", Answer{Body: `{"added":["notifications.team.test"],"already":[],"refused":[],"warnings":[]}`})
	return s
}

// LocalWrites are the local write routes of required case C9.
var LocalWrites = []string{"/subscribe", "/unsubscribe", "/role"}

// NewLostWriteCase is case C9 for route: the socket reads the write and drops the connection
// before it answers. The socket must see exactly one write, and the client must report its outcome
// unknown.
func NewLostWriteCase(t testing.TB, route string) *Server {
	t.Helper()
	s := New(t)
	s.Script(http.MethodGet, "/session", Session(sessionA, ""))
	s.Script(http.MethodPost, route, Answer{Drop: true}, Answer{Body: `{}`})
	return s
}

// NewLostBeforeWriteCase is the socket wait of a local write to route: the socket closes the
// connection after each of the first drops GET /session reads, before it answers, and then
// answers session A. No byte of the write goes out on a closed connection, so the client keeps
// dialling within its bound and writes once, on connection drops+1.
func NewLostBeforeWriteCase(t testing.TB, route string, drops int) *Server {
	t.Helper()
	s := New(t)
	var answers []Answer
	for range drops {
		answers = append(answers, Answer{Drop: true})
	}
	s.Script(http.MethodGet, "/session", append(answers, Session(sessionA, ""))...)
	s.Script(http.MethodPost, route, Answer{Body: `{}`})
	return s
}

// NewRefusedDialsCase is the socket wait of a local write to route: the socket refuses its first
// refused connections, closing each before it reads a byte, or every connection when refused is
// negative; after them GET /session answers session A and the write answers {}. No byte of the
// write goes out on a refused connection, so the client keeps dialling within its bound: it
// writes once, on connection refused+1, or, refused every time, writes nothing and reports
// not_connected when the bound ends.
func NewRefusedDialsCase(t testing.TB, route string, refused int) *Server {
	t.Helper()
	s := New(t)
	s.RefuseDials(func(dial int) bool { return refused < 0 || dial <= refused })
	s.Script(http.MethodGet, "/session", Session(sessionA, ""))
	s.Script(http.MethodPost, route, Answer{Body: `{}`})
	return s
}

// GrantCase is required cases C10 and C11 for the Go harness. GET /session first answers 409
// turn_over (its own error, nothing written), then a message turn whose reply grant is Grant.
// Only a write of Route to Destination is allowed, with Key, the grant's idempotency key computed
// from the prototype's grantIdempotencyKey (JSON.stringify of ["answer/v1", recipient, delivery,
// route, destination], SHA-256, first 32 hex digits).
type GrantCase struct {
	Server                  *Server
	Recipient, Delivery     string
	Route, Destination, Key string
}

// NewGrantCase starts the socket of the grant case for a send to a session.
func NewGrantCase(t testing.TB) GrantCase {
	t.Helper()
	return newGrantCase(t, "envoy.send", "session-42", "6041bc1025cc00a518507a9545f61e00")
}

// NewPublishGrantCase starts the socket of the grant case for a publish to a topic.
func NewPublishGrantCase(t testing.TB) GrantCase {
	t.Helper()
	return newGrantCase(t, "envoy.publish", "notifications.team.example", "31f28a966ef75fbffc5a48e10b31cd0f")
}

func newGrantCase(t testing.TB, route, destination, key string) GrantCase {
	c := GrantCase{Server: New(t), Recipient: "recipient<&>", Delivery: "delivery\u2028one", Route: route, Destination: destination, Key: key}
	c.Server.Script(http.MethodGet, "/session",
		Answer{Status: http.StatusConflict, Body: `{"code":"turn_over","error":"turn ended"}`},
		Session(sessionA, `,"turn_mode":"message","reply_grant":{"recipient":"recipient<&>","delivery":"delivery\u2028one","route":"`+route+`","destination":"`+destination+`"}`))
	return c
}

// UngrantedSessions are Go-harness GET /session answers under which no send or publish is
// allowed: no turn_mode, a message turn with no reply grant, and a message turn whose grant lacks
// a field or names a route that is no Envoy write.
func UngrantedSessions() []Answer {
	return []Answer{
		Session(sessionA, ""),
		Session(sessionA, `,"turn_mode":"message"`),
		Session(sessionA, `,"turn_mode":"message","reply_grant":{"recipient":"r","delivery":"d","route":"envoy.send"}`),
		Session(sessionA, `,"turn_mode":"message","reply_grant":{"recipient":"r","delivery":"d","route":"envoy.role","destination":"peer"}`),
		Session(sessionA, `,"turn_mode":"elsewhere"`),
	}
}

// ReplyAddressCase is one GET /session of required case C13: the reply_address member (Member,
// appended to the answer; empty for an older socket without it) and the source_session a direct
// send names (Direct; empty for none). A publish names the session in every case.
type ReplyAddressCase struct {
	Name, Member, Direct string
}

// ReplyAddressCases are case C13's three answers for session, with alias a registered alias of it.
func ReplyAddressCases(session, alias string) []ReplyAddressCase {
	return []ReplyAddressCase{
		{"absent", "", session},
		{"alias", `,"reply_address":"` + alias + `"`, alias},
		{"null", `,"reply_address":null`, ""},
	}
}
