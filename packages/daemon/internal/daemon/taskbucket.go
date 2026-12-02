package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	// A request the server refuses has no reply. This bounds the wait for that missing reply.
	taskBucketCallTimeout = 10 * time.Second
	// A watch of a deleted bucket can go silent without ending. Check the stream separately.
	taskBucketCheckEvery = 30 * time.Second
	// Keep delete markers long enough for the listener to relay the delete after reconnecting.
	taskBucketMarkerLife = time.Hour
)

// taskBucket keeps the delivered copy of the claim record on Envoy's NATS. Each daemon repairs
// only keys belonging to its project, though all projects use the same bucket and NATS grant.
type taskBucket struct {
	js      jetstream.JetStream
	conn    *nats.Conn
	project string
	nats    natsConnection
	log     *slog.Logger
	recheck chan struct{}

	mu    sync.RWMutex
	kv    jetstream.KeyValue
	epoch string
}

var _ supervise.TaskValues = (*taskBucket)(nil)

func openTaskBucket(ctx context.Context, conn *nats.Conn, project string, nc natsConnection, log *slog.Logger) (*taskBucket, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, fmt.Errorf("open Envoy JetStream for the task bucket %s: %w", legiontasks.Bucket, err)
	}
	b := &taskBucket{js: js, conn: conn, project: project, nats: nc, log: log, recheck: make(chan struct{}, 1)}
	if err := b.ensure(ctx); err != nil {
		return nil, err
	}
	return b, nil
}

// ensure opens or creates the bucket and reads its epoch, the creation time of its stream.
func (b *taskBucket) ensure(ctx context.Context) error {
	created := false
	kv, err := b.lookUp(ctx)
	if errors.Is(err, jetstream.ErrBucketNotFound) {
		kv, created, err = b.create(ctx)
		if err != nil {
			return b.refused("create", err)
		}
	}
	if err != nil {
		return b.refused("open", err)
	}
	stream, err := b.stream(ctx, legiontasks.Stream)
	if err != nil {
		return b.refused("read the epoch of", err)
	}
	epoch := legiontasks.Epoch(stream.CachedInfo().Created)
	b.mu.Lock()
	b.kv, b.epoch = kv, epoch
	b.mu.Unlock()
	b.log.Info("legion daemon opened the task bucket", "bucket", legiontasks.Bucket, "epoch", epoch, "created", created)
	return nil
}

// create uses the notification stream's replica count. If another daemon created the bucket
// first, open that bucket. The bucket has no TTL; purgeMarkers removes old delete markers.
func (b *taskBucket) create(ctx context.Context) (jetstream.KeyValue, bool, error) {
	notifications, err := b.stream(ctx, intake.NotificationStream)
	if err != nil {
		return nil, false, fmt.Errorf("read the replica count of %s, which the bucket is created at: %w", intake.NotificationStream, err)
	}
	bounded, cancel := context.WithTimeout(ctx, taskBucketCallTimeout)
	defer cancel()
	kv, err := b.js.CreateKeyValue(bounded, jetstream.KeyValueConfig{
		Bucket:   legiontasks.Bucket,
		History:  1,
		Storage:  jetstream.FileStorage,
		Replicas: notifications.CachedInfo().Config.Replicas,
	})
	if errors.Is(err, jetstream.ErrBucketExists) {
		kv, err = b.lookUp(ctx)
		return kv, false, err
	}
	return kv, err == nil, err
}

func (b *taskBucket) lookUp(ctx context.Context) (jetstream.KeyValue, error) {
	bounded, cancel := context.WithTimeout(ctx, taskBucketCallTimeout)
	defer cancel()
	return b.js.KeyValue(bounded, legiontasks.Bucket)
}

func (b *taskBucket) stream(ctx context.Context, name string) (jetstream.Stream, error) {
	bounded, cancel := context.WithTimeout(ctx, taskBucketCallTimeout)
	defer cancel()
	return b.js.Stream(bounded, name)
}

// refused names the missing grant, where the server reported one, and carries the NATS error so
// the boot does not mistake the missing grant for an unreachable server.
func (b *taskBucket) refused(step string, err error) error {
	err = fmt.Errorf("%s the task bucket %s: %w", step, legiontasks.Bucket, err)
	last := b.conn.LastError()
	operation, subject, denied := natsauth.RefusedPermission(last)
	if !denied {
		return err
	}
	why := fmt.Sprintf("NATS refused the daemon's user (%s) the %s of %q, which the grant of a Legion daemon holds (natsgrant.Daemon)",
		b.nats.user, operation, subject)
	if b.nats.paneUser {
		why += "; " + paneSeedRefusal
	}
	return fmt.Errorf("%w: %s (%w)", err, why, last)
}

const paneSeedRefusal = "the daemon connects as the pane seed's user (" + natsauth.SeedFileVariable +
	"), the session user every pane shares, which holds no grant on the task bucket: give the daemon a user of its own (" +
	natsauth.DaemonSeedFileKey + ")"

func (b *taskBucket) handle() (jetstream.KeyValue, string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.kv, b.epoch
}

