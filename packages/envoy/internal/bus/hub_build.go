package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsversion"
)

// HubGate is whether a service on the hub serves, by the build of the server its connection is on
// (natsversion.HubRefusal): nil while the hub's rule does not check the service, which reads
// nothing, and otherwise nil only while the rule passes that server's build; an error wraps
// natsversion.ErrHubNotFixed or natsversion.ErrHubUnread. It checks once per admitted socket, at
// the first Serving and after a reconnect or replacement, including one to the same server. It
// reads no other server, so during a hub rollout a service can serve while a server that is not
// fixed leads the streams it uses.
//
// It reads the build from the INFO the server sent first when the bus dialled it, which the bus's
// dialer keeps for each socket it hands nats.go (severableConn), since nats.go keeps no git_commit
// of the INFO it reads. Every connection of Connect, ConnectOwningStream and Dial is dialled so,
// and its INFO comes before any TLS, since the bus never sets nats.go's TLSHandshakeFirst. A
// connection the bus did not dial has no such INFO, and is refused once the rule checks the
// service.
type HubGate struct {
	refusal func(context.Context, func(context.Context) (natsversion.HubBuild, error)) error

	turn  chan struct{}
	links []*gateLink
}

type gateLink struct {
	connection func() *nats.Conn
	checked    *nats.Conn
	socket     *hubSocket
	err        error
	read       natsversion.HubBuild
	readErr    error
}

// errNoConnection is what a gate made with no connection answers, since it has no server to pass.
var errNoConnection = fmt.Errorf("%w: the gate has no connection to the hub to check", natsversion.ErrHubUnread)

var errHubSocketChanged = fmt.Errorf("%w: a connection left the socket its check passed", natsversion.ErrHubUnread)

// NewHubGate is the gate of service over clients, its connections to the hub: each check reads the
// connection a client holds then (Client.Connection), so a gate follows the replacement a client
// dials after a close. A service with more than one connection to the hub passes each one, and
// serves only while the server every one of them is on passes.
func NewHubGate(service natsversion.Service, clients ...*Client) *HubGate {
	return newHubGate(func(ctx context.Context, read func(context.Context) (natsversion.HubBuild, error)) error {
		return natsversion.HubRefusal(ctx, service, read)
	}, clients)
}

// NewHubGateForTest is NewHubGate checking rule in place of the hub's own rule, which is unset
// until a release hold or the first fixed build, for a test of a service on the hub. t keeps it
// out of a service's own code.
func NewHubGateForTest(t testing.TB, service natsversion.Service, rule natsversion.HubRule, clients ...*Client) *HubGate {
	t.Helper()
	return newHubGate(func(ctx context.Context, read func(context.Context) (natsversion.HubBuild, error)) error {
		return rule.Refusal(ctx, service, read)
	}, clients)
}

func newHubGate(refusal func(context.Context, func(context.Context) (natsversion.HubBuild, error)) error, clients []*Client) *HubGate {
	g := &HubGate{refusal: refusal, turn: make(chan struct{}, 1)}
	for _, client := range clients {
		g.links = append(g.links, &gateLink{connection: client.Connection})
	}
	return g
}

// Serving answers nil while the service may serve, and otherwise the refusal it stops serving on:
// the first of its connections whose server does not pass. The service asks it at start, and
// again whenever it would serve after a connection event. A check waits out a reconnect, up to
// natsversion.VersionWait or the end of ctx, and then answers natsversion.ErrNotConnected, wrapped.
func (g *HubGate) Serving(ctx context.Context) error {
	return g.serving(ctx, nil)
}

// ServingWithBuilds runs Serving and reports each connection's build by its zero-based position.
// A judged connection reports the socket that supplied its verdict, even if it has since closed.
// A connection the rule did not read is observed without waiting.
// observed runs under the gate's turn and must not call the gate.
func (g *HubGate) ServingWithBuilds(ctx context.Context, observed func(int, natsversion.HubBuild, error)) error {
	return g.serving(ctx, observed)
}

func (g *HubGate) serving(ctx context.Context, observed func(int, natsversion.HubBuild, error)) error {
	select {
	case g.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-g.turn }()
	if len(g.links) == 0 {
		return errNoConnection
	}
	var verdict error
	judged := 0
	for _, link := range g.links {
		verdict = g.check(ctx, link)
		judged++
		if verdict != nil {
			break
		}
	}
	if observed != nil {
		for i, link := range g.links {
			if i < judged && (link.socket != nil || link.readErr != nil) {
				observed(i, link.read, link.readErr)
				continue
			}
			build, err := currentHubBuild(link.connection())
			observed(i, build, err)
		}
	}
	if verdict == nil {
		for _, link := range g.links {
			if link.socket != nil && !link.stands() {
				verdict = errHubSocketChanged
				break
			}
		}
	}
	return verdict
}

func (link *gateLink) stands() bool {
	conn := link.connection()
	if conn != link.checked {
		return false
	}
	socket, _ := currentHubSocket(conn)
	return socket == link.socket
}

