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
	return h.writerAt(t, name, h.server.URL())
}

func (h privateProjectsHub) writerAt(t *testing.T, name, url string) *envoybus.PrivateProjects {
	t.Helper()
	writer, err := envoybus.ConnectPrivateProjects(name, []string{url}, h.environment)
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

const (
	preparing = "preparing"
	committed = "committed"
	cancelled = "cancelled"
)

type project struct {
	private  bool
	switches []projectSwitch
}

type projectSwitch struct {
	revision int64
	state    string
}

type database map[string]project

func privateSince(revision int64) project {
	return project{private: true, switches: []projectSwitch{{revision, committed}}}
}

func (p project) cancelledAt(revision int64) project {
	return project{switches: append(slices.Clone(p.switches), projectSwitch{revision, cancelled})}
}

func (d database) read(_ context.Context, named map[string]int64) (map[string]envoybus.ProjectPrivacy, error) {
	says := map[string]envoybus.ProjectPrivacy{}
	for key, project := range d {
		answer := envoybus.ProjectPrivacy{Exists: true, Private: project.private}
		revision, held := named[key]
		for _, change := range project.switches {
			answer.Newest, answer.NewestState = change.revision, change.state
			if change.revision == revision {
				answer.NamedState = change.state
			}
		}
		if held || project.private || answer.Newest != 0 && answer.NewestState != cancelled {
			says[key] = answer
		}
	}
	return says, nil
}

func syncReading(t *testing.T, writer *envoybus.PrivateProjects, read func(n int) (database, error)) (envoybus.PrivateProjectsSync, int, error) {
	t.Helper()
	reads := 0
	synced, err := writer.Sync(testnats.Context(t), func(ctx context.Context, named map[string]int64) (map[string]envoybus.ProjectPrivacy, error) {
		reads++
		stands, err := read(reads)
		if err != nil {
			return nil, err
		}
		return stands.read(ctx, named)
	})
	return synced, reads, err
}

func always(stands database) func(int) (database, error) {
	return func(int) (database, error) { return stands, nil }
}

func requireSync(t *testing.T, writer *envoybus.PrivateProjects, want envoybus.PrivateProjectsSync, stands database) (reads int) {
	t.Helper()
	synced, reads, err := syncReading(t, writer, always(stands))
	require.NoError(t, err)
	want.Compared = true
	require.Equal(t, want, synced)
	return reads
}

func (h privateProjectsHub) bucket(t *testing.T) nats.KeyValue {
	t.Helper()
	kv, err := h.admin.KeyValue(bus.PrivateProjectsBucket)
	require.NoError(t, err)
	return kv
}

func (h privateProjectsHub) value(t *testing.T, key string) string {
	t.Helper()
	entry, err := h.bucket(t).Get(key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return ""
	}
	require.NoError(t, err)
	return string(entry.Value())
}

func TestASyncDecidesEachKeyByTheSwitchItNames(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	for _, row := range []struct {
		name     string
		key      string
		database database
		want     string
	}{
		{"no project", "5 committed", database{}, "unexplained"},
		{"a committed key whose switch the database lacks", "5 committed", database{"X": {}}, "unexplained"},
		{"a committed key whose switch the database lacks, with a newer cancelled one", "5 committed", database{"X": {switches: []projectSwitch{{6, cancelled}}}}, "unexplained"},
		{"a committed key whose switch the database lacks, with an older private one", "5 committed", database{"X": privateSince(3)}, "unexplained"},
		{"a committed key whose switch the database still prepares", "5 committed", database{"X": {switches: []projectSwitch{{5, preparing}}}}, "unexplained"},
		{"a preparing key whose switch the database lacks", "5 preparing", database{"X": {}}, "unexplained"},
		{"a private project with no switch", "", database{"X": {private: true}}, "unexplained"},
		{"a private project whose newest switch is cancelled", "", database{"X": {private: true, switches: []projectSwitch{{5, cancelled}}}}, "unexplained"},
		{"a private project whose newest switch is preparing", "5 preparing", database{"X": {private: true, switches: []projectSwitch{{5, preparing}}}}, "unexplained"},
		{"a public project whose newest switch is committed", "5 committed", database{"X": {switches: []projectSwitch{{5, committed}}}}, "unexplained"},
		{"a key that names no switch, of a public project", "private", database{"X": {}}, "unexplained"},
		{"a key that names no switch, of a project a person made public", "private", database{"X": privateSince(5).cancelledAt(6)}, "unexplained"},
		{"a key that names no switch, of a project that turns private", "private", database{"X": {switches: []projectSwitch{{5, preparing}}}}, "unexplained"},
		{"a key that names no switch, of a private project", "private", database{"X": privateSince(5)}, "5 committed"},
		{"a committed key whose switch a newer one cancels", "5 committed", database{"X": privateSince(5).cancelledAt(6)}, ""},
		{"a preparing key whose switch a newer one cancels", "5 preparing", database{"X": {switches: []projectSwitch{{5, preparing}, {6, cancelled}}}}, ""},
		{"a preparing key whose switch is committed", "5 preparing", database{"X": privateSince(5)}, "5 committed"},
		{"a committed key of an older switch", "3 committed", database{"X": {private: true, switches: []projectSwitch{{3, committed}, {4, cancelled}, {5, committed}}}}, "5 committed"},
		{"no key and a committed switch", "", database{"X": privateSince(5)}, "5 committed"},
		{"no key and a preparing switch", "", database{"X": {switches: []projectSwitch{{5, preparing}}}}, "5 preparing"},
		{"no key and a cancelled switch", "", database{"X": privateSince(5).cancelledAt(6)}, ""},
		{"a revision that is no number", "5x committed", database{"X": privateSince(5)}, "5 committed"},
		{"a state that is no switch's", "5 done", database{"X": {}}, "unexplained"},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.NoError(t, hub.bucket(t).Purge("X1"))
			if row.key != "" {
				_, err := hub.bucket(t).Put("X1", []byte(row.key))
				require.NoError(t, err)
			}
			stands := database{}
			if stored, ok := row.database["X"]; ok {
				stands["X1"] = stored
			}
			writer := hub.writer(t, "writer")
			synced, _, err := syncReading(t, writer, always(stands))
			require.NoError(t, err)
			if row.want == "unexplained" {
				require.Len(t, synced.Unexplained, 1)
				require.Equal(t, "X1", synced.Unexplained[0].Project)
				require.Empty(t, synced.Put)
				require.Empty(t, synced.Deleted)
				require.Equal(t, row.key, hub.value(t, "X1"), "a project no switch explains lost or changed its key")
				return
			}
			require.Empty(t, synced.Unexplained)
			require.Equal(t, row.want, hub.value(t, "X1"))
			requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
		})
	}
}

