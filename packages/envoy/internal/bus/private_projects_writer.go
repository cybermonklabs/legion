package bus

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const privateProjectMark = "private"

// PrivateProjectsSyncedKey is the writer's completion marker. Its value is the time of the write, and a second word after it while
// Dispatch may hide anything from anybody: a private project, or a limited person with every project public. It is no key of its
// own, since a listener of an earlier release takes every other key for a private project, and reads no value.
const PrivateProjectsSyncedKey = "synced"

const privateProjectsMayHide = "restricted"

func syncedMarker(at time.Time, mayHide bool) []byte {
	marker := at.UTC().Format(time.RFC3339Nano)
	if mayHide {
		marker += " " + privateProjectsMayHide
	}
	return []byte(marker)
}

// SyncedMarkerMayHide reads what a completion marker says: whether Dispatch may hide anything from anybody. Any word after the time
// says so, so that a listener fails closed on a word it does not know. A marker of an earlier release has none.
func SyncedMarkerMayHide(marker []byte) bool { return len(bytes.Fields(marker)) > 9 }

type PrivateProjects struct {
	client *Client

	mu     sync.Mutex
	kv     KeyValue
	listed *privateProjectsListed
}

type privateProjectsListed struct {
	private []string
	mayHide bool
	state   StreamState
}

type PrivateProjectsSync struct {
	Put, Deleted []string
}

const PrivateProjectsNoGrantBackoff = time.Minute

func ConnectPrivateProjects(urls []string, options ...ConnectOption) (*PrivateProjects, error) {
	options = append([]ConnectOption{WithCopiedBucketNoGrantBackoff(PrivateProjectsNoGrantBackoff)}, options...)
	client, err := Connect(urls, append(options, WithKeptBuckets(PrivateProjectsBucket))...)
	if err != nil {
		return nil, err
	}
	return &PrivateProjects{client: client}, nil
}

func (p *PrivateProjects) Connected() bool { return p.client.Connected() }

func (p *PrivateProjects) Close() { p.client.Close() }

func (p *PrivateProjects) Sync(ctx context.Context, private func(context.Context) (keys []string, mayHide bool, err error)) (PrivateProjectsSync, error) {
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
		kv, err := OpenKeyValue(ctx, conn, p.client.JS(), PrivateProjectsBucket)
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

type privateProjectsPass struct {
	PrivateProjectsSync
	privateFailed bool
}

func (p *PrivateProjects) sync(ctx context.Context, private func(context.Context) (keys []string, mayHide bool, err error)) (privateProjectsPass, error) {
	var pass privateProjectsPass
	keys, mayHide, err := readPrivateProjects(ctx, private)
	if err != nil {
		pass.privateFailed = true
		return pass, err
	}
	state, err := p.kv.ReadStreamState(ctx)
	if err != nil {
		return pass, err
	}
	if last := p.listed; last != nil && slices.Equal(keys, last.private) && mayHide == last.mayHide && state.Unchanged(last.state) {
		return pass, nil
	}
	listed, entries, keys, mayHide, err := p.listStanding(ctx, private, &pass)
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
			marked = SyncedMarkerMayHide(entry.Value()) == mayHide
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
		if keys, mayHide, err = readPrivateProjects(ctx, private); err != nil {
			pass.privateFailed = true
			return pass, err
		}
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
	if !marked || len(pass.Put) > 0 || len(pass.Deleted) > 0 {
		if _, err := p.kv.PutWithin(ctx, PrivateProjectsSyncedKey, syncedMarker(time.Now(), mayHide)); err != nil {
			return pass, fmt.Errorf("put %s in KV bucket %s: %w", PrivateProjectsSyncedKey, PrivateProjectsBucket, err)
		}
	}
	p.listed = &privateProjectsListed{private: keys, mayHide: mayHide, state: listed}
	return pass, nil
}

func (p *PrivateProjects) listStanding(ctx context.Context, private func(context.Context) (keys []string, mayHide bool, err error), pass *privateProjectsPass) (listed StreamState, held []nats.KeyValueEntry, keys []string, mayHide bool, err error) {
	for {
		if listed, held, err = p.kv.HeldEntries(ctx, ">"); err != nil {
			return StreamState{}, nil, nil, false, fmt.Errorf("list KV bucket %s: %w", PrivateProjectsBucket, err)
		}
		if keys, mayHide, err = readPrivateProjects(ctx, private); err != nil {
			pass.privateFailed = true
			return StreamState{}, nil, nil, false, err
		}
		after, err := p.kv.ReadStreamState(ctx)
		if err != nil {
			return StreamState{}, nil, nil, false, err
		}
		if after.Unchanged(listed) {
			return listed, held, keys, mayHide, nil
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

func readPrivateProjects(ctx context.Context, private func(context.Context) (keys []string, mayHide bool, err error)) ([]string, bool, error) {
	keys, mayHide, err := private(ctx)
	if err != nil {
		return nil, false, err
	}
	keys = slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return key == PrivateProjectsSyncedKey })
	slices.Sort(keys)
	return slices.Compact(keys), mayHide, nil
}
