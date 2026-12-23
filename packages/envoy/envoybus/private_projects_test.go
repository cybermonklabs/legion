//go:build unix

package envoybus_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// privateProjectsHub is a server on which the user seed signs for holds what the auth service
// answers Dispatch with (natsgrant.Dispatch with natsgrant.PrivateProjectsWrite), or Dispatch's
// static grant alone where write is false, beside the test's own administrator.
type privateProjectsHub struct {
	server *testnats.Granted
	seed   string
	public string
	admin  nats.JetStreamContext
}

func startPrivateProjectsHub(t *testing.T, write bool) privateProjectsHub {
	t.Helper()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: dispatchGrant(write)})
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err, "the notification stream a bus client reads at connect")
	if write {
		require.NoError(t, bustest.ProvisionPrivateProjects(js, 1))
	}
	return privateProjectsHub{server: server, seed: seed, public: public, admin: js}
}

// dispatchGrant is Dispatch's static grant, with the private-projects bucket's writes after it
// where write is true, in the shape testnats.StartGranted takes.
func dispatchGrant(write bool) testnats.Grant {
	grant := natsgrant.Dispatch("example-dispatch")
	if write {
		grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsWrite()...)
	}
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

// environment names the hub's user's seed and nothing else.
func (h privateProjectsHub) environment(name string) (string, bool) {
	if name == bus.NkeySeedEnvVar {
		return h.seed, true
	}
	return "", false
}

// writer is a connected envoybus.PrivateProjects of the hub, closed when t ends. It hands the
// hub's user's seed as its credential beside an environment that names none, so its connect is
// admitted only through the handed credential.
func (h privateProjectsHub) writer(t *testing.T, name string) *envoybus.PrivateProjects {
	t.Helper()
	writer, err := envoybus.ConnectPrivateProjects(name, []string{h.server.URL()}, func(string) (string, bool) { return "", false },
		natscred.Credential{Seed: h.seed, SeedVariable: natscred.NkeySeedEnvVar, SeedSet: true})
	require.NoError(t, err)
	t.Cleanup(writer.Close)
	testwait.Eventually(t, "the "+name+" writer's connection", writer.Connected)
	return writer
}

// keys are the project keys the bucket holds, sorted: every key but the writer's completion marker
// (bus.PrivateProjectsSyncedKey), which marked reads.
func (h privateProjectsHub) keys(t *testing.T) []string {
	t.Helper()
	kv, err := h.admin.KeyValue(bus.PrivateProjectsBucket)
	require.NoError(t, err)
	keys, err := kv.Keys()
	if errors.Is(err, nats.ErrNoKeysFound) {
		return []string{}
	}
	require.NoError(t, err)
	keys = slices.DeleteFunc(keys, func(key string) bool { return key == bus.PrivateProjectsSyncedKey })
	slices.Sort(keys)
	return keys
}

// marked is the revision of the bucket's completion marker (bus.PrivateProjectsSyncedKey), 0 where
// the bucket holds none.
func (h privateProjectsHub) marked(t *testing.T) uint64 {
	t.Helper()
	entry, err := h.bucket(t).Get(bus.PrivateProjectsSyncedKey)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0
	}
	require.NoError(t, err)
	return entry.Revision()
}

// privateAre answers keys.
func privateAre(keys ...string) func(context.Context) ([]string, error) {
	return func(context.Context) ([]string, error) { return keys, nil }
}

// syncReading runs one Sync of writer whose nth read of the private projects, counting from 1, is
// read(n), and answers what it did, its error and how many reads it made: one for a Sync that
// lists nothing, two for one that lists the bucket once, and one more for each list it makes again
// and for the read after its deletes.
func syncReading(t *testing.T, writer *envoybus.PrivateProjects, read func(n int) ([]string, error)) (envoybus.PrivateProjectsSync, int, error) {
	t.Helper()
	reads := 0
	synced, err := writer.Sync(testnats.Context(t), func(context.Context) ([]string, error) {
		reads++
		return read(reads)
	})
	return synced, reads, err
}

// always answers keys at every read.
func always(keys ...string) func(int) ([]string, error) {
	return func(int) ([]string, error) { return keys, nil }
}

// bucket is the hub's private-projects bucket, as the test's administrator opens it.
func (h privateProjectsHub) bucket(t *testing.T) nats.KeyValue {
	t.Helper()
	kv, err := h.admin.KeyValue(bus.PrivateProjectsBucket)
	require.NoError(t, err)
	return kv
}

