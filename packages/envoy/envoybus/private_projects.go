package envoybus

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/bus"
)

var ErrRefused error = bus.ErrPublishDenied

func BucketMissing(err error) bool { return bus.BucketMissing(err) }

// ErrPrivateProjectsUnsynced means the bucket has no live completion marker.
var ErrPrivateProjectsUnsynced error = bus.ErrPrivateProjectsUnsynced

// PrivateProjectsReader reads the listener's private-project snapshot.
type PrivateProjectsReader struct {
	client *bus.Client
}

// ConnectPrivateProjectsReader starts a reconnecting connection using the service
// credential supplied by environment. The credential needs read access to the
// listener's private-projects bucket and reply subscriptions under inboxPrefix.
func ConnectPrivateProjectsReader(name string, urls []string, environment func(string) (string, bool), inboxPrefix string) (*PrivateProjectsReader, error) {
	if inboxPrefix == "" {
		return nil, errors.New("the private projects reader needs an inbox prefix")
	}
	options := append(connectOptions(name, environment), bus.WithInboxPrefix(inboxPrefix))
	client, err := bus.Connect(urls, options...)
	if err != nil {
		return nil, err
	}
	return &PrivateProjectsReader{client: client}, nil
}

// Connected reports whether the reader has a live NATS connection.
func (p *PrivateProjectsReader) Connected() bool { return p.client.Connected() }

// Close stops the reader's connection and reconnect attempts.
func (p *PrivateProjectsReader) Close() { p.client.Close() }

// Read returns a sorted snapshot within ten seconds or the caller's earlier
// deadline. A synchronized bucket with no private projects returns an empty,
// non-nil slice. A missing, unsynchronized, or denied snapshot returns an error.
func (p *PrivateProjectsReader) Read(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conn := p.client.ConnectedConn()
	if conn == nil {
		return nil, bus.ErrReconnecting
	}
	kv, err := bus.OpenPrivateProjectsSnapshot(ctx, conn)
	if err != nil {
		return nil, err
	}
	_, projects, err := bus.ReadPrivateProjectsSnapshot(ctx, kv)
	return projects, err
}

type PrivateProjects struct {
	writer *bus.PrivateProjects
}

// ProjectPrivacy is what the database says of one project: whether its switches explain it and its
// key, and the revision and the state of the newest one. The zero value is a project the database
// does not have.
type ProjectPrivacy struct {
	Explained   bool
	Newest      int64
	NewestState string
}

// UnexplainedProject is a project whose key and whose rows in the database no person's switch
// explains together. Revision and State are what its key names: 0 where it has no key. A key that
// somebody wrote by hand has no state, and names the microsecond at which NATS stored it.
type UnexplainedProject struct {
	Project  string
	Revision int64
	State    string
}

// PrivateProjectsSync is what a Sync did: whether it read both stores, also where a write failed
// after that, the project keys it wrote and deleted, and the projects it left as they were because
// no switch explains them.
type PrivateProjectsSync struct {
	Compared     bool
	Put, Deleted []string
	Unexplained  []UnexplainedProject
}

func ConnectPrivateProjects(name string, urls []string, environment func(string) (string, bool)) (*PrivateProjects, error) {
	return connectPrivateProjects(name, urls, environment)
}

func connectPrivateProjects(name string, urls []string, environment func(string) (string, bool), options ...bus.ConnectOption) (*PrivateProjects, error) {
	writer, err := bus.ConnectPrivateProjects(urls, append(options, connectOptions(name, environment)...)...)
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

// AwaitConnected waits until the connection is up, and answers false where ctx ended first.
func (p *PrivateProjects) AwaitConnected(ctx context.Context) bool {
	return p.writer.AwaitConnected(ctx)
}

// Sync compares the bucket's project keys with the database. It reads the keys first and hands
// read the revision that each names; read answers what the database says of each of those projects and
// of every other one that is private or whose newest switch is not cancelled. Sync then writes the
// key of each project whose newest switch is prepared or committed, as that switch's revision and
// state, and deletes the key of each one whose newest switch is cancelled, both only over what it
// read: that key, its delete marker or nothing. A key that the server refuses to write keeps no
// other one from being written or deleted. A refusal by the grant ends the Sync, and so does a write
// with no answer. All its writes have 2 seconds together, because the caller repairs the unexplained
// projects after them. A project that no switch explains it leaves alone and answers, also beside the
// error of a write that failed.
func (p *PrivateProjects) Sync(ctx context.Context, read func(ctx context.Context, named map[string]int64) (map[string]ProjectPrivacy, error)) (PrivateProjectsSync, error) {
	synced, err := p.writer.Sync(ctx, func(ctx context.Context, named map[string]int64) (map[string]bus.ProjectPrivacy, error) {
		projects, err := read(ctx, named)
		if err != nil {
			return nil, err
		}
		says := make(map[string]bus.ProjectPrivacy, len(projects))
		for project, privacy := range projects {
			says[project] = bus.ProjectPrivacy(privacy)
		}
		return says, nil
	})
	result := PrivateProjectsSync{Compared: synced.Compared, Put: synced.Put, Deleted: synced.Deleted}
	for _, project := range synced.Unexplained {
		result.Unexplained = append(result.Unexplained, UnexplainedProject(project))
	}
	return result, err
}