func TestAWriterWaitsForTheProvisionedBucket(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	require.NoError(t, hub.admin.DeleteKeyValue(bus.PrivateProjectsBucket))
	writer := hub.writer(t, "waiting-writer")
	stands := database{"PRIV": privateSince(1)}
	_, err := writer.Sync(testnats.Context(t), stands.read)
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
	_, err = writer.Sync(testnats.Context(t), stands.read)
	require.NoError(t, err)
	require.Equal(t, []string{"PRIV"}, hub.keys(t))
	require.NotZero(t, hub.marked(t))
}

func TestASyncListsOnlyWhatChanged(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	pass := func(want envoybus.PrivateProjectsSync, wantReads int, stands database) {
		t.Helper()
		require.Equal(t, wantReads, requireSync(t, writer, want, stands), "the reads of the database by the Sync of %v", stands)
	}
	a, b := privateSince(1), project{switches: []projectSwitch{{2, preparing}}}
	pass(envoybus.PrivateProjectsSync{Put: []string{"AA"}}, 1, database{"AA": a})
	pass(envoybus.PrivateProjectsSync{}, 2, database{"AA": a})
	pass(envoybus.PrivateProjectsSync{}, 1, database{"AA": a})
	pass(envoybus.PrivateProjectsSync{Put: []string{"BB"}}, 2, database{"AA": a, "BB": b})
	pass(envoybus.PrivateProjectsSync{}, 2, database{"AA": a, "BB": b})
	pass(envoybus.PrivateProjectsSync{}, 1, database{"AA": a, "BB": b})
	pass(envoybus.PrivateProjectsSync{Deleted: []string{"BB"}}, 2, database{"AA": a, "BB": b.cancelledAt(3)})
	require.Equal(t, []string{"AA"}, hub.keys(t))
	lost := envoybus.PrivateProjectsSync{Unexplained: []envoybus.UnexplainedProject{{Project: "AA", Revision: 1, State: committed}}}
	for range 3 {
		pass(lost, 2, database{})
	}
	require.Equal(t, []string{"AA"}, hub.keys(t))
}

