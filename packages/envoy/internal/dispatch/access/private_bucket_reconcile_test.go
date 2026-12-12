package access

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/privatebucket"
)

// reconcileEvery is the period of the rows' reconcile (ReconcilePrivateBucketEvery): short, so a
// row waits for a few runs in a fraction of a second.
const reconcileEvery = 100 * time.Millisecond

// countedPool is a bucket's system pool that counts each transaction it begins. A run of the
// reconcile begins one, and nothing else begins one on the pool of a row's own bucket.
type countedPool struct {
	pool   Beginner
	begins atomic.Int64
}

func (p *countedPool) Begin(ctx context.Context) (pgx.Tx, error) {
	p.begins.Add(1)
	return p.pool.Begin(ctx)
}

// awaitRunsAfter waits until p has begun n transactions past the count it held at from. The
// reconcile's runs follow each other, so every run begun before the last of them has ended.
func (p *countedPool) awaitRunsAfter(t *testing.T, from, n int64) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%d runs of the reconcile past run %d", n, from), func() bool { return p.begins.Load() >= from+n })
}

// countedBucket is a bucket written through the client connect answers, whose reconcile runs the
// row counts.
func (r *bucketRig) countedBucket(connect func(context.Context) (BusClient, error)) (*Bucket, *countedPool) {
	pool := &countedPool{pool: r.database.Pool}
	return NewBucket(connect, 1, pool), pool
}

// runReconcile runs ReconcilePrivateBucketEvery on bucket every reconcileEvery until the row ends.
func runReconcile(t *testing.T, bucket *Bucket) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ReconcilePrivateBucketEvery(ctx, bucket, reconcileEvery)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// lastRevision is the last sequence of the bucket's stream: each write of the bucket moves it.
func (h *bucketHub) lastRevision(t *testing.T) uint64 {
	t.Helper()
	info, err := h.observer.JS().StreamInfo("KV_" + privatebucket.Bucket)
	if err != nil {
		t.Fatalf("read the bucket's stream as the observer: %v", err)
	}
	return info.State.LastSeq
}

// requireEmpty fails unless the hub holds the bucket and the bucket holds no key but the key list,
// which names none: the bucket of a Dispatch that holds no key there.
func (r *bucketRig) requireEmpty(what string) {
	r.t.Helper()
	kv, ok := r.hub.kv(r.t)
	if !ok {
		r.t.Fatalf("%s: the hub holds no bucket, want an empty one", what)
	}
	keys, err := kv.Keys()
	if err != nil && !errors.Is(err, natsgo.ErrNoKeysFound) {
		r.t.Fatalf("%s: list the bucket's keys as the observer: %v", what, err)
	}
	if len(keys) != 1 || keys[0] != privatebucket.KeyListKey {
		r.t.Fatalf("%s: the bucket holds keys %v, want the key list alone", what, keys)
	}
	r.requireValue(what, privatebucket.KeyListKey, wantList(r.t))
}

// wantList is the value of the key list naming keys, as Dispatch's one encoder writes it.
func wantList(t *testing.T, keys ...string) []byte {
	t.Helper()
	return wantValue(t, privatebucket.NewKeyList(keys))
}

// purge purges the bucket's stream as the observer, as an operator's purge does, leaving no delete
// or purge marker: of every key, or of keys alone.
func (h *bucketHub) purge(t *testing.T, keys ...string) {
	t.Helper()
	stream := "KV_" + privatebucket.Bucket
	if len(keys) == 0 {
		if err := h.observer.JS().PurgeStream(stream); err != nil {
			t.Fatalf("purge the bucket's stream as the observer: %v", err)
		}
		return
	}
	for _, key := range keys {
		if err := h.observer.JS().PurgeStream(stream, &natsgo.StreamPurgeRequest{Subject: testnats.KVSubject(privatebucket.Bucket, key)}); err != nil {
			t.Fatalf("purge key %s of the bucket's stream as the observer: %v", key, err)
		}
	}
}