func (b *taskBucket) owns(token claim.Token) error {
	if !legiontasks.OwnedBy(string(token), b.project) {
		return fmt.Errorf("the task bucket's key %s is not a key of project %s", token, b.project)
	}
	return nil
}

func (b *taskBucket) Write(ctx context.Context, token claim.Token, number uint64) (string, uint64, error) {
	if err := b.owns(token); err != nil {
		return "", 0, err
	}
	data, err := legiontasks.Value{Task: number}.Encode()
	if err != nil {
		return "", 0, err
	}
	kv, epoch := b.handle()
	revision, err := kv.Put(ctx, string(token), data)
	if err != nil {
		b.checkSoon()
		return "", 0, fmt.Errorf("write the task value of %s: %w", token, err)
	}
	return epoch, revision, nil
}

func (b *taskBucket) Delete(ctx context.Context, token claim.Token) error {
	if err := b.owns(token); err != nil {
		return err
	}
	kv, _ := b.handle()
	if err := kv.Delete(ctx, string(token)); err != nil {
		b.checkSoon()
		return fmt.Errorf("delete the task value of %s: %w", token, err)
	}
	return nil
}

// Read gets the latest value of the key, never a revision requested by the caller.
func (b *taskBucket) Read(ctx context.Context, token claim.Token) (supervise.TaskValue, bool, error) {
	kv, epoch := b.handle()
	entry, err := kv.Get(ctx, string(token))
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return supervise.TaskValue{}, false, nil
	}
	if err != nil {
		return supervise.TaskValue{}, false, fmt.Errorf("read the task value of %s: %w", token, err)
	}
	value, err := legiontasks.Decode(entry.Value())
	if err != nil {
		return supervise.TaskValue{}, false, err
	}
	return supervise.TaskValue{Number: value.Task, Epoch: epoch, Revision: entry.Revision()}, true, nil
}

// A failed write or delete may mean the bucket is gone. Ask the watch to check now.
func (b *taskBucket) checkSoon() {
	select {
	case b.recheck <- struct{}{}:
	default:
	}
}

var errTaskBucketMoved = errors.New("the task bucket is gone or was created again")

// The first complete replay is the boot read. If the watch ends before completing that replay,
// leave that role to the next watch. After the boot read, full reads repair the delivered copy.
func (b *taskBucket) watch(ctx context.Context, sup *supervisor, every, markerLife time.Duration) {
	cause := supervise.TaskValueBoot
	for {
		handed, err := b.watchOnce(ctx, sup, cause, every, markerLife)
		if ctx.Err() != nil {
			return
		}
		if handed {
			cause = supervise.TaskValueRepair
		}
		b.log.Warn("legion daemon watches the task bucket again", "bucket", legiontasks.Bucket, "reason", err)
		if !errors.Is(err, errTaskBucketMoved) && backoff.Sleep(ctx, every) != nil {
			return
		}
		for {
			err := b.ensure(ctx)
			if err == nil {
				break
			}
			b.log.Error("legion daemon could not open the task bucket again; trying again", "bucket", legiontasks.Bucket,
				"after", every.String(), "error", err)
			if backoff.Sleep(ctx, every) != nil {
				return
			}
		}
	}
}

// watchOnce first posts one read for every supervised claim, then posts changes. An absent key
// is read at the last revision before the watch began, so a concurrent write after that revision
// is not taken for a lost value. Unknown keys of this project are logged, not changed.
func (b *taskBucket) watchOnce(ctx context.Context, sup *supervisor, cause string, every, markerLife time.Duration) (bool, error) {
	kv, epoch := b.handle()
	stream, err := b.stream(ctx, legiontasks.Stream)
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		return false, errTaskBucketMoved
	}
	if err != nil {
		return false, fmt.Errorf("read the task bucket's stream: %w", err)
	}
	if legiontasks.Epoch(stream.CachedInfo().Created) != epoch {
		return false, errTaskBucketMoved
	}
	last := stream.CachedInfo().State.LastSeq
	watching, stop := context.WithCancel(ctx)
	defer stop()
	watcher, err := kv.WatchAll(watching)
	if err != nil {
		return false, fmt.Errorf("watch the task bucket: %w", err)
	}
	defer func() { _ = watcher.Stop() }()
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	strays := map[claim.Token]bool{}
	markers := map[claim.Token]jetstream.KeyValueEntry{}
	held := map[claim.Token]jetstream.KeyValueEntry{}
	for replayed := false; !replayed; {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case entry, ok := <-watcher.Updates():
			switch {
			case !ok:
				return false, errors.New("the task bucket's watch ended")
			case entry == nil:
				replayed = true
			case legiontasks.OwnedBy(entry.Key(), b.project):
				held[claim.Token(entry.Key())] = entry
				marked(markers, entry)
			}
		case <-ticker.C:
			if err := b.moved(ctx, epoch); err != nil {
				return false, err
			}
		case <-b.recheck:
			if err := b.moved(ctx, epoch); err != nil {
				return false, err
			}
		}
	}
	machines := sup.supervised()
	for _, m := range machines {
		token := m.Published().Token
		read := supervise.TaskValueRead{Claim: token, Value: supervise.TaskValue{Epoch: epoch, Revision: last}, Cause: cause}
		if entry, ok := held[token]; ok {
			read = taskValueRead(entry, epoch, cause)
			delete(held, token)
		}
		sup.post(token, read)
	}
	for token := range held {
		b.stray(strays, token)
	}
	b.log.Info("legion daemon read the task bucket whole", "bucket", legiontasks.Bucket, "epoch", epoch,
		"claims", len(machines), "cause", cause)
	for {
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case entry, ok := <-watcher.Updates():
			if !ok {
				return true, errors.New("the task bucket's watch ended")
			}
			if entry == nil || !legiontasks.OwnedBy(entry.Key(), b.project) {
				continue
			}
			marked(markers, entry)
			token := claim.Token(entry.Key())
			if _, supervised := sup.Machine(token); !supervised {
				b.stray(strays, token)
				continue
			}
			sup.post(token, taskValueRead(entry, epoch, supervise.TaskValueRepair))
		case <-ticker.C:
			if err := b.moved(ctx, epoch); err != nil {
				return true, err
			}
			b.purgeMarkers(ctx, markers, markerLife)
		case <-b.recheck:
			if err := b.moved(ctx, epoch); err != nil {
				return true, err
			}
		}
	}
}

