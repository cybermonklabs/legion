// Package envoyopstest starts the fakes an envoyops operation reaches (the agent socket, the
// listener and the broker) and gives the environment and ancestry that point the operation at
// them, so that the envoy command, envoy mcp serve and envoyops run the same cases.
package envoyopstest

import (
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

// Rig is one case's fakes. Socket is nil until WithSocket. Env is the caller's environment:
// ENVOY_URL names Listener, the broker variables name Broker, and ENVOY_AGENT_SOCKET names Socket
// when it runs. Processes is the caller's ancestry; it starts as agentsessiontest.Timer, a
// process with no harness.
type Rig struct {
	Listener  *listenerclienttest.Server
	Broker    *listenerclienttest.Broker
	Socket    *agentsockettest.Server
	Env       map[string]string
	Processes []agentsession.Process
}

// New starts the listener and the broker of one case.
func New(t testing.TB) *Rig {
	t.Helper()
	r := &Rig{Listener: listenerclienttest.New(t), Broker: listenerclienttest.NewBroker(t), Processes: agentsessiontest.Timer}
	r.Env = map[string]string{"ENVOY_URL": r.Listener.URL(), "HOME": t.TempDir(), "ENVOY_MACHINE_ID": Machine}
	for _, name := range BrokerVariables {
		r.Env[name] = r.Broker.Lookup(name)
	}
	return r
}

// Machine is the rig's ENVOY_MACHINE_ID.
const Machine = "machine-here"

// BrokerVariables are the variables that elect the rig's broker.
var BrokerVariables = []string{"AGENT_SECRETS_MACHINE_IDENTITY", "AGENT_SECRETS_MACHINE_TOKEN_FILE", "AGENT_SECRETS_URL"}

// WithSocket starts the agent socket, answering GET /session with session first. kind
// "go-harness" sets ENVOY_AGENT_SOCKET_KIND.
func (r *Rig) WithSocket(t testing.TB, kind string, session ...agentsockettest.Answer) *Rig {
	t.Helper()
	r.WithServer(agentsockettest.New(t), kind)
	r.Socket.Script(http.MethodGet, "/session", session...)
	return r
}

// WithServer points the caller at socket, such as the socket of an agentsockettest case. kind
// "go-harness" sets ENVOY_AGENT_SOCKET_KIND.
func (r *Rig) WithServer(socket *agentsockettest.Server, kind string) *Rig {
	r.Socket = socket
	r.Env["ENVOY_AGENT_SOCKET"] = socket.Path
	if kind != "" {
		r.Env["ENVOY_AGENT_SOCKET_KIND"] = kind
	}
	return r
}

// UnderOhMyPi makes the caller an Oh My Pi shell whose OMP_SESSION_ID is session.
func (r *Rig) UnderOhMyPi(session string) *Rig {
	r.Processes = agentsessiontest.UnderOhMyPi
	r.Env["OMP_SESSION_ID"] = session
	return r
}

// Lookup reads Env.
func (r *Rig) Lookup(name string) (string, bool) {
	v, ok := r.Env[name]
	return v, ok
}

// Ancestry gives Processes.
func (r *Rig) Ancestry() ([]agentsession.Process, error) { return slices.Clone(r.Processes), nil }

// Config is the envoyops configuration of the rig, with a 2 s socket bound.
func (r *Rig) Config() envoyops.Config {
	env := maps.Clone(r.Env)
	return envoyops.Config{
		Lookup:        func(name string) (string, bool) { v, ok := env[name]; return v, ok },
		Ancestry:      r.Ancestry,
		Hostname:      func() (string, error) { return "host-here", nil },
		UserAgent:     "envoyopstest/1",
		SocketTimeout: SocketBound,
	}
}

// SocketBound is the socket bound of Config.
const SocketBound = 2 * time.Second

// SocketSession is a GET /session answer of session in an assigned turn with extra members
// appended (",\"k\":v" form), connected and with no topics.
func SocketSession(session, extra string) agentsockettest.Answer {
	return agentsockettest.Session(session, `,"connected":true,"topics":[],"refused":[]`+extra)
}

// Requests are the listener's requests to path.
func (r *Rig) Requests(path string) []listenerclienttest.Request {
	var out []listenerclienttest.Request
	for _, request := range r.Listener.Requests() {
		if request.Path == path {
			out = append(out, request)
		}
	}
	return out
}

// SocketRequests are the socket's requests to path.
func (r *Rig) SocketRequests(path string) []agentsockettest.Request {
	var out []agentsockettest.Request
	if r.Socket == nil {
		return nil
	}
	for _, request := range r.Socket.Requests() {
		if request.Path == path {
			out = append(out, request)
		}
	}
	return out
}
