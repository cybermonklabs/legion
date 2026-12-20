package bus

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// privateProjectMark is the value of each key of PrivateProjectsBucket. No reader reads it: a key
// says its project is private by being there.
const privateProjectMark = "private"

// PrivateProjectsSyncedKey is the key of PrivateProjectsBucket that says a writer's pass completed
// (PrivateProjects.Sync): every key a pass put and deleted had landed when it wrote this one. Its
// value is the time of that pass, RFC 3339 in UTC. It is no project's: a project key is upper case,
// and the writer drops this key from what it reads as private, so no reader takes it for a project.
// A listener trusts a listing of the bucket only while this key is in it (cmd/listener's
// privateProjects): a bucket a writer created and has not finished filling holds none.
const PrivateProjectsSyncedKey = "synced"

// PrivateProjects keeps PrivateProjectsBucket, on a client of its own, holding a key for each
// private project and no other key (Sync): the writer of the bucket, which Dispatch runs.
type PrivateProjects struct {
	client   *Client
	replicas int

	// mu holds one Sync at a time, and guards the fields below it.
	mu sync.Mutex
	// kv is the bucket's handle, opened on the connection kv.Conn() names, and the zero KeyValue
	// until a Sync has opened it.
	kv KeyValue
	// listed is what the last Sync that listed the bucket and completed read: the private
	// projects, and the bucket's stream as the list read it. nil until such a Sync.
	listed *privateProjectsListed
}

// privateProjectsListed is the private projects a Sync read and the stream of the bucket it
// listed, by the time the stream was created and its last sequence.
type privateProjectsListed struct {
	private []string
	created time.Time
	lastSeq uint64
}

// PrivateProjectsSync is what one Sync did: the project keys it put and deleted, each in order.
type PrivateProjectsSync struct {
	Put, Deleted []string
}

// PrivateProjectsNoGrantBackoff is how long a refused open of PrivateProjectsBucket holds off the
// next request of it (WithCopiedBucketNoGrantBackoff), shorter than CopiedBucketNoGrantBackoff
// because a refusal of the bucket leaves every project reading as public: once a hub's grant
// allows the bucket, its writer and readers ask it again within a minute.
const PrivateProjectsNoGrantBackoff = time.Minute

// ConnectPrivateProjects makes the writer of PrivateProjectsBucket, on a client of its own that
// Connect makes with options, which creates the bucket at replicas copies (ReplicasEnvVar). The
// client names the bucket as one it keeps (WithKeptBuckets), and it owns no stream, so no keeper
// raises the bucket; what keeping it buys is the shared reading of a refused request of the bucket
// (bucket_grant.go): its first refusal is logged once at WARN where every refusal would be an
// ERROR, and a refused open of the bucket backs off for PrivateProjectsNoGrantBackoff, unless
// options set another, through which each Sync asks the server nothing.
func ConnectPrivateProjects(urls []string, replicas int, options ...ConnectOption) (*PrivateProjects, error) {
	options = append([]ConnectOption{WithCopiedBucketNoGrantBackoff(PrivateProjectsNoGrantBackoff)}, options...)
	client, err := Connect(urls, append(options, WithKeptBuckets(PrivateProjectsBucket))...)
	if err != nil {
		return nil, err
	}
	return &PrivateProjects{client: client, replicas: replicas}, nil
}

func (p *PrivateProjects) Connected() bool { return p.client.Connected() }

func (p *PrivateProjects) Close() { p.client.Close() }