func TestASyncMarksTheBucketCompleteAfterItsWrites(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	stands := database{"AA": privateSince(1), "BB": privateSince(1)}
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"AA", "BB"}}, stands)
	marker := hub.marked(t)
	require.NotZero(t, marker, "the first pass left the bucket with no completion marker")
	for _, key := range []string{"AA", "BB"} {
		entry, err := hub.bucket(t).Get(key)
		require.NoError(t, err)
		require.Less(t, entry.Revision(), marker, "the marker stands before %s's key", key)
	}
	requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
	require.Equal(t, marker, hub.marked(t), "a pass that changed nothing moved the marker")
	require.NoError(t, hub.bucket(t).Delete(bus.PrivateProjectsSyncedKey))
	requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
	before := hub.marked(t)
	require.NotZero(t, before, "the pass over a bucket with no marker did not mark it")
	require.Equal(t, []string{"AA", "BB"}, hub.keys(t))
	stands["BB"] = stands["BB"].cancelledAt(2)
	requireSync(t, writer, envoybus.PrivateProjectsSync{Deleted: []string{"BB"}}, stands)
	require.Greater(t, hub.marked(t), before, "control: the pass that deleted BB did not mark the bucket again")
}

func TestASyncMarksNoBucketThatLacksAPrivateProject(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	stands := database{"AA": privateSince(1), "BB": {private: true}}
	synced, _, err := syncReading(t, writer, always(stands))
	require.NoError(t, err)
	require.Len(t, synced.Unexplained, 1)
	require.Zero(t, hub.marked(t), "the bucket reads as complete without BB, which is private")
	stands["BB"] = privateSince(2)
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"BB"}}, stands)
	require.NotZero(t, hub.marked(t))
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
	stands := database{"PRIV": privateSince(1)}
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, stands)
	requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
	require.NotZero(t, hub.marked(t))

	hub.purgeSubject(t, bus.PrivateProjectsSyncedKey)
	require.Zero(t, hub.marked(t), "the purge must remove the marker")
	requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
	require.NotZero(t, hub.marked(t), "the next Sync must restore the marker")
	require.Equal(t, []string{"PRIV"}, hub.keys(t))
}

func TestASyncPutsBackAKeyTakenBetweenItsListAndItsRead(t *testing.T) {
	t.Parallel()
	for name, take := range map[string]func(*testing.T, privateProjectsHub){
		"purged":  func(t *testing.T, hub privateProjectsHub) { hub.purgeSubject(t, "PRIV") },
		"deleted": func(t *testing.T, hub privateProjectsHub) { require.NoError(t, hub.bucket(t).Delete("PRIV")) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub := startPrivateProjectsHub(t, true)
			stands := database{"PRIV": privateSince(1)}
			requireSync(t, hub.writer(t, "earlier"), envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, stands)
			synced, reads, err := syncReading(t, hub.writer(t, "writer"), func(n int) (database, error) {
				if n == 1 {
					take(t, hub)
				}
				return stands, nil
			})
			require.NoError(t, err)
			require.Equal(t, 2, reads, "a bucket that moved during the read must be listed again")
			require.Equal(t, envoybus.PrivateProjectsSync{Compared: true, Put: []string{"PRIV"}}, synced)
			require.Equal(t, []string{"PRIV"}, hub.keys(t))
		})
	}
}

