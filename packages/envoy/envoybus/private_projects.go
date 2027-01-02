package envoybus

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
)

var ErrRefused error = bus.ErrPublishDenied

func BucketMissing(err error) bool { return bus.BucketMissing(err) }

var (
	// ErrPrivateProjectsUnsynced means that the bucket of private projects holds no completion marker.
	ErrPrivateProjectsUnsynced error = bus.ErrPrivateProjectsUnsynced
	// ErrPrivateProjectsMarker means that the bucket's completion marker is none that Dispatch wrote: the
	// NATS server wrote it, or it holds no UTC time in RFC3339Nano.
	ErrPrivateProjectsMarker error = bus.ErrPrivateProjectsMarker
)

// PrivateProjectsReader reads the list of private projects by the listener's rule, and writes nothing.
type PrivateProjectsReader struct {
	client *bus.Client
}

// ConnectPrivateProjectsReader connects in the background with the credential that environment names.
// The credential needs the stream info and the stream message get of the bucket's stream, and the
// replies under inboxPrefix, which is the connection's inbox prefix. An empty inboxPrefix is refused.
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

// Connected says whether the reader has a live connection.
func (p *PrivateProjectsReader) Connected() bool { return p.client.Connected() }

// Close ends the reader's connection and its reconnects.
func (p *PrivateProjectsReader) Close() { p.client.Close() }

// Read reads each key that the stream's leader lists and returns the private projects, sorted and each
// once, by the rule the listener reads the list by (bus.ReadPrivateProjects). It ends within 10 seconds,
// or at ctx's earlier deadline. A whole list with no private project is empty, not nil. It returns an
// error and no list for a missing bucket (BucketMissing), no completion marker
// (ErrPrivateProjectsUnsynced), a marker that Dispatch did not write (ErrPrivateProjectsMarker), a read
// the grant refuses (ErrRefused), a listed key that the reader cannot read, and no connection.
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
	kv, err := bus.OpenPrivateProjects(ctx, conn)
	if err != nil {
		return nil, err
	}
	state, err := kv.ReadLeadersState(ctx)
	if err != nil {
		return nil, err
	}
	projects, _, err := bus.ReadPrivateProjects(ctx, kv, state)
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
// explains together. Revision and State are what its key names: 0 where it has no key, or an entry
// that Dispatch did not write. A key that somebody wrote by hand has no state, and names the
// microsecond at which NATS stored it.
type UnexplainedProject struct {
	Project  string
	Revision int64
	State    string
}

// ForeignEntry is an entry that Dispatch did not write, under a project's key or as the completion
// marker, and that a Sync replaced. Found is "a deletion", the value where it names a switch's
// revision and state, or "another value", which is not shown because it can be any message's text.
type ForeignEntry struct {
	Key   string
	Found string
}

// PrivateProjectsSync is what a Sync did: whether it read both stores, also where a write failed after that,
// whether another process wrote or deleted a key or the mark that it was about to, whether the bucket carries
// a completion marker that counts, the project keys it wrote and deleted, the entries that Dispatch did not
// write and that it replaced, and the projects it left as they were because no switch explains them. A key
// that it wrote over such an entry is in Put too, and a deletion of one is in Foreign alone. Rewritten names
// the keys that it wrote again as they stood, a deletion as a deletion, because the stream's leader listed
// them and did not give them, or because somebody else than Dispatch deleted the key. Refused names the keys,
// the mark among them, whose write the leader refused because it finds no number for them. Where another
// process moved the mark, a Sync has not compared the two stores. Complete says that the mark stands for this
// comparison, so the bucket holds each private project: Marked is true for an older mark too. NoProject names
// the keys that it wrote again, and that are not in Put, because the key's deletion is not Dispatch's and the
// database does not have the project.
// Lost names the keys that another process wrote or deleted first, so what they name now is not known.
// RewritesFailed says, beside an error, that only writes of keys that it writes again as they stood failed, so
// each key that a switch changes was written, refused or lost.
type PrivateProjectsSync struct {
	Compared       bool
	Overtaken      bool
	Marked         bool
	Complete       bool
	RewritesFailed bool
	Put, Deleted   []string
	NoProject      []string
	Foreign        []ForeignEntry
	Rewritten      []string
	Refused        []string
	Lost           []string
	Unexplained    []UnexplainedProject
}

// ConnectPrivateProjects connects in the background. It still tries each server once before it
// returns, and a server that does not answer holds it for the connect timeout. An option of
// bus.StartTries changes that.
func ConnectPrivateProjects(name string, urls []string, environment func(string) (string, bool), credential natscred.Credential, options ...bus.ConnectOption) (*PrivateProjects, error) {
	option, err := bus.WithProcessCredential(credential)
	if err != nil {
		return nil, err
	}
	options = append(options, connectOptions(name, environment)...)
	writer, err := bus.ConnectPrivateProjects(urls, append(options, option)...)
	if err != nil {
		return nil, err
	}
	return &PrivateProjects{writer: writer}, nil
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
// projects after them. A project that no switch explains it answers, also beside the error of a write that
// failed, and it never deletes the key of one, but can write it again as it stood (Rewritten).
//
// Three forms of an entry do not count as written by Dispatch or by a person: one with the headers of a
// message that the NATS server wrote, or with a header block in any other form than JetStream's own, one with
// an empty value, and one whose value is a JSON object. Of the three, only the first applies to a deletion.
// Sync tells read of no such entry, and puts in its place what read says of the project: its key, or a
// deletion where read says nothing of it. Any other value that a person writes by hand counts as a switch to
// private.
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
	result := PrivateProjectsSync{
		Compared: synced.Compared, Overtaken: synced.Overtaken, Marked: synced.Marked, Complete: synced.Complete, RewritesFailed: synced.RewritesFailed,
		Put: synced.Put, Deleted: synced.Deleted, NoProject: synced.NoProject, Rewritten: synced.Rewritten, Refused: synced.Refused, Lost: synced.Lost,
	}
	for _, entry := range synced.Foreign {
		result.Foreign = append(result.Foreign, ForeignEntry(entry))
	}
	for _, project := range synced.Unexplained {
		result.Unexplained = append(result.Unexplained, UnexplainedProject(project))
	}
	return result, err
}
