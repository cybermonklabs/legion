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

func ConnectPrivateProjects(name string, urls []string, environment func(string) (string, bool)) (*PrivateProjects, error) {
	writer, err := bus.ConnectPrivateProjects(urls, bus.WithName(name), bus.WithEnvironment(environment),
		bus.WithConnectInBackground(), bus.WithSilentCutDetection())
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

// CaptureClose ends the client's callback work before capturing its connection. It returns
// handles only: the caller runs closeIt under its original Close observer, calls release only
// if that observer expires, then joins closeIt's actual return and calls joinTransport to wait
// until every admitted lower call on that connection and its descendants have returned.
func (p *PrivateProjects) CaptureClose() (closeIt, release, joinTransport func()) {
	return p.writer.CaptureClose()
}

func (p *PrivateProjects) Sync(ctx context.Context, private func(context.Context) ([]string, error)) (PrivateProjectsSync, error) {
	synced, err := p.writer.Sync(ctx, private)
	return PrivateProjectsSync{Put: synced.Put, Deleted: synced.Deleted}, err
}
