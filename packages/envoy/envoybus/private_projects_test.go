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
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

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

func (h privateProjectsHub) environment(name string) (string, bool) {
	if name == bus.NkeySeedEnvVar {
		return h.seed, true
	}
	return "", false
}

func (h privateProjectsHub) writer(t *testing.T, name string) *envoybus.PrivateProjects {
	t.Helper()
	writer, err := envoybus.ConnectPrivateProjects(name, []string{h.server.URL()}, h.environment)
	require.NoError(t, err)
	t.Cleanup(writer.Close)
	testwait.Eventually(t, "the "+name+" writer's connection", writer.Connected)
	return writer
}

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

func (h privateProjectsHub) marked(t *testing.T) uint64 {
	t.Helper()
	entry, err := h.bucket(t).Get(bus.PrivateProjectsSyncedKey)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0
	}
	require.NoError(t, err)
	return entry.Revision()
}

func privateAre(keys ...string) func(context.Context) ([]string, bool, error) {
	return func(context.Context) ([]string, bool, error) { return keys, len(keys) > 0, nil }
}

func syncReading(t *testing.T, writer *envoybus.PrivateProjects, read func(n int) ([]string, error)) (envoybus.PrivateProjectsSync, int, error) {
	t.Helper()
	reads := 0
	synced, err := writer.Sync(testnats.Context(t), func(context.Context) ([]string, bool, error) {
		reads++
		keys, err := read(reads)
		return keys, false, err
	})
	return synced, reads, err
}

func always(keys ...string) func(int) ([]string, error) {
	return func(int) ([]string, error) { return keys, nil }
}

func (h privateProjectsHub) bucket(t *testing.T) nats.KeyValue {
	t.Helper()
	kv, err := h.admin.KeyValue(bus.PrivateProjectsBucket)
	require.NoError(t, err)
	return kv
}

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

// The marker of an earlier release, the time alone, says that nothing may be hidden, and stays while that is so. A limited person
// alone changes no key, and the marker is written again at once, and again when nobody is limited any more.
func TestTheMarkerSaysWhetherAnythingMayBeHidden(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	bucket := hub.bucket(t)
	_, err := bucket.Put(bus.PrivateProjectsSyncedKey, []byte("2026-12-21T00:00:00Z"))
	require.NoError(t, err)
	writer := hub.writer(t, "writer")
	written := hub.marked(t)
	for _, step := range []struct {
		mayHide, writes bool
	}{{false, false}, {true, true}, {true, false}, {false, true}, {false, false}} {
		synced, err := writer.Sync(testnats.Context(t), func(context.Context) ([]string, bool, error) { return nil, step.mayHide, nil })
		require.NoError(t, err)
		require.Equal(t, envoybus.PrivateProjectsSync{}, synced)
		entry, err := bucket.Get(bus.PrivateProjectsSyncedKey)
		require.NoError(t, err)
		require.Equal(t, step.mayHide, bus.SyncedMarkerMayHide(entry.Value()), "the marker is %s", entry.Value())
		require.Equal(t, step.writes, entry.Revision() != written, "the marker %s was written again", entry.Value())
		written = entry.Revision()
	}
	require.True(t, bus.SyncedMarkerMayHide([]byte("2026-12-21T00:00:00Z a-word-of-a-later-release")))
}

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