// onlyPRIVPrivate leaves PRIV the one closing or private project and nobody limited: OTHER is
// public and every person a full member, as an SQL statement sets them, writing no bucket.
func (r *bucketRig) onlyPRIVPrivate() {
	r.t.Helper()
	r.exec(`update projects set visibility = 'public' where key = 'OTHER'; update people set member_kind = 'full'`)
}

// nothingPrivate leaves no project closing or private and nobody limited: every project public
// and not closing and every person a full member, as an SQL statement sets them, writing no bucket.
func (r *bucketRig) nothingPrivate() {
	r.t.Helper()
	r.exec(`update projects set visibility = 'public', closing_since = null; update people set member_kind = 'full'`)
}

// makePRIVPublic is the owner's switch of PRIV to public, an access write that deletes PRIV's key
// once it commits.
func (r *bucketRig) makePRIVPublic(what string) {
	r.t.Helper()
	if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
		_, _, err := SetVisibility(r.ctx, tx, w, r.broker, "PRIV", model.ProjectPublic, r.by)
		return err
	}); err != nil {
		r.t.Fatalf("switch PRIV to public %s: %v", what, err)
	}
}

// logged is how many of the records lines kept are at level and begin with prefix.
func logged(lines *logtest.Recorder, level slog.Level, prefix string) int {
	n := 0
	for _, record := range lines.Records() {
		if record.Level == level && strings.HasPrefix(record.Message, prefix) {
			n++
		}
	}
	return n
}

// TestDispatchRecreatesALostBucket: Dispatch makes the bucket envoy_private_projects equal to its
// tables at its start and then every period (ReconcilePrivateBucketEvery), so a bucket the hub lost
// is back, with every key the tables hold, once the first run that began after the loss has ended,
// and a run on a bucket that equals the tables writes nothing; a Dispatch process that has seen the
// bucket creates it again, with the empty key list alone, when the access write that deletes the
// last key, or its reconcile, finds it missing. One that has never seen it creates nothing.
// A run of failures of the reconcile is logged once, and its end once.
func TestDispatchRecreatesALostBucket(t *testing.T) {
	hub := startBucketHub(t)
	priv := wantProject(t, "PRIV", []string{"C0PRIV0001"}, carol, dave, olga)
	other := wantProject(t, "OTHER", nil, bob, olga)
	limited := wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}})

	t.Run("recreated_within_one_period", func(t *testing.T) {
		r := hub.rig(t)
		bucket, pool := r.countedBucket(func(context.Context) (BusClient, error) { return privatebucket.NewClient(hub.writer), nil })
		runReconcile(t, bucket)
		pool.awaitRunsAfter(t, 0, 2)
		r.requireValue("after the start's run", "PRIV", priv)

		written, begun := hub.lastRevision(t), pool.begins.Load()
		pool.awaitRunsAfter(t, begun, 3)
		if again := hub.lastRevision(t); again != written {
			t.Fatalf("runs on a bucket that equals the tables moved its stream from sequence %d to %d, want no write", written, again)
		}

		r.hub.drop(t)
		pool.awaitRunsAfter(t, pool.begins.Load(), 2)
		r.requireValue("once the first run begun after the bucket's loss has ended", "PRIV", priv)
		r.requireValue("once the first run begun after the bucket's loss has ended", "OTHER", other)
		r.requireValue("once the first run begun after the bucket's loss has ended", privatebucket.LimitedMembersKey, limited)
	})

	t.Run("lost_then_public_creates_empty", func(t *testing.T) {
		r := hub.rig(t)
		r.onlyPRIVPrivate()
		r.reconcile()
		r.requireValue("after the start's reconcile", "PRIV", priv)
		r.hub.drop(t)
		r.makePRIVPublic("with the bucket lost")
		r.requireEmpty("after PRIV's switch to public with the bucket lost")
		r.reconcile()
		r.requireEmpty("after the reconcile")
	})

	t.Run("never_seen_creates_nothing", func(t *testing.T) {
		r := hub.rig(t)
		r.onlyPRIVPrivate()
		r.makePRIVPublic("on a hub that has never held the bucket")
		if r.hub.exists(t) {
			t.Fatal("the switch of PRIV to public, by a process that has never seen the bucket, created it")
		}
		r.reconcile()
		if r.hub.exists(t) {
			t.Fatal("the reconcile with nothing closing, private or limited, by a process that has never seen the bucket, created it")
		}
	})

	t.Run("failures_logged_once", func(t *testing.T) {
		r := hub.rig(t)
		lines := &logtest.Recorder{}
		logtest.SetDefault(t, lines)
		var refused atomic.Bool
		refused.Store(true)
		bucket, pool := r.countedBucket(func(context.Context) (BusClient, error) {
			if refused.Load() {
				return privatebucket.NewClient(hub.refused), nil
			}
			return privatebucket.NewClient(hub.writer), nil
		})
		const failed, succeeded = "dispatch: reconcile the bucket", "dispatch: the reconcile made the bucket"
		runReconcile(t, bucket)
		pool.awaitRunsAfter(t, 0, 4)
		if errs, infos := logged(lines, slog.LevelError, failed), logged(lines, slog.LevelInfo, succeeded); errs != 1 || infos != 0 {
			t.Fatalf("three runs the hub refused logged %d ERROR and %d INFO lines, want one ERROR", errs, infos)
		}

		refused.Store(false)
		pool.awaitRunsAfter(t, pool.begins.Load(), 3)
		r.requireValue("once the hub takes the reconcile", "PRIV", priv)
		if errs, infos := logged(lines, slog.LevelError, failed), logged(lines, slog.LevelInfo, succeeded); errs != 1 || infos != 1 {
			t.Fatalf("after runs the hub took, the reconcile has logged %d ERROR and %d INFO lines, want one of each", errs, infos)
		}
	})
}