func (g *HubGate) check(ctx context.Context, link *gateLink) error {
	conn := link.connection()
	if socket, err := currentHubSocket(conn); err == nil && conn == link.checked && socket == link.socket {
		return link.err
	}
	var socket *hubSocket
	var read natsversion.HubBuild
	var readErr error
	err := g.refusal(ctx, func(ctx context.Context) (natsversion.HubBuild, error) {
		socket, readErr = connectedHubSocket(ctx, conn)
		if readErr != nil {
			return natsversion.HubBuild{}, readErr
		}
		read, readErr = socketHubBuild(socket)
		return read, readErr
	})
	if ctx.Err() == nil {
		link.checked, link.socket, link.err, link.read, link.readErr = conn, socket, err, read, readErr
	}
	return err
}

func currentHubSocket(conn *nats.Conn) (*hubSocket, error) {
	if conn == nil {
		return nil, errNoConnection
	}
	dialer, ok := conn.Opts.CustomDialer.(*severableDialer)
	if !ok {
		return nil, errors.New("the connection was not dialled by the bus, so no INFO of its server was kept")
	}
	socket := dialer.current()
	if socket == nil {
		return nil, fmt.Errorf("%w: it reported no server", natsversion.ErrNotConnected)
	}
	return socket, nil
}

func currentHubBuild(conn *nats.Conn) (natsversion.HubBuild, error) {
	socket, err := currentHubSocket(conn)
	if err != nil {
		return natsversion.HubBuild{}, err
	}
	return socketHubBuild(socket)
}

const hubBuildPoll = 20 * time.Millisecond

func connectedHubSocket(ctx context.Context, conn *nats.Conn) (*hubSocket, error) {
	if conn == nil {
		return nil, errNoConnection
	}
	dialer, ok := conn.Opts.CustomDialer.(*severableDialer)
	if !ok {
		return nil, errors.New("the connection was not dialled by the bus, so no INFO of its server was kept")
	}
	ctx, cancel := context.WithTimeout(ctx, natsversion.VersionWait)
	defer cancel()
	for {
		if socket := dialer.current(); socket != nil {
			return socket, nil
		}
		if dialer.ended.Load() {
			return nil, errors.New("the NATS connection is closed and not connected")
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: it reported no server within the wait (%w)", natsversion.ErrNotConnected, ctx.Err())
		case <-time.After(hubBuildPoll):
		}
	}
}

func socketHubBuild(socket *hubSocket) (natsversion.HubBuild, error) {
	info := socket.info.Load()
	if info == nil {
		return natsversion.HubBuild{}, errors.New("the server sent no INFO the bus could read before TLS when it was dialled")
	}
	if info.unread {
		return natsversion.HubBuild{}, fmt.Errorf("the server %s sent an INFO whose version or git_commit the bus cannot read", info.ID)
	}
	return natsversion.HubBuild{Version: info.Version, GitCommit: info.GitCommit}, nil
}

func connectedHubBuild(ctx context.Context, conn *nats.Conn) (natsversion.HubBuild, string, error) {
	socket, err := connectedHubSocket(ctx, conn)
	if err != nil {
		return natsversion.HubBuild{}, "", err
	}
	build, err := socketHubBuild(socket)
	id := ""
	if info := socket.info.Load(); info != nil {
		id = info.ID
	}
	return build, id, err
}

// serverINFO is what a HubGate reads of the INFO a server sends first: its id, which
// nats.go reports for the connection, and its build.
type serverINFO struct {
	ID        string `json:"server_id"`
	Version   string `json:"version"`
	GitCommit string `json:"git_commit"`
	unread    bool
}

// infoLineMax bounds the first line a socket keeps: far past a hub's INFO, whose longest part is
// the client URLs of its three servers.
const infoLineMax = 64 << 10

// infoPrefix is how the INFO a server sends first begins.
var infoPrefix = []byte("INFO ")

// firstLine gathers the first line a server sends on a socket, until it is whole or is no INFO.
type firstLine struct {
	line []byte
	done bool
}

// add gathers read, and answers the INFO once the line is whole and is one. It is done, and gathers
// nothing more, once the line is whole, does not begin as an INFO does (a TLS record, when TLS
// comes before the INFO), or passes infoLineMax.
func (f *firstLine) add(read []byte) *serverINFO {
	end := bytes.IndexByte(read, '\n')
	if end >= 0 {
		read = read[:end]
	}
	f.line = append(f.line, read...)
	begun := min(len(f.line), len(infoPrefix))
	if !bytes.Equal(f.line[:begun], infoPrefix[:begun]) || len(f.line) > infoLineMax {
		f.done, f.line = true, nil
		return nil
	}
	if end < 0 {
		return nil
	}
	f.done = true
	line := f.line
	f.line = nil
	if len(line) < len(infoPrefix) {
		return nil
	}
	var info serverINFO
	if err := json.Unmarshal(line[len(infoPrefix):], &info); err != nil {
		var server struct {
			ID string `json:"server_id"`
		}
		if json.Unmarshal(line[len(infoPrefix):], &server) != nil || server.ID == "" {
			return nil
		}
		return &serverINFO{ID: server.ID, unread: true}
	}
	return &info
}