func TestASyncReadsTheDatabaseAfterTheKeys(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	before := database{"XX": privateSince(1)}
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"XX"}}, before)
	after := database{"XX": {private: true, switches: []projectSwitch{{1, committed}, {2, cancelled}, {3, committed}}}}
	synced, reads, err := syncReading(t, writer, func(n int) (database, error) {
		switch n {
		case 1:
			return before, nil
		case 2:
			if _, err := hub.bucket(t).Put("XX", []byte("3 committed")); err != nil {
				return nil, err
			}
		}
		return after, nil
	})
	require.NoError(t, err)
	require.Equal(t, 3, reads, "a key written after the list must be listed before it is judged")
	require.Equal(t, envoybus.PrivateProjectsSync{Compared: true}, synced)
	require.Equal(t, "3 committed", hub.value(t, "XX"))
}

func TestASlowWriterCannotUndoANewerKey(t *testing.T) {
	t.Parallel()
	one := privateSince(1)
	opened := one.cancelledAt(2)
	again := project{private: true, switches: append(slices.Clone(opened.switches), projectSwitch{3, committed})}
	for _, row := range []struct {
		name  string
		first database
		slow  database
	}{
		{"its delete", database{"XX": one}, database{"XX": opened}},
		{"its write", database{"XX": one}, database{"XX": {switches: []projectSwitch{{1, committed}, {2, preparing}}}}},
		{"its first write", database{}, database{"XX": one}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startPrivateProjectsHub(t, true)
			fast := hub.writer(t, "fast")
			_, _, err := syncReading(t, fast, always(row.first))
			require.NoError(t, err)
			proxy := testnats.StartProxy(t, hub.server.URL())
			slow := hub.writerAt(t, "slow", proxy.URL())
			held := proxy.Withhold("$KV.envoy_private_projects.XX", "")
			type answer struct {
				synced envoybus.PrivateProjectsSync
				err    error
			}
			answered := make(chan answer, 1)
			go func() {
				synced, err := slow.Sync(testnats.Context(t), row.slow.read)
				answered <- answer{synced, err}
			}()
			select {
			case <-held.Held():
			case early := <-answered:
				t.Fatalf("the slow writer wrote nothing: %+v", early)
			}
			requireSync(t, fast, envoybus.PrivateProjectsSync{Put: []string{"XX"}}, database{"XX": again})
			held.Release()
			got := <-answered
			require.NoError(t, got.err)
			require.Equal(t, envoybus.PrivateProjectsSync{Compared: true}, got.synced)
			require.Equal(t, "3 committed", hub.value(t, "XX"))
		})
	}
}

func TestASyncWhoseReadOfTheDatabaseFailsChangesNoKey(t *testing.T) {
	t.Parallel()
	for _, failing := range []int{1, 2} {
		t.Run(fmt.Sprintf("read %d", failing), func(t *testing.T) {
			t.Parallel()
			hub := startPrivateProjectsHub(t, true)
			writer := hub.writer(t, "writer")
			stands := database{"OLD": privateSince(1)}
			requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"OLD"}}, stands)
			unreadable := errors.New("the database did not answer")
			changed := database{"NEW": privateSince(2), "OLD": privateSince(1).cancelledAt(2)}
			synced, reads, err := syncReading(t, writer, func(n int) (database, error) {
				if n == failing {
					return nil, unreadable
				}
				return changed, nil
			})
			require.ErrorIs(t, err, unreadable)
			require.Equal(t, failing, reads)
			require.Equal(t, envoybus.PrivateProjectsSync{}, synced)
			require.Equal(t, []string{"OLD"}, hub.keys(t))
			requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"NEW"}, Deleted: []string{"OLD"}}, changed)
			require.Equal(t, []string{"NEW"}, hub.keys(t))
		})
	}
}

