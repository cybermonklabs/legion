package envoybus

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

var ErrRefused error = bus.ErrPublishDenied

func BucketMissing(err error) bool { return bus.BucketMissing(err) }

type PrivateProjects struct {
	writer *bus.PrivateProjects
}

type PrivateProjectsSync struct {
	Put, Deleted []string
}

// ConnectPrivateProjects opens the private-project writer with the connection's reply inbox prefix.
// An empty inboxPrefix keeps nats.go's default.
func ConnectPrivateProjects(name string, urls []string, environment func(string) (string, bool), inboxPrefix string) (*PrivateProjects, error) {
	writer, err := bus.ConnectPrivateProjects(urls, bus.WithName(name), bus.WithEnvironment(environment),
		bus.WithConnectInBackground(), bus.WithSilentCutDetection(), bus.WithInboxPrefix(inboxPrefix))
	if err != nil {
		return nil, err
	}
	return &PrivateProjects{writer: writer}, nil
}

func ConnectsAsStaticUser(environment func(string) (string, bool)) bool {
	return bus.ConnectsAsStaticUser(environment)
}

func (p *PrivateProjects) Connected() bool { return p.writer.Connected() }

func (p *PrivateProjects) Close() { p.writer.Close() }

func (p *PrivateProjects) Sync(ctx context.Context, private func(context.Context) ([]string, error)) (PrivateProjectsSync, error) {
	synced, err := p.writer.Sync(ctx, private)
	return PrivateProjectsSync{Put: synced.Put, Deleted: synced.Deleted}, err
}
