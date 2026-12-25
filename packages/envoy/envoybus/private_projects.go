package envoybus

import (
	"context"
	"time"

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

// ConnectPrivateProjects connects the private projects' writer. subjectsReread is how often its
// client reads the stream's deployed subjects again; zero keeps the bus's default.
func ConnectPrivateProjects(name string, urls []string, environment func(string) (string, bool), subjectsReread time.Duration) (*PrivateProjects, error) {
	options := []bus.ConnectOption{bus.WithName(name), bus.WithEnvironment(environment), bus.WithConnectInBackground(), bus.WithSilentCutDetection()}
	if subjectsReread > 0 {
		options = append(options, bus.WithStreamSubjectsRefresh(subjectsReread))
	}
	writer, err := bus.ConnectPrivateProjects(urls, options...)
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
