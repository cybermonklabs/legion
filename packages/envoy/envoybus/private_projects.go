package envoybus

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

// ErrRefused means the NATS hub's grant refused a request of the operation to the connection's
// user: a hub whose clients connect as static users refuses every call on the private-projects
// bucket, since only the auth service grants them.
var ErrRefused error = bus.ErrPublishDenied

// PrivateProjects owns a connection dedicated to writing the private-projects bucket: one key for
// each private Dispatch project, which every listener reads to hold each session to the projects
// its token names. Dispatch alone writes it, through Sync.
type PrivateProjects struct {
	writer *bus.PrivateProjects
}

// PrivateProjectsSync is what one Sync did: the project keys it put and deleted, each in order.
type PrivateProjectsSync struct {
	Put, Deleted []string
}

// ConnectPrivateProjects opens a dedicated connection in the background using the credentials in
// environment, such as NATS_SERVICE_TOKEN_FILE. It does not wait for the server. Pass
// os.LookupEnv to use the process environment. replicas is the deployment's replica count
// (ENVOY_NATS_REPLICAS), at which a Sync creates the bucket where it is missing.
func ConnectPrivateProjects(name string, urls []string, environment func(string) (string, bool), replicas int) (*PrivateProjects, error) {
	writer, err := bus.ConnectPrivateProjects(urls, replicas, bus.WithName(name), bus.WithEnvironment(environment),
		bus.WithConnectInBackground(), bus.WithSilentCutDetection())
	if err != nil {
		return nil, err
	}
	return &PrivateProjects{writer: writer}, nil
}

func (p *PrivateProjects) Connected() bool { return p.writer.Connected() }

func (p *PrivateProjects) Close() { p.writer.Close() }

// Sync makes the bucket hold a key for each project private answers and no other key but the
// completion marker "synced", creating the bucket where it is missing; it puts the marker, with the
// pass's time, once its other puts and deletes have landed, after a pass that changed the bucket or
// found it without the marker, and a listener trusts a listing only while it holds the marker. A
// read of private that names the marker writes no key for it. private answers the keys of the
// projects that are private now; Sync calls it before it reads the bucket's state, after it lists
// the bucket, and, where it deleted a key, after its deletes, putting each key of that last read
// the bucket may lack. So two processes that run Sync at once converge, and a project private at a
// Sync's last read holds its key once that Sync and every Sync that deleted the key before that
// read have ended. A Sync that finds neither the private projects nor the bucket changed since its
// last list writes nothing. A Sync while the connection is down answers ErrReconnecting, and one
// the hub's grant refuses answers an error matching ErrRefused; after a refusal, Syncs ask the
// server nothing for a minute and answer the same. An error of private is returned as it is. ctx
// bounds the whole Sync.
func (p *PrivateProjects) Sync(ctx context.Context, private func(context.Context) ([]string, error)) (PrivateProjectsSync, error) {
	synced, err := p.writer.Sync(ctx, private)
	return PrivateProjectsSync{Put: synced.Put, Deleted: synced.Deleted}, err
}