// A writer must not create the bucket and must start writing once the provisioner makes it.
func TestAWriterWaitsForTheProvisionedBucket(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	require.NoError(t, hub.admin.DeleteKeyValue(bus.PrivateProjectsBucket))
	writer := hub.writer(t, "waiting-writer")
	_, err := writer.Sync(testnats.Context(t), privateAre("PRIV"))
	require.Error(t, err, "an absent bucket must not be created by Dispatch")
	_, err = hub.admin.StreamInfo("KV_envoy_private_projects")
	require.ErrorIs(t, err, nats.ErrStreamNotFound)

	var provisioned bool
	for _, store := range topology.Declared() {
		if store.Name() == "KV_envoy_private_projects" {
			config := store.Config()
			config.Replicas = 1
			_, err = hub.admin.AddStream(&config)
			require.NoError(t, err)
			provisioned = true
			break
		}
	}
	require.True(t, provisioned, "topology must declare the private-projects bucket")
	_, err = writer.Sync(testnats.Context(t), privateAre("PRIV"))
	require.NoError(t, err)
	require.Equal(t, []string{"PRIV"}, hub.keys(t))
	require.NotZero(t, hub.marked(t))
}

// A Sync that finds neither the private projects nor the bucket changed since the last Sync that
// listed reads the private projects once and lists nothing; a change of either, another client's
// write of the bucket among them, makes the next Sync list again and read them after its list; and
// a Sync after one that wrote lists once more and writes nothing.
func TestASyncListsOnlyWhatChanged(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	pass := func(want envoybus.PrivateProjectsSync, wantReads int, keys ...string) {
		t.Helper()
		synced, reads, err := syncReading(t, writer, always(keys...))
		require.NoError(t, err)
		require.Equal(t, want, synced, "the Sync of %v", keys)
		require.Equal(t, wantReads, reads, "the reads of the private projects by the Sync of %v", keys)
	}
	pass(envoybus.PrivateProjectsSync{Put: []string{"A"}}, 2, "A")
	pass(envoybus.PrivateProjectsSync{}, 2, "A")
	pass(envoybus.PrivateProjectsSync{}, 1, "A")
	pass(envoybus.PrivateProjectsSync{Put: []string{"B"}}, 2, "B", "A", "B")
	require.Equal(t, []string{"A", "B"}, hub.keys(t))
	pass(envoybus.PrivateProjectsSync{}, 2, "A", "B")
	_, err := hub.bucket(t).Put("STRAY", []byte("private"))
	require.NoError(t, err)
	pass(envoybus.PrivateProjectsSync{Deleted: []string{"STRAY"}}, 3, "A", "B")
	require.Equal(t, []string{"A", "B"}, hub.keys(t))
}

// A Sync marks the bucket complete (bus.PrivateProjectsSyncedKey) only after every key it put has
// landed: the marker of the first pass over a new bucket stands at a revision past every project
// key's, and a pass that changes nothing leaves it at that revision. A bucket holding the projects
// but no marker, as an unfinished pass may leave it, is marked by the next
// pass with no project written. The marker is never a project: a read of the private projects that
// names it, over a bucket that lacks it, writes no project key for it, so no project's write can
// put the marker before the pass is done. Control: a pass that deletes a project marks the bucket
// again.
func TestASyncMarksTheBucketCompleteAfterItsWrites(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	_, _, err := syncReading(t, writer, always("A", "B"))
	require.NoError(t, err)
	marker := hub.marked(t)
	require.NotZero(t, marker, "the first pass left the bucket with no completion marker")
	for _, key := range []string{"A", "B"} {
		entry, err := hub.bucket(t).Get(key)
		require.NoError(t, err)
		require.Less(t, entry.Revision(), marker, "the marker stands before %s's key", key)
	}
	synced, _, err := syncReading(t, writer, always("A", "B"))
	require.NoError(t, err)
	require.Equal(t, envoybus.PrivateProjectsSync{}, synced)
	require.Equal(t, marker, hub.marked(t), "a pass that changed nothing moved the marker")
	require.NoError(t, hub.bucket(t).Delete(bus.PrivateProjectsSyncedKey))
	synced, _, err = syncReading(t, writer, always("A", "B", bus.PrivateProjectsSyncedKey))
	require.NoError(t, err)
	require.Equal(t, envoybus.PrivateProjectsSync{}, synced, "a pass that read the marker as a project wrote it as one")
	require.NotZero(t, hub.marked(t), "the pass over a bucket with no marker did not mark it")
	require.Equal(t, []string{"A", "B"}, hub.keys(t))
	before := hub.marked(t)
	synced, _, err = syncReading(t, writer, always("A"))
	require.NoError(t, err)
	require.Equal(t, envoybus.PrivateProjectsSync{Deleted: []string{"B"}}, synced)
	require.Greater(t, hub.marked(t), before, "control: the pass that deleted B did not mark the bucket again")
}