// Sync makes PrivateProjectsBucket hold a key for each project private answers and no other key,
// beside PrivateProjectsSyncedKey, which it writes once every key it put and deleted has landed:
// after a pass that changed the bucket, and after one that found the bucket as private reads but
// lacking that key, as a bucket another writer created and did not finish filling, or one whose key
// was deleted, lacks it. A pass that finds the bucket as private reads and the key present writes
// nothing, so the key's value is the time of the last pass that changed the bucket. Each project
// key's value is privateProjectMark. private answers the keys of the projects that are private
// now, in any order and any number of times. Sync opens the bucket, and creates it when it is
// missing (EnsureKeyValue: file storage, one revision of a key, no TTL), then reads private and,
// after it, the bucket's stream (KeyValue.ReadStreamState). Where neither has changed since the
// last Sync that listed the bucket and completed, it lists nothing and writes nothing: a stream
// with a new creation time is a bucket made again, and one with a new last sequence one a writer
// wrote, this one's own writes among them, so the Sync after a Sync that wrote lists once more and
// finds nothing to write. The stream is read after private, as listStanding reads it after its
// list, so a write another writer made before this read of private is a stream that moved, and
// this Sync lists rather than keeps its last list on the strength of an older read.
//
// Otherwise it lists the keys the bucket holds (KeyValue.HeldEntries), reads private again, and
// reads the stream once more: a list that a write overtook before that read is listed again, with
// private read again after it, so the keys a Sync keeps are keys the bucket held after its read of
// private. It then puts each private key the list lacks and deletes each listed key that is not
// private, a delete fenced on the revision the list read (jetstream.LastRevision). Where it deleted
// any key, it reads private a third time, lists the bucket again after that read, and puts each key
// of that read the new list lacks: one it deleted, one another writer deleted since the first list,
// a key this Sync had kept among them, and one whose project became private since its read after
// its list. Two writers run Sync at once, as two Dispatch processes do, and a project can turn
// private, public and private again while both run. A writer whose last read of private comes
// after the last switch confirms the key against the bucket as it stands after that read - the
// stream unmoved since the list for a Sync that deleted nothing, the new list for one that deleted
// - and puts it where the bucket lacks it; a writer whose last read came before that switch may
// delete the key, and any Sync whose last read comes after the switch puts it back. So a project
// private at a Sync's last read of private holds its key once that Sync and
// every Sync that deleted the key before that read have ended. A delete that another write of the
// key overtook since the list (IsCASConflict) deletes nothing: that writer read private after this
// one listed, and the bucket's new last sequence makes the next Sync list it again. Puts and
// deletes are idempotent, so writers that run at once converge: each one's writes move the stream,
// and each next Sync lists, reads and writes again until no writer finds a key to change.
//
// A Sync while the client has no connection answers ErrReconnecting and asks nothing. A request
// the server refuses under the connection's grant, as a hub whose clients connect as static users
// refuses every call of the bucket, answers an error wrapping ErrPublishDenied; while a refused
// open's backoff runs (CopiedBucketGrantWait), Sync asks the server nothing and answers the same.
// An error of private is returned as it is, and a Sync whose first or second read of private fails
// writes nothing. Every error but private's drops the bucket's handle, so the next Sync opens the
// bucket again, on the connection the client holds then. ctx bounds the whole Sync.
func (p *PrivateProjects) Sync(ctx context.Context, private func(context.Context) ([]string, error)) (PrivateProjectsSync, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	conn := p.client.ConnectedConn()
	if conn == nil {
		return PrivateProjectsSync{}, ErrReconnecting
	}
	if wait := CopiedBucketGrantWait(conn, PrivateProjectsBucket); wait > 0 {
		return PrivateProjectsSync{}, fmt.Errorf("KV_%s: %w: asks again in %s, when the backoff after the refusal of its open ends (%w)",
			PrivateProjectsBucket, ErrPublishDenied, wait.Round(time.Second), ErrCopiedBucketGrantBackoff)
	}
	if p.kv.Conn() != conn {
		kv, err := EnsureKeyValue(ctx, conn, p.client.JS(), &nats.KeyValueConfig{
			Bucket: PrivateProjectsBucket, History: 1, Storage: nats.FileStorage, Replicas: p.replicas,
		})
		if err != nil {
			return PrivateProjectsSync{}, fmt.Errorf("open KV bucket %s: %w", PrivateProjectsBucket, err)
		}
		p.kv = kv
	}
	synced, err := p.sync(ctx, private)
	if err != nil && !synced.privateFailed {
		p.kv = KeyValue{}
	}
	return synced.PrivateProjectsSync, err
}

// privateProjectsPass is what sync did, and whether the error it answers is private's.
type privateProjectsPass struct {
	PrivateProjectsSync
	privateFailed bool
}