// TestDispatchWritesTheKeyListAtEveryWriteAndReconcile: Dispatch writes the bucket's key list
// (privatebucket.KeyList), which names every key it holds there, under the bucket's lock and from
// the tables, so a listener reads a purge of the bucket's stream, which leaves no delete marker, as
// unknown and never as a project made public:
//
//   - pristine_then_first_private_project: reconciles of a deployment with nothing closing,
//     private or limited, by a process that has never seen the bucket, create no bucket; the first
//     project made private creates it, the key list naming its key written before the key;
//   - every_access_change: each access write that reaches the bucket writes the list before its
//     commit, naming each key of the committed tables and each key the write adds, and still the
//     key it takes out; once it commits the list is the committed tables'; a write that does not
//     commit is settled to the committed tables' list. Each write meets a bucket whose list was
//     deleted first, so a write that writes no list leaves none;
//   - empty_held_set: with nothing closing, private or limited, the reconcile of a bucket that
//     exists leaves the empty list in it, and no other key;
//   - reconcile_restores_a_purge: every key and the list are back once the first run of the
//     reconcile begun after a purge of the bucket's stream has ended, within one period, and so is
//     the list after a purge of its own subject;
//   - removal_waits_for_the_commit: with PRIV's key lost to a purge of its subject, a switch of PRIV
//     to public that waits for its commit leaves the list naming PRIV; rolled back, the list is the
//     committed tables', still naming PRIV, and PRIV's key is back only once a reconcile writes it;
//     committed, the list leaves PRIV out.
//
// What a listener answers in each of these is TestAPurgedPrivateProjectsBucketAnswersUnknownNeverPublic's
// (cmd/listener), which drives the same writes through Dispatch's test store. The negative
// controls: a write or a reconcile that writes no list, one that drops the key a write takes out
// from the list before the commit, and a reconcile that creates the bucket while nothing is held
// each fail a row.
func TestDispatchWritesTheKeyListAtEveryWriteAndReconcile(t *testing.T) {
	hub := startBucketHub(t)
	committed := []string{"OTHER", "PRIV", privatebucket.LimitedMembersKey}
	priv := wantProject(t, "PRIV", []string{"C0PRIV0001"}, carol, dave, olga)
	other := wantProject(t, "OTHER", nil, bob, olga)
	limited := wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}})
	byOlga := `'{"kind":"user","id":"olga@example.com"}'`

	t.Run("pristine_then_first_private_project", func(t *testing.T) {
		r := hub.rig(t)
		r.nothingPrivate()
		for range 3 {
			r.reconcile()
		}
		if r.hub.exists(t) {
			t.Fatal("reconciles with nothing closing, private or limited, by a process that has never seen the bucket, created it")
		}
		if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			if _, _, err := SetVisibility(r.ctx, tx, w, r.broker, "PUB", model.ProjectPrivate, r.by); err != nil {
				return err
			}
			r.requireValue("while the first private project's switch is open", privatebucket.KeyListKey, wantList(t, "PUB"))
			return nil
		}); err != nil {
			t.Fatalf("make PUB private: %v", err)
		}
		since := r.privateSince(r.database.Pool, "PUB")
		if since == nil {
			t.Fatal("PUB has no private_since once it is private")
		}
		r.requireValue("after the first private project's commit", privatebucket.KeyListKey, wantList(t, "PUB"))
		r.requireValue("after the first private project's commit", "PUB", wantProjectSince(t, "PUB", *since, nil, olga))
		kv, ok := r.hub.kv(t)
		if !ok {
			t.Fatal("no bucket after the first private project's commit")
		}
		list, err := kv.Get(privatebucket.KeyListKey)
		if err != nil {
			t.Fatalf("read the key list: %v", err)
		}
		key, err := kv.Get("PUB")
		if err != nil {
			t.Fatalf("read PUB's key: %v", err)
		}
		if list.Revision() >= key.Revision() {
			t.Fatalf("the key list is at revision %d and PUB's key at %d: the list naming PUB was not written before the key", list.Revision(), key.Revision())
		}
	})

	t.Run("every_access_change", func(t *testing.T) {
		for _, row := range []struct {
			name  string
			setup string
			write func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error
			// before is the committed tables' list before the write, during the list while its
			// transaction is open, after the list once it has committed.
			before, during, after []string
		}{
			{
				name:  "start_closing",
				setup: `insert into projects (key, name, default_assignee) values ('CLOSE', 'Close', 'olga@example.com');`,
				write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
					_, _, err := StartClosing(r.ctx, tx, w, r.broker, "CLOSE", r.by)
					return err
				},
				before: committed, during: append([]string{"CLOSE"}, committed...), after: append([]string{"CLOSE"}, committed...),
			},
			{
				name: "set_visibility_private",
				write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
					_, _, err := SetVisibility(r.ctx, tx, w, r.broker, "PUB", model.ProjectPrivate, r.by)
					return err
				},
				before: committed, during: append([]string{"PUB"}, committed...), after: append([]string{"PUB"}, committed...),
			},
			{
				name: "set_visibility_public",
				write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
					_, _, err := SetVisibility(r.ctx, tx, w, r.broker, "PRIV", model.ProjectPublic, r.by)
					return err
				},
				before: committed, during: committed, after: []string{"OTHER", privatebucket.LimitedMembersKey},
			},
			{
				name: "set_owner",
				write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
					_, _, err := SetOwner(r.ctx, tx, w, r.broker, "PRIV", carol, r.by)
					return err
				},
				before: committed, during: committed, after: committed,
			},
			{
				name: "give_ownerless",
				setup: `alter table projects disable trigger projects_owner_from_default;
					insert into projects (key, name, default_assignee, visibility) values ('NOOWN', 'No owner', 'gone@example.com', 'private');
					alter table projects enable trigger projects_owner_from_default;
					insert into project_access (project_key, principal_kind, principal, added_by) values ('NOOWN', 'person', 'carol@example.com', ` + byOlga + `);`,
				write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
					return GiveOwnerless(r.ctx, tx, w, r.broker, "NOOWN", olga, model.Actor{Kind: "system", ID: "DISPATCH_PROJECT_OWNER_FALLBACK"})
				},
				before: append([]string{"NOOWN"}, committed...), during: append([]string{"NOOWN"}, committed...), after: append([]string{"NOOWN"}, committed...),
			},
			{
				name: "add_principal",
				write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
					_, _, err := AddPrincipal(r.ctx, tx, w, r.broker, "PRIV", PrincipalPerson, erin, r.by)
					return err
				},
				before: committed, during: committed, after: committed,
			},
			{
				name: "remove_principal",
				write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
					_, _, err := RemovePrincipal(r.ctx, tx, w, r.broker, "PRIV", PrincipalPerson, carol, r.by)
					return err
				},
				before: committed, during: committed, after: committed,
			},
			{
				name: "put_group",
				write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
					_, _, err := PutGroup(r.ctx, tx, w, r.broker, "crew", olga, []string{dave, erin}, r.by)
					return err
				},
				before: committed, during: committed, after: committed,
			},
			{
				name: "delete_group",
				write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
					_, err := DeleteGroup(r.ctx, tx, w, r.broker, "crew", r.by)
					return err
				},
				before: committed, during: committed, after: committed,
			},
			{
				name: "set_slack_channels",
				write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
					_, _, err := SetSlackChannels(r.ctx, tx, w, r.broker, "PRIV", []string{"C0PRIV0002"}, r.by, nil)
					return err
				},
				before: committed, during: committed, after: committed,
			},
			{
				name: "set_member_kind",
				write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
					_, _, err := SetMemberKind(r.ctx, tx, w, erin, model.MemberRestricted)
					return err
				},
				before: committed, during: committed, after: committed,
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				r := hub.rig(t)
				if row.setup != "" {
					r.exec(row.setup)
					pinPrivateSince(t, r.database.Pool)
				}
				r.reconcile()
				r.requireValue("after the start's reconcile", privatebucket.KeyListKey, wantList(t, row.before...))
				write := func(what string, end error) error {
					// Deleted first, so only the write itself can put a list back before its end.
					r.hub.deleteKey(t, privatebucket.KeyListKey)
					return r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
						if err := row.write(r, tx, w); err != nil {
							return err
						}
						r.requireValue("while the "+what+" write's transaction is open", privatebucket.KeyListKey, wantList(t, row.during...))
						return end
					})
				}
				if err := write("rolled-back", errRolledBack); !errors.Is(err, errRolledBack) {
					t.Fatalf("the rolled-back write = %v, want the test's rollback", err)
				}
				r.requireValue("after the rolled-back write's settle", privatebucket.KeyListKey, wantList(t, row.before...))
				if err := write("committed", nil); err != nil {
					t.Fatalf("the write: %v", err)
				}
				r.requireValue("after the write's commit", privatebucket.KeyListKey, wantList(t, row.after...))
			})
		}
	})

	t.Run("empty_held_set", func(t *testing.T) {
		r := hub.rig(t)
		r.reconcile()
		r.requireValue("after the start's reconcile", privatebucket.KeyListKey, wantList(t, committed...))
		r.nothingPrivate()
		r.reconcile()
		r.requireEmpty("after the reconcile with nothing closing, private or limited")
	})

	t.Run("reconcile_restores_a_purge", func(t *testing.T) {
		r := hub.rig(t)
		bucket, pool := r.countedBucket(func(context.Context) (BusClient, error) { return privatebucket.NewClient(hub.writer), nil })
		want := map[string][]byte{privatebucket.KeyListKey: wantList(t, committed...), "PRIV": priv, "OTHER": other, privatebucket.LimitedMembersKey: limited}
		requireAll := func(what string) {
			t.Helper()
			for _, key := range []string{privatebucket.KeyListKey, "OTHER", "PRIV", privatebucket.LimitedMembersKey} {
				r.requireValue(what, key, want[key])
			}
		}
		runReconcile(t, bucket)
		pool.awaitRunsAfter(t, 0, 2)
		requireAll("after the start's run")

		r.hub.purge(t)
		pool.awaitRunsAfter(t, pool.begins.Load(), 2)
		requireAll("once the first run begun after the purge of the bucket's stream has ended")

		r.hub.purge(t, privatebucket.KeyListKey)
		pool.awaitRunsAfter(t, pool.begins.Load(), 2)
		requireAll("once the first run begun after the purge of the key list's subject has ended")
	})

	t.Run("removal_waits_for_the_commit", func(t *testing.T) {
		r := hub.rig(t)
		r.reconcile()
		r.hub.purge(t, "PRIV")
		r.requireValue("after the purge of PRIV's subject", "PRIV", nil)
		r.requireValue("after the purge of PRIV's subject", privatebucket.KeyListKey, wantList(t, committed...))
		switchPublic := func(what string, end error) error {
			return r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
				if _, _, err := SetVisibility(r.ctx, tx, w, r.broker, "PRIV", model.ProjectPublic, r.by); err != nil {
					return err
				}
				r.requireValue("while the "+what+" switch of PRIV to public waits for its commit", privatebucket.KeyListKey, wantList(t, committed...))
				r.requireValue("while the "+what+" switch of PRIV to public waits for its commit", "PRIV", nil)
				return end
			})
		}
		if err := switchPublic("rolled-back", errRolledBack); !errors.Is(err, errRolledBack) {
			t.Fatalf("the rolled-back switch = %v, want the test's rollback", err)
		}
		r.requireValue("after the rollback", privatebucket.KeyListKey, wantList(t, committed...))
		r.requireValue("after the rollback, before a reconcile", "PRIV", nil)
		r.reconcile()
		r.requireValue("after the reconcile that follows the rollback", "PRIV", priv)

		r.hub.purge(t, "PRIV")
		if err := switchPublic("committed", nil); err != nil {
			t.Fatalf("the switch of PRIV to public: %v", err)
		}
		r.requireValue("after the commit", privatebucket.KeyListKey, wantList(t, "OTHER", privatebucket.LimitedMembersKey))
		r.requireValue("after the commit", "PRIV", nil)
	})
}