// A subject purge can remove a key without advancing LastSeq or changing the stream's creation.
func (h privateProjectsHub) purgeSubject(t *testing.T, key string) {
	t.Helper()
	const stream = "KV_envoy_private_projects"
	before, err := h.admin.StreamInfo(stream)
	require.NoError(t, err)
	require.NoError(t, h.admin.PurgeStream(stream, &nats.StreamPurgeRequest{Subject: "$KV.envoy_private_projects." + key}))
	after, err := h.admin.StreamInfo(stream)
	require.NoError(t, err)
	require.True(t, before.Created.Equal(after.Created))
	require.Equal(t, before.State.LastSeq, after.State.LastSeq)
	require.Equal(t, uint64(2), before.State.Msgs)
	require.Equal(t, uint64(1), after.State.Msgs)
}

func TestASyncRestoresAPurgedCompletionMarker(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	_, _, err := syncReading(t, writer, always("PRIV"))
	require.NoError(t, err)
	_, _, err = syncReading(t, writer, always("PRIV"))
	require.NoError(t, err)
	require.NotZero(t, hub.marked(t))

	hub.purgeSubject(t, bus.PrivateProjectsSyncedKey)
	require.Zero(t, hub.marked(t), "the purge must remove the marker")
	synced, _, err := syncReading(t, writer, always("PRIV"))
	require.NoError(t, err)
	require.Equal(t, envoybus.PrivateProjectsSync{}, synced)
	require.NotZero(t, hub.marked(t), "the next Sync must restore the marker")
	require.Equal(t, []string{"PRIV"}, hub.keys(t))
}

func TestASyncPutsBackAKeyPurgedBetweenItsListAndRead(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	_, _, err := syncReading(t, writer, always("PRIV"))
	require.NoError(t, err)
	synced, reads, err := syncReading(t, writer, func(n int) ([]string, error) {
		if n == 1 {
			return nil, nil
		}
		if n == 2 {
			hub.purgeSubject(t, "PRIV")
		}
		return []string{"PRIV"}, nil
	})
	require.NoError(t, err)
	require.Equal(t, 3, reads, "the purge must make Sync list again")
	require.Equal(t, envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, synced)
	require.Equal(t, []string{"PRIV"}, hub.keys(t))
}

// A Sync decides by its read of the private projects after its list, not by its read before it: a
// first read that names no project and a second that names X keep X's key, and a first read that
// names X and Y and a second that names neither delete X's key and put none for Y.
func TestASyncUsesThePrivateSetReadAfterItsList(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	_, _, err := syncReading(t, writer, always("X"))
	require.NoError(t, err)
	synced, reads, err := syncReading(t, writer, func(n int) ([]string, error) {
		if n == 1 {
			return []string{}, nil
		}
		return []string{"X"}, nil
	})
	require.NoError(t, err)
	require.Equal(t, envoybus.PrivateProjectsSync{}, synced, "the Sync changed a key its read after the list names")
	require.Equal(t, []string{"X"}, hub.keys(t))
	require.Equal(t, 2, reads)
	synced, _, err = syncReading(t, writer, func(n int) ([]string, error) {
		if n == 1 {
			return []string{"X", "Y"}, nil
		}
		return []string{}, nil
	})
	require.NoError(t, err)
	require.Equal(t, envoybus.PrivateProjectsSync{Deleted: []string{"X"}}, synced)
	require.Equal(t, []string{}, hub.keys(t))
}

