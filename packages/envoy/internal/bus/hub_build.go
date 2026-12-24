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

type HubGate struct {
	refusal func(context.Context, func(context.Context) (natsversion.HubBuild, error)) error

	mu    sync.Mutex
	links []*gateLink
}

type gateLink struct {
	connection func() *nats.Conn
	checked    *nats.Conn
	server     string
	err        error
}

var errNoConnection = fmt.Errorf("%w: the gate has no connection to the hub to check", natsversion.ErrHubUnread)

func NewHubGate(service natsversion.Service, connections ...func() *nats.Conn) *HubGate {
	return newHubGate(func(ctx context.Context, read func(context.Context) (natsversion.HubBuild, error)) error {
		return natsversion.HubRefusal(ctx, service, read)
	}, connections)
}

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

const hubBuildPoll = 20 * time.Millisecond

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

type serverINFO struct {
	ID        string `json:"server_id"`
	Version   string `json:"version"`
	GitCommit string `json:"git_commit"`
}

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

const infoLineMax = 64 << 10

var infoPrefix = []byte("INFO ")

type firstLine struct {
	line []byte
	done bool
}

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
	err := json.Unmarshal(line[len(infoPrefix):], &info)
	if err != nil {
		return nil
	}
	return &info
}