func TestTwoWritersConverge(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writers := []*envoybus.PrivateProjects{hub.writer(t, "first"), hub.writer(t, "second")}
	ctx := testnats.Context(t)
	stands := database{}
	for round, private := range [][]string{{"AA", "BB"}, {"BB", "CC"}, {}, {"AA", "CC", "DD"}, {"DD"}} {
		next := database{}
		for _, key := range []string{"AA", "BB", "CC", "DD"} {
			switches := slices.Clone(stands[key].switches)
			wanted := slices.Contains(private, key)
			if wanted != stands[key].private {
				state := cancelled
				if wanted {
					state = committed
				}
				switches = append(switches, projectSwitch{int64(round + 1), state})
			}
			next[key] = project{private: wanted, switches: switches}
		}
		stands = next
		var group sync.WaitGroup
		errs := make([]error, len(writers))
		for index, writer := range writers {
			group.Go(func() {
				for range 3 {
					if _, err := writer.Sync(ctx, stands.read); err != nil {
						errs[index] = err
						return
					}
				}
			})
		}
		group.Wait()
		require.NoError(t, errors.Join(errs...))
	}
	for _, writer := range writers {
		testwait.Eventually(t, "a writer to find nothing to write", func() bool {
			synced, err := writer.Sync(ctx, stands.read)
			require.NoError(t, err)
			return len(synced.Put) == 0 && len(synced.Deleted) == 0 && len(synced.Unexplained) == 0
		})
	}
	require.Equal(t, []string{"DD"}, hub.keys(t))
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
	read := func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) {
		return map[string]bus.ProjectPrivacy{"AA": {Exists: true, Private: true, Newest: 1, NewestState: committed}}, nil
	}
	_, err = writer.Sync(ctx, read)
	require.ErrorIs(t, err, envoybus.ErrRefused)
	require.NotErrorIs(t, err, bus.ErrCopiedBucketGrantBackoff, "the first refusal was answered from a backoff")
	_, err = writer.Sync(ctx, read)
	require.ErrorIs(t, err, envoybus.ErrRefused)
	require.ErrorIs(t, err, bus.ErrCopiedBucketGrantBackoff, "a Sync inside the backoff asked the server")
	_, err = hub.admin.KeyValue(bus.PrivateProjectsBucket)
	require.ErrorIs(t, err, nats.ErrBucketNotFound, "a refused writer made the bucket")
	require.NoError(t, bustest.ProvisionPrivateProjects(hub.admin, 1))

	hub.server.Regrant(t, testnats.GrantedUser{Public: hub.public, Grant: dispatchGrant(true)})
	testwait.Eventually(t, "the granted writer to write the bucket", func() bool {
		synced, err := writer.Sync(ctx, read)
		return err == nil && slices.Equal(synced.Put, []string{"AA"})
	})
	require.Equal(t, []string{"AA"}, hub.keys(t))
}

func TestARefusedWritersBackoffIsAMinute(t *testing.T) {
	t.Parallel()
	require.Equal(t, time.Minute, bus.PrivateProjectsNoGrantBackoff)
	hub := startPrivateProjectsHub(t, false)
	writer := hub.writer(t, "refused")
	ctx := testnats.Context(t)
	stands := database{"AA": privateSince(1)}
	_, err := writer.Sync(ctx, stands.read)
	require.ErrorIs(t, err, envoybus.ErrRefused)
	_, err = writer.Sync(ctx, stands.read)
	require.ErrorIs(t, err, bus.ErrCopiedBucketGrantBackoff, "a Sync inside the backoff asked the server")
	require.True(t, strings.Contains(err.Error(), "asks again in 1m0s") || strings.Contains(err.Error(), "asks again in 59s"),
		"the backoff left after a refusal is not a minute: %v", err)
}
