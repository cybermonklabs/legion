package agentsockettest

import (
	"net/http"
	"testing"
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
	s.Script(http.MethodGet, "/session", Session("A", turn), Session("B", turn), Session("A", turn))
	s.Script(http.MethodGet, "/inbox", Answer{Body: `{"messages":[{"id":"m-1","from":"agent:B","text":"for B"}]}`})
	return s
}

// FirstBindingStarts are the first GET /session answers of required case C8 that bind nothing: a
// refusal (no_session) and an answer with no session.
func FirstBindingStarts() []Answer {
	return []Answer{{Status: http.StatusServiceUnavailable, Body: `{"code":"no_session","error":"waiting"}`}, {Body: `{"session":""}`}}
}

// NewFirstBindingCase is case C8 for one refused start: GET /session answers start, then A, then
// B. The refused start writes nothing; of two concurrent first writes after it, one binds A and
// writes once, and the other is refused with SESSION_CHANGED and writes nothing.
func NewFirstBindingCase(t testing.TB, start Answer) *Server {
	t.Helper()
	s := New(t)
	s.Script(http.MethodGet, "/session", start, Session("A", ""), Session("B", ""))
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
	s.Script(http.MethodGet, "/session", Session("A", ""))
	s.Script(http.MethodPost, route, Answer{Drop: true}, Answer{Body: `{}`})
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

// NewGrantCase starts the socket of the grant case.
func NewGrantCase(t testing.TB) GrantCase {
	t.Helper()
	c := GrantCase{Server: New(t), Recipient: "recipient<&>", Delivery: "delivery\u2028one", Route: "envoy.send", Destination: "session-42", Key: "6041bc1025cc00a518507a9545f61e00"}
	c.Server.Script(http.MethodGet, "/session",
		Answer{Status: http.StatusConflict, Body: `{"code":"turn_over","error":"turn ended"}`},
		Session("A", `,"turn_mode":"message","reply_grant":{"recipient":"recipient<&>","delivery":"delivery\u2028one","route":"envoy.send","destination":"session-42"}`))
	return c
}

// UngrantedSessions are Go-harness GET /session answers under which no send or publish is
// allowed: no turn_mode, a message turn with no reply grant, and a message turn whose grant lacks
// a field or names a route that is no Envoy write.
func UngrantedSessions() []Answer {
	return []Answer{
		Session("A", ""),
		Session("A", `,"turn_mode":"message"`),
		Session("A", `,"turn_mode":"message","reply_grant":{"recipient":"r","delivery":"d","route":"envoy.send"}`),
		Session("A", `,"turn_mode":"message","reply_grant":{"recipient":"r","delivery":"d","route":"envoy.role","destination":"peer"}`),
		Session("A", `,"turn_mode":"elsewhere"`),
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
