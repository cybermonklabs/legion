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

// ProjectPrivacy is what the database says of one project. Newest and NewestState are the revision
// and the state of its newest switch, and NamedState the state of the switch whose revision the
// project's key names: zero and empty where the database holds no such switch. The zero value is a
// project the database does not have.
type ProjectPrivacy struct {
	Exists, Private bool
	Newest          int64
	NewestState     string
	NamedState      string
}

// UnexplainedProject is a project whose key and whose rows in the database no person's switch
// explains together. Revision and State are the switch its key names, zero and empty where the key
// names none or there is no key.
type UnexplainedProject struct {
	Project  string
	Revision int64
	State    string
	Read     ProjectPrivacy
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

// AwaitConnected waits until the connection is up, and answers false where ctx ended first.
func (p *PrivateProjects) AwaitConnected(ctx context.Context) bool {
	return p.writer.AwaitConnected(ctx)
}

// Sync compares the bucket's project keys with the database. It reads the keys first and hands
// read the revision that each names, 0 for a key that names none; read answers what the database
// says of each of those projects and of every other one that is private or has a switch to private
// open. Sync then writes the key of each project whose newest switch is prepared or committed, as
// that switch's revision and state, and deletes the key of each one whose switch a newer row
// cancelled, both only over the key it read. A key that the server refuses to write keeps no other
// one from being written or deleted. A write with no answer ends the Sync, since each later one
// would wait for its own. A project that no switch explains it leaves alone and answers, also
// beside the error of a write that failed.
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
		result.Unexplained = append(result.Unexplained, UnexplainedProject{
			Project: project.Project, Revision: project.Revision, State: project.State, Read: ProjectPrivacy(project.Read),
		})
	}
	return result, err
}