// sync is Sync's pass on the open bucket p.kv.
func (p *PrivateProjects) sync(ctx context.Context, private func(context.Context) ([]string, error)) (privateProjectsPass, error) {
	var pass privateProjectsPass
	keys, err := readPrivateProjects(ctx, private)
	if err != nil {
		pass.privateFailed = true
		return pass, err
	}
	state, err := p.kv.ReadStreamState(ctx)
	if err != nil {
		return pass, err
	}
	if last := p.listed; last != nil && slices.Equal(keys, last.private) && state.Created.Equal(last.created) && state.LastSeq == last.lastSeq {
		return pass, nil
	}
	listed, entries, keys, err := p.listStanding(ctx, private, &pass)
	if err != nil {
		return pass, err
	}
	revisions := make(map[string]uint64, len(entries))
	for _, entry := range entries {
		revisions[entry.Key()] = entry.Revision()
	}
	for _, key := range keys {
		if _, ok := revisions[key]; ok {
			continue
		}
		if err := p.put(ctx, key, &pass); err != nil {
			return pass, err
		}
	}
	marked := false
	for _, entry := range entries {
		key := entry.Key()
		if key == PrivateProjectsSyncedKey {
			marked = true
			continue
		}
		if _, private := slices.BinarySearch(keys, key); private {
			continue
		}
		err := p.kv.DeleteWithin(ctx, key, jetstream.LastRevision(entry.Revision()))
		if IsCASConflict(err) {
			continue
		}
		if err != nil {
			return pass, fmt.Errorf("delete %s from KV bucket %s: %w", key, PrivateProjectsBucket, err)
		}
		pass.Deleted = append(pass.Deleted, key)
	}
	if len(pass.Deleted) > 0 {
		if keys, err = readPrivateProjects(ctx, private); err != nil {
			pass.privateFailed = true
			return pass, err
		}
		// The bucket as it stands after that read decides, not the first list: another writer may
		// have deleted a key this Sync kept, on a read of private that this one overtook.
		_, standing, err := p.kv.HeldEntries(ctx, ">")
		if err != nil {
			return pass, fmt.Errorf("list KV bucket %s: %w", PrivateProjectsBucket, err)
		}
		held := make(map[string]bool, len(standing))
		for _, entry := range standing {
			held[entry.Key()] = true
		}
		for _, key := range keys {
			if held[key] {
				continue
			}
			if err := p.put(ctx, key, &pass); err != nil {
				return pass, err
			}
		}
	}
	// Every key this pass put and deleted has landed, so the pass is complete: a listener may take
	// a listing holding the marker as the private projects as of this pass or later.
	if !marked || len(pass.Put) > 0 || len(pass.Deleted) > 0 {
		if _, err := p.kv.PutWithin(ctx, PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
			return pass, fmt.Errorf("put %s in KV bucket %s: %w", PrivateProjectsSyncedKey, PrivateProjectsBucket, err)
		}
	}
	p.listed = &privateProjectsListed{private: keys, created: listed.Created, lastSeq: listed.LastSeq}
	return pass, nil
}

// listStanding lists the bucket and reads private after the list, again until a read of the
// bucket's stream after that read finds it where the list left it, and answers the stream as that
// list read it, its entries, and the private keys read after it. A list some write overtook before
// private was read may not hold a key that write deleted, so the keys a Sync keeps on its strength
// would not be in the bucket.
func (p *PrivateProjects) listStanding(ctx context.Context, private func(context.Context) ([]string, error), pass *privateProjectsPass) (StreamState, []nats.KeyValueEntry, []string, error) {
	for {
		listed, held, err := p.kv.HeldEntries(ctx, ">")
		if err != nil {
			return StreamState{}, nil, nil, fmt.Errorf("list KV bucket %s: %w", PrivateProjectsBucket, err)
		}
		keys, err := readPrivateProjects(ctx, private)
		if err != nil {
			pass.privateFailed = true
			return StreamState{}, nil, nil, err
		}
		after, err := p.kv.ReadStreamState(ctx)
		if err != nil {
			return StreamState{}, nil, nil, err
		}
		if after.Created.Equal(listed.Created) && after.LastSeq == listed.LastSeq {
			return listed, held, keys, nil
		}
	}
}

func (p *PrivateProjects) put(ctx context.Context, key string, pass *privateProjectsPass) error {
	if _, err := p.kv.PutWithin(ctx, key, []byte(privateProjectMark)); err != nil {
		return fmt.Errorf("put %s in KV bucket %s: %w", key, PrivateProjectsBucket, err)
	}
	pass.Put = append(pass.Put, key)
	return nil
}

// readPrivateProjects is private's answer, sorted and each key once, without
// PrivateProjectsSyncedKey, which names no project.
func readPrivateProjects(ctx context.Context, private func(context.Context) ([]string, error)) ([]string, error) {
	keys, err := private(ctx)
	if err != nil {
		return nil, err
	}
	keys = slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return key == PrivateProjectsSyncedKey })
	slices.Sort(keys)
	return slices.Compact(keys), nil
}