// A Sync whose first or whose second read of the private projects fails answers that error and
// changes no key, though the bucket holds one that is no longer private and lacks one that now is;
// the next Sync whose reads answer puts and deletes both.
func TestASyncWhoseReadOfThePrivateProjectsFailsChangesNoKey(t *testing.T) {
	t.Parallel()
	for _, failing := range []int{1, 2} {
		t.Run(fmt.Sprintf("read %d", failing), func(t *testing.T) {
			t.Parallel()
			hub := startPrivateProjectsHub(t, true)
			writer := hub.writer(t, "writer")
			_, _, err := syncReading(t, writer, always("OLD"))
			require.NoError(t, err)
			unreadable := errors.New("the database did not answer")
			synced, reads, err := syncReading(t, writer, func(n int) ([]string, error) {
				if n == failing {
					return nil, unreadable
				}
				return []string{"NEW"}, nil
			})
			require.ErrorIs(t, err, unreadable)
			require.Equal(t, failing, reads)
			require.Equal(t, envoybus.PrivateProjectsSync{}, synced)
			require.Equal(t, []string{"OLD"}, hub.keys(t))
			synced, _, err = syncReading(t, writer, always("NEW"))
			require.NoError(t, err)
			require.Equal(t, envoybus.PrivateProjectsSync{Put: []string{"NEW"}, Deleted: []string{"OLD"}}, synced)
			require.Equal(t, []string{"NEW"}, hub.keys(t))
		})
	}
}

// A key another write puts again after a Sync listed it, as a writer that read its project private
// after this Sync's list does, is listed again before the Sync decides, and its read after that
// list decides: here it names the key, which stays. The read after the first list is the second
// call of private, during which the other write lands, and the read after the second list the
// third.
func TestASyncListsAgainAKeyWrittenAfterItsList(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	_, _, err := syncReading(t, writer, always("X"))
	require.NoError(t, err)
	kv := hub.bucket(t)
	synced, reads, err := syncReading(t, writer, func(n int) ([]string, error) {
		switch n {
		case 1:
			return []string{}, nil
		case 2:
			if _, err := kv.Put("X", []byte("private")); err != nil {
				return nil, err
			}
			return []string{}, nil
		}
		return []string{"X"}, nil
	})
	require.NoError(t, err)
	require.Equal(t, 3, reads, "the Sync read the private projects %d times, want once before its list and once after each of its two lists", reads)
	require.Equal(t, envoybus.PrivateProjectsSync{}, synced, "the Sync deleted a key written after its list")
	require.Equal(t, []string{"X"}, hub.keys(t))
}

// A Sync that keeps a key on the strength of its list keeps one the bucket still holds after its
// read of the private projects: here another writer, which read X public before X turned private
// again, deletes X's key after this Sync's list and before its read, which names X. The Sync lists
// again, finds X missing and puts it. Without the second list it would keep a key that is gone,
// and X would stay private with no key until the next Sync.
func TestASyncPutsBackAKeyDeletedBetweenItsListAndItsRead(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	_, _, err := syncReading(t, writer, always("X"))
	require.NoError(t, err)
	kv := hub.bucket(t)
	synced, reads, err := syncReading(t, writer, func(n int) ([]string, error) {
		switch n {
		case 1:
			return []string{}, nil
		case 2:
			if err := kv.Delete("X"); err != nil {
				return nil, err
			}
		}
		return []string{"X"}, nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"X"}, hub.keys(t), "X is private and has no key")
	require.Equal(t, envoybus.PrivateProjectsSync{Put: []string{"X"}}, synced)
	require.Equal(t, 3, reads)
}

// A Sync that deletes a key reads the private projects again after its deletes and puts back the
// key of a project that turned private since its read after its list: the switch to private that
// overtook its delete. Without that read X would stay private with no key until the next Sync.
func TestASyncPutsBackAKeyItDeletedWhoseProjectTurnedPrivate(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	_, _, err := syncReading(t, writer, always("X"))
	require.NoError(t, err)
	synced, reads, err := syncReading(t, writer, func(n int) ([]string, error) {
		if n <= 2 {
			return []string{}, nil
		}
		return []string{"X"}, nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"X"}, hub.keys(t), "X is private and has no key")
	require.Equal(t, envoybus.PrivateProjectsSync{Put: []string{"X"}, Deleted: []string{"X"}}, synced)
	require.Equal(t, 3, reads)
}

