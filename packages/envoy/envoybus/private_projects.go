package envoybus

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
)

var ErrRefused error = bus.ErrPublishDenied

func BucketMissing(err error) bool { return bus.BucketMissing(err) }

type PrivateProjects struct {
	writer *bus.PrivateProjects
}

type PrivateProjectsSync struct {
	Put, Deleted []string
}

func ConnectPrivateProjects(name string, urls []string, environment func(string) (string, bool), credential natscred.Credential) (*PrivateProjects, error) {
	option, keeper, err := credential.Option()
	if err != nil {
		return nil, err
	}
	writer, err := bus.ConnectPrivateProjects(urls, bus.WithName(name), bus.WithEnvironment(environment),
		bus.WithCredential(option, keeper), bus.WithConnectInBackground(), bus.WithSilentCutDetection())
	if err != nil {
		return nil, err
	}
	return &PrivateProjects{writer: writer}, nil
}

func (p *PrivateProjects) Connected() bool { return p.writer.Connected() }

func (p *PrivateProjects) Close() { p.writer.Close() }

func (p *PrivateProjects) Sync(ctx context.Context, private func(context.Context) ([]string, error)) (PrivateProjectsSync, error) {
	synced, err := p.writer.Sync(ctx, private)
	return PrivateProjectsSync{Put: synced.Put, Deleted: synced.Deleted}, err
}
