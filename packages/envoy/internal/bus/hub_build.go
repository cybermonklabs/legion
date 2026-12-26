package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsversion"
)

// HubGate is whether a service on the hub serves, by the build of the server its connection is on
// (natsversion.HubRefusal): nil while the hub's rule does not check the service, which reads
// nothing, and otherwise nil only while the rule passes that server's build; an error wraps
// natsversion.ErrHubNotFixed or natsversion.ErrHubUnread. It checks once per server the connection
// is on: at the first Serving, and again once a reconnect, or a client's replacement connection,
// puts it on another server. It reads no other server, so during a hub rollout a service can serve
// while a server that is not fixed leads the streams it uses.
//
// It reads the build from the INFO the server sent first when the bus dialled it, which the bus's
// dialer keeps for each socket it hands nats.go (severableConn), since nats.go keeps no git_commit
// of the INFO it reads. Every connection of Connect, ConnectOwningStream and Dial is dialled so,
// and its INFO comes before any TLS, since the bus never sets nats.go's TLSHandshakeFirst. A
// connection the bus did not dial has no such INFO, and is refused once the rule checks the
// service.
type HubGate struct {
	refusal func(context.Context, func(context.Context) (natsversion.HubBuild, error)) error

	mu    sync.Mutex
	links []*gateLink
}

// gateLink is one connection a gate checks. checked and server are the connection and the server
// its last check read, and err that check's answer; server is "" when the check read no server,
// and then the next Serving checks it again.
type gateLink struct {
	connection func() *nats.Conn
	checked    *nats.Conn
	server     string
	err        error
}

// errNoConnection is what a gate made with no connection answers, since it has no server to pass.
var errNoConnection = fmt.Errorf("%w: the gate has no connection to the hub to check", natsversion.ErrHubUnread)

// NewHubGate is the gate of service, whose connections to the hub connections answer, each a
// Client's Connection, which the client replaces after a close, or a connection Dial returned. A
// service with more than one connection to the hub passes each one, and serves only while the
// server every one of them is on passes.
func NewHubGate(service natsversion.Service, connections ...func() *nats.Conn) *HubGate {
	return newHubGate(func(ctx context.Context, read func(context.Context) (natsversion.HubBuild, error)) error {
		return natsversion.HubRefusal(ctx, service, read)
	}, connections)
}

// NewHubGateForTest is NewHubGate checking rule in place of the hub's own rule, which is unset
// until a release hold or the first fixed build, for a test of a service on the hub. t keeps it
// out of a service's own code.
func NewHubGateForTest(t testing.TB, service natsversion.Service, rule natsversion.HubRule, connections ...func() *nats.Conn) *HubGate {
	t.Helper()
	return newHubGate(func(ctx context.Context, read func(context.Context) (natsversion.HubBuild, error)) error {
		return rule.Refusal(ctx, service, read)
	}, connections)
}

func newHubGate(refusal func(context.Context, func(context.Context) (natsversion.HubBuild, error)) error, connections []func() *nats.Conn) *HubGate {
	g := &HubGate{refusal: refusal}
	for _, connection := range connections {
		g.links = append(g.links, &gateLink{connection: connection})
	}
	return g
}

// Serving answers nil while the service may serve, and otherwise the refusal it stops serving on:
// the first of its connections whose server does not pass. The service asks it at start, and
// again whenever it would serve after a connection event. A check waits out a reconnect, up to
// natsversion.VersionWait or the end of ctx, and then answers natsversion.ErrNotConnected, wrapped.
func (g *HubGate) Serving(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.links) == 0 {
		return errNoConnection
	}
	for _, link := range g.links {
		if err := g.check(ctx, link); err != nil {
			return err
		}
	}
	return nil
}

// check is link's answer: its last one while the connection is still on the server that check
// read, and otherwise a new check of the server it is on.
func (g *HubGate) check(ctx context.Context, link *gateLink) error {
	conn := link.connection()
	server := conn.ConnectedServerId()
	if server != "" && conn == link.checked && server == link.server {
		return link.err
	}
	server = ""
	link.err = g.refusal(ctx, func(ctx context.Context) (natsversion.HubBuild, error) {
		build, id, err := connectedHubBuild(ctx, conn)
		server = id
		return build, err
	})
	link.checked, link.server = conn, server
	return link.err
}

// hubBuildPoll is how often connectedHubBuild looks again at a connection that is not connected.
const hubBuildPoll = 20 * time.Millisecond

// connectedHubBuild is the build the INFO of the server conn is connected to named, and that
// server's id, from the latest socket the bus dialled to that server (severableDialer.serverINFO),
// found by the server id conn reports, so after a reconnect to another server it reads that one.
func connectedHubBuild(ctx context.Context, conn *nats.Conn) (natsversion.HubBuild, string, error) {
	dialer, ok := conn.Opts.CustomDialer.(*severableDialer)
	if !ok {
		return natsversion.HubBuild{}, "", errors.New("the connection was not dialled by the bus, so no INFO of its server was kept")
	}
	ctx, cancel := context.WithTimeout(ctx, natsversion.VersionWait)
	defer cancel()
	for {
		if id := conn.ConnectedServerId(); id != "" {
			info := dialer.serverINFO(id)
			if info == nil {
				return natsversion.HubBuild{}, id, fmt.Errorf("the server %s sent no INFO the bus could read before TLS when it was dialled", id)
			}
			if info.unread {
				return natsversion.HubBuild{}, id, fmt.Errorf("the server %s sent an INFO whose version or git_commit the bus cannot read", id)
			}
			return natsversion.HubBuild{Version: info.Version, GitCommit: info.GitCommit}, id, nil
		}
		if conn.IsClosed() {
			return natsversion.HubBuild{}, "", errors.New("the NATS connection is closed and not connected")
		}
		select {
		case <-ctx.Done():
			return natsversion.HubBuild{}, "", fmt.Errorf("%w: it reported no server within the wait (%w)", natsversion.ErrNotConnected, ctx.Err())
		case <-time.After(hubBuildPoll):
		}
	}
}

// serverINFO is what a HubGate reads of the INFO a server sends first: its id, which
// nats.go reports for the connection, and its build. unread marks an INFO that names its server
// but whose build does not decode.
type serverINFO struct {
	ID        string `json:"server_id"`
	Version   string `json:"version"`
	GitCommit string `json:"git_commit"`
	unread    bool
}

// serverINFO is the INFO of the server whose id is id from the latest socket the dialer holds of
// that server, or nil for none. A latest socket whose INFO named the server but no build it could
// read answers that, never an earlier socket's build of the same server.
func (d *severableDialer) serverINFO(id string) *serverINFO {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := len(d.open) - 1; i >= 0; i-- {
		if conn := d.open[i].Value(); conn != nil {
			if info := conn.info.Load(); info != nil && info.ID == id {
				return info
			}
		}
	}
	return nil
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
