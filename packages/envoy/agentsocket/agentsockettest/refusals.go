package agentsockettest

import (
	"encoding/base64"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The texts of the refusals that Refusals adds to SessionRefusals and RoleRefusals.
const (
	NoSessionText             = "the agent has no conversation yet"
	TurnOverText              = "the turn is over: it ended, a person stopped it, or another driver took the session over"
	InvalidTopic              = "notifications..example"
	InvalidTopicText          = InvalidTopic + " is not a topic name"
	InvalidRole               = "infra helper"
	InvalidRoleText           = InvalidRole + " is not a role name"
	RoleHeldText              = "Envoy leaves the role " + RefusedRole + " with the agent that has it"
	UnsubscribeAllOfflineText = "Envoy does not answer, and only Envoy knows every topic of the session: name the topics, and the change is saved"
	UnreadableText            = "the request cannot be read"
)

// Refusals are the errors of local contract draft 11 on each route that can answer them, each
// with its Method, Route, the Request body that draws it (empty for a GET), its HTTP Status and
// Envoy's reason (Detail): the answers of SessionRefusals (GET /session) and RoleRefusals (POST
// /role), and
//
//   - GET /session: no_session (503), before the agent has a conversation; turn_over (409), in
//     place of the session when the Go harness's turn is over;
//   - POST /subscribe: invalid (400) for a role's topic;
//   - POST /unsubscribe: invalid (400) for a topic name of a wrong form; not_connected (503) for
//     an unsubscribe from every topic, which needs a connection;
//   - POST /role: invalid (400) for a role name of a wrong form; role_held (409), Envoy leaving
//     the role with the agent that has it;
//   - GET /inbox: invalid (400), a request that cannot be read.
//
// Each applies nothing, and only after not_connected can a second try help.
func Refusals() []SessionRefusal {
	refusals := append(SessionRefusals(), RoleRefusals()...)
	return append(refusals,
		refusal("no_session", http.MethodGet, "/session", "", http.StatusServiceUnavailable, NoSessionText),
		refusal("turn_over", http.MethodGet, "/session", "", http.StatusConflict, TurnOverText),
		refusal("invalid", http.MethodPost, "/subscribe", `{"topics":["`+InvalidSubscriptions()[0].Topic+`"]}`, http.StatusBadRequest, InvalidSubscriptions()[0].Detail),
		refusal("invalid", http.MethodPost, "/unsubscribe", `{"topics":["`+InvalidTopic+`"]}`, http.StatusBadRequest, InvalidTopicText),
		refusal("not_connected", http.MethodPost, "/unsubscribe", `{}`, http.StatusServiceUnavailable, UnsubscribeAllOfflineText),
		refusal("invalid", http.MethodPost, "/role", `{"role":"`+InvalidRole+`"}`, http.StatusBadRequest, InvalidRoleText),
		refusal("role_held", http.MethodPost, "/role", `{"role":"`+RefusedRole+`"}`, http.StatusConflict, RoleHeldText),
		refusal("invalid", http.MethodGet, "/inbox", "", http.StatusBadRequest, UnreadableText),
	)
}

func refusal(code, method, route, request string, status int, detail string) SessionRefusal {
	return SessionRefusal{
		Name: code, Method: method, Route: route, Request: request,
		Answer: Answer{Status: status, Body: `{"code":"` + code + `","error":"` + detail + `"}`},
		Code:   code, Status: status, Detail: detail, Retryable: code == "not_connected",
	}
}

// NewRefusalCase starts a socket that answers r on its route. For a refusal of GET /session that
// is every GET /session; for any other route GET /session answers session as kind gives it.
func NewRefusalCase(t testing.TB, kind SocketKind, session string, r SessionRefusal) *Server {
	t.Helper()
	s := New(t)
	if r.Method == http.MethodGet && r.Route == "/session" {
		s.Script(http.MethodGet, "/session", r.Answer)
		return s
	}
	s.Script(http.MethodGet, "/session", kind.Session(session, ""))
	s.Script(r.Method, r.Route, r.Answer)
	return s
}

// SocketKind is one kind of agent socket that each socket case runs on: Envoy's program; the
// terminal plugin's socket of draft 11's terminal extension, whose GET /session names the
// registered reply address of the calling subagent; and the Go harness's socket, which
// ENVOY_AGENT_SOCKET_KIND=go-harness selects and whose GET /session names the turn's mode.
type SocketKind struct {
	Name string
	// Env is the kind's ENVOY_AGENT_SOCKET_KIND, empty for none.
	Env string
}

// The socket kinds.
var (
	ProgramSocket   = SocketKind{Name: "program"}
	TerminalSocket  = SocketKind{Name: "terminal"}
	GoHarnessSocket = SocketKind{Name: "go-harness", Env: "go-harness"}
)

// SocketKinds are the three kinds that each socket case runs on.
func SocketKinds() []SocketKind {
	return []SocketKind{ProgramSocket, TerminalSocket, GoHarnessSocket}
}

// Members are the members that the kind's GET /session adds for session: on the terminal
// plugin's socket the reply_address Alias(session, "task"), on the Go harness's socket an
// assigned turn, and none on Envoy's program.
func (k SocketKind) Members(session string) string {
	switch k {
	case TerminalSocket:
		return `,"reply_address":"` + Alias(session, "task") + `"`
	case GoHarnessSocket:
		return `,"turn_mode":"assigned"`
	}
	return ""
}

// Session is the kind's GET /session answer for session, connected, with no topics, and with
// extra members appended (",\"k\":v" form).
func (k SocketKind) Session(session, extra string) Answer {
	return Session(session, `,"connected":true,"topics":[],"refused":[]`+k.Members(session)+extra)
}

// Direct is the source_session that a direct message names under the kind's GET /session for
// session: the alias on the terminal plugin's socket, else the session.
func (k SocketKind) Direct(session string) string {
	if k == TerminalSocket {
		return Alias(session, "task")
	}
	return session
}

// Alias is the reply address of the task subagent child of owner, in the listener's form
// (contracts.TaskSubagentPrefix, owner in unpadded base64url, "~", child). It is no UUID.
func Alias(owner, child string) string {
	return contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(owner)) + "~" + child
}