// A Sync that deleted a key puts every key its read after its deletes names that the bucket lacks,
// not only one it deleted: here X is deleted while no project is private, and the last read names
// Y, which turned private during the Sync. Without that put Y would stay private with no key until
// the next Sync.
func TestASyncPutsEveryKeyItsLastReadNamesThatTheBucketLacks(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	_, _, err := syncReading(t, writer, always("X"))
	require.NoError(t, err)
	synced, reads, err := syncReading(t, writer, func(n int) ([]string, error) {
		if n <= 2 {
			return []string{}, nil
		}
		return []string{"Y"}, nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"Y"}, hub.keys(t), "Y is private and has no key")
	require.Equal(t, envoybus.PrivateProjectsSync{Put: []string{"Y"}, Deleted: []string{"X"}}, synced)
	require.Equal(t, 3, reads)
}

// A Sync whose read of the private projects names its last list's keys reads the bucket's stream
// after that read before it writes nothing: here another writer, which read X public before X
// turned private again, deletes X's key while this Sync reads the private projects, which name X.
// The stream moved, so the Sync lists again, finds X missing and puts it. With the stream read
// before the private projects, the Sync would take its last list as standing and leave X private
// with no key.
func TestAnUnchangedSyncConfirmsTheBucketAfterItsReadOfThePrivateProjects(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	for range 2 {
		_, _, err := syncReading(t, writer, always("X"))
		require.NoError(t, err)
	}
	_, reads, err := syncReading(t, writer, always("X"))
	require.NoError(t, err)
	require.Equal(t, 1, reads, "control: the Sync after a Sync that listed and wrote nothing lists nothing")
	kv := hub.bucket(t)
	synced, _, err := syncReading(t, writer, func(n int) ([]string, error) {
		if n == 1 {
			if err := kv.Delete("X"); err != nil {
				return nil, err
			}
		}
		return []string{"X"}, nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"X"}, hub.keys(t), "X is private and has no key")
	require.Equal(t, envoybus.PrivateProjectsSync{Put: []string{"X"}}, synced)
}

// Two writers interleaved: writer B lists X and Y and reads X private, so it keeps X and
// deletes Y. Before B's read after its deletes returns, X turns public, writer A runs a whole Sync
// that deletes X and reads X public after it, and X turns private again, which B's read then names.
// B confirms X against the bucket as it stands after that read and puts it back. Taking its first
// list as standing, B would skip X as kept, and both writers would end with X private and no key.
func TestASyncPutsBackAKeyItKeptThatAnotherWriterDeleted(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	a, b := hub.writer(t, "A"), hub.writer(t, "B")
	_, _, err := syncReading(t, a, always("X", "Y"))
	require.NoError(t, err)
	var deletedByA envoybus.PrivateProjectsSync
	synced, reads, err := syncReading(t, b, func(n int) ([]string, error) {
		if n == 3 {
			var err error
			if deletedByA, _, err = syncReading(t, a, always()); err != nil {
				return nil, err
			}
		}
		return []string{"X"}, nil
	})
	require.NoError(t, err)
	require.Equal(t, envoybus.PrivateProjectsSync{Deleted: []string{"X"}}, deletedByA, "the schedule needs A to delete X between B's list and B's last read")
	require.Equal(t, 3, reads)
	require.Equal(t, []string{"X"}, hub.keys(t), "X is private and has no key")
	require.Equal(t, envoybus.PrivateProjectsSync{Put: []string{"X"}, Deleted: []string{"Y"}}, synced)
}

// Two writers that Sync at once, as two Dispatch processes do, each round under a private set that
// moves, leave the bucket holding the last set once each has synced it, and each then finds
// nothing to write.
func TestTwoWritersConverge(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writers := []*envoybus.PrivateProjects{hub.writer(t, "first"), hub.writer(t, "second")}
	ctx := testnats.Context(t)
	rounds := [][]string{{"A", "B"}, {"B", "C"}, {}, {"A", "C", "D"}, {"D"}}
	for _, private := range rounds {
		var group sync.WaitGroup
		errs := make([]error, len(writers))
		for index, writer := range writers {
			group.Go(func() {
				for range 3 {
					if _, err := writer.Sync(ctx, privateAre(private...)); err != nil {
						errs[index] = err
						return
					}
				}
			})
		}
		group.Wait()
		require.NoError(t, errors.Join(errs...))
	}
	last := rounds[len(rounds)-1]
	for _, writer := range writers {
		testwait.Eventually(t, "a writer to find nothing to write", func() bool {
			synced, err := writer.Sync(ctx, privateAre(last...))
			require.NoError(t, err)
			return len(synced.Put) == 0 && len(synced.Deleted) == 0
		})
	}
	require.Equal(t, last, hub.keys(t))
}