func marked(markers map[claim.Token]jetstream.KeyValueEntry, entry jetstream.KeyValueEntry) {
	token := claim.Token(entry.Key())
	if entry.Operation() == jetstream.KeyValuePut {
		delete(markers, token)
		return
	}
	markers[token] = entry
}

// Purge one key at a time, up through its marker's revision, so a newer write is kept.
// A purge sends no update to a watch; the Envoy listener forgets the marker at its next full read.
func (b *taskBucket) purgeMarkers(ctx context.Context, markers map[claim.Token]jetstream.KeyValueEntry, life time.Duration) {
	oldest := time.Now().Add(-life)
	var stream jetstream.Stream
	for token, marker := range markers {
		if !marker.Created().Before(oldest) {
			continue
		}
		if stream == nil {
			read, err := b.stream(ctx, legiontasks.Stream)
			if err != nil {
				if ctx.Err() == nil {
					b.log.Warn("legion daemon could not read the task bucket's stream to purge its delete markers; purging them at the next check",
						"bucket", legiontasks.Bucket, "error", err)
				}
				return
			}
			stream = read
		}
		bounded, cancel := context.WithTimeout(ctx, taskBucketCallTimeout)
		err := stream.Purge(bounded, jetstream.WithPurgeSubject(keySubject(token)), jetstream.WithPurgeSequence(marker.Revision()+1))
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				b.log.Warn("legion daemon could not purge a delete marker of the task bucket; purging it at the next check",
					"bucket", legiontasks.Bucket, "key", token, "error", err)
			}
			continue
		}
		delete(markers, token)
		b.log.Debug("legion daemon purged a delete marker of the task bucket", "bucket", legiontasks.Bucket,
			"key", token, "revision", marker.Revision(), "older_than", life.String())
	}
}

func keySubject(token claim.Token) string {
	return "$KV." + legiontasks.Bucket + "." + string(token)
}

func (b *taskBucket) stray(logged map[claim.Token]bool, token claim.Token) {
	if logged[token] {
		return
	}
	logged[token] = true
	b.log.Warn("legion daemon leaves a task value of its project that no claim of its own holds", "bucket", legiontasks.Bucket, "key", token)
}

func (b *taskBucket) moved(ctx context.Context, epoch string) error {
	stream, err := b.stream(ctx, legiontasks.Stream)
	switch {
	case errors.Is(err, jetstream.ErrStreamNotFound):
		b.log.Warn("legion daemon found the task bucket gone; it creates it again and writes every owed value", "bucket", legiontasks.Bucket)
		return errTaskBucketMoved
	case err != nil:
		if ctx.Err() == nil {
			b.log.Warn("legion daemon could not read the task bucket's stream; reading it again at the next check", "bucket", legiontasks.Bucket, "error", err)
		}
		return nil
	case legiontasks.Epoch(stream.CachedInfo().Created) != epoch:
		b.log.Warn("legion daemon found the task bucket created again; it writes every owed value into it", "bucket", legiontasks.Bucket,
			"epoch", legiontasks.Epoch(stream.CachedInfo().Created), "was", epoch)
		return errTaskBucketMoved
	}
	return nil
}

func taskValueRead(entry jetstream.KeyValueEntry, epoch, cause string) supervise.TaskValueRead {
	read := supervise.TaskValueRead{Claim: claim.Token(entry.Key()), Cause: cause,
		Value: supervise.TaskValue{Epoch: epoch, Revision: entry.Revision()}}
	if entry.Operation() == jetstream.KeyValuePut {
		read.Held = true
		if value, err := legiontasks.Decode(entry.Value()); err == nil {
			read.Value.Number = value.Task
		}
	}
	return read
}