// TestAReconcileReadsAMissingOrRefusedBucketAsHoldingNoKey: a reconcile's failure to read the
// bucket that says the bucket does not exist, in the words of either nats.go API, bare or wrapped
// as a read of the bucket wraps it, and the hub's refusal of the bucket, read as a bucket holding no
// key (absentOrRefused), so a reconcile with nothing closing, private or limited has nothing to do.
// Controls: a bus that is not connected, and a call nothing answered, are failures.
func TestAReconcileReadsAMissingOrRefusedBucketAsHoldingNoKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		err  error
		want bool
	}{
		{natsgo.ErrBucketNotFound, true},
		{jetstream.ErrBucketNotFound, true},
		{natsgo.ErrStreamNotFound, true},
		{jetstream.ErrStreamNotFound, true},
		{fmt.Errorf("%w: read its keys: %w", ErrBucketUnavailable, jetstream.ErrStreamNotFound), true},
		{fmt.Errorf("%w: %w", ErrBucketUnavailable, privatebucket.ErrSeedClient), true},
		{fmt.Errorf("%w: NATS is not connected", ErrBucketUnavailable), false},
		{fmt.Errorf("%w: read its keys: %w", ErrBucketUnavailable, natsgo.ErrNoResponders), false},
	} {
		if got := absentOrRefused(row.err); got != row.want {
			t.Errorf("absentOrRefused(%v) = %t, want %t", row.err, got, row.want)
		}
	}
}