// A writer whose user holds Dispatch's static grant alone is refused the bucket's open
// (envoybus.ErrRefused) and, until the backoff after that refusal ends, refused again with no
// request sent; once the hub grants the user the bucket's writes and the backoff has ended, the
// writer binds the provisioned bucket. The backoff is shortened through the bus's
// own constructor, whose default of a minute envoybus.ConnectPrivateProjects keeps
// (TestARefusedWritersBackoffIsAMinute).
func TestARefusedWriterWritesOnceItsGrantArrives(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, false)
	const backoff = 500 * time.Millisecond
	writer, err := bus.ConnectPrivateProjects([]string{hub.server.URL()}, bus.WithName("refused"),
		bus.WithEnvironment(hub.environment), bus.WithCopiedBucketNoGrantBackoff(backoff))
	require.NoError(t, err)
	t.Cleanup(writer.Close)
	ctx := testnats.Context(t)
	_, err = writer.Sync(ctx, privateAre("A"))
	require.ErrorIs(t, err, envoybus.ErrRefused)
	require.NotErrorIs(t, err, bus.ErrCopiedBucketGrantBackoff, "the first refusal was answered from a backoff")
	_, err = writer.Sync(ctx, privateAre("A"))
	require.ErrorIs(t, err, envoybus.ErrRefused)
	require.ErrorIs(t, err, bus.ErrCopiedBucketGrantBackoff, "a Sync inside the backoff asked the server")
	_, err = hub.admin.KeyValue(bus.PrivateProjectsBucket)
	require.ErrorIs(t, err, nats.ErrBucketNotFound, "a refused writer made the bucket")
	require.NoError(t, bustest.ProvisionPrivateProjects(hub.admin, 1))

	hub.server.Regrant(t, testnats.GrantedUser{Public: hub.public, Grant: dispatchGrant(true)})
	testwait.Eventually(t, "the granted writer to write the bucket", func() bool {
		synced, err := writer.Sync(ctx, privateAre("A"))
		return err == nil && slices.Equal(synced.Put, []string{"A"})
	})
	require.Equal(t, []string{"A"}, hub.keys(t))
}

// The writer envoybus.ConnectPrivateProjects makes backs off for a minute after a refusal
// (bus.PrivateProjectsNoGrantBackoff), not the ten minutes of the listener's copied buckets
// (bus.CopiedBucketNoGrantBackoff): the Sync right after a refused one names the wait left, a
// minute rounded to the second.
func TestARefusedWritersBackoffIsAMinute(t *testing.T) {
	t.Parallel()
	require.Equal(t, time.Minute, bus.PrivateProjectsNoGrantBackoff)
	hub := startPrivateProjectsHub(t, false)
	writer := hub.writer(t, "refused")
	ctx := testnats.Context(t)
	_, err := writer.Sync(ctx, privateAre("A"))
	require.ErrorIs(t, err, envoybus.ErrRefused)
	_, err = writer.Sync(ctx, privateAre("A"))
	require.ErrorIs(t, err, bus.ErrCopiedBucketGrantBackoff, "a Sync inside the backoff asked the server")
	require.True(t, strings.Contains(err.Error(), "asks again in 1m0s") || strings.Contains(err.Error(), "asks again in 59s"),
		"the backoff left after a refusal is not a minute: %v", err)
}

// The private-projects writer presents the credential its caller read and reads none of the four
// credential variables from its environment: in token mode, a service token file handed beside an
// environment that names none, and that fails the test on any credential lookup, is admitted by
// the hub's auth service.
func TestThePrivateProjectsWriterTakesTheHandedCredential(t *testing.T) {
	t.Parallel()
	hub := startRoomHub(t)
	environment := func(name string) (string, bool) {
		switch name {
		case natscred.NkeySeedFileEnvVar, natscred.NkeySeedEnvVar, natscred.ServiceTokenFileEnvVar, natscred.ServiceGoogleAudienceEnvVar:
			t.Errorf("the writer read %s from its environment beside a handed credential", name)
		}
		return "", false
	}
	writer, err := envoybus.ConnectPrivateProjects("handed-token", []string{hub.URL()}, environment,
		natscred.Credential{ServiceTokenFile: hub.dispatchToken, ServiceTokenFileSet: true})
	require.NoError(t, err)
	t.Cleanup(writer.Close)
	testwait.Eventually(t, "the writer's connection, admitted through the handed token", writer.Connected)
}
