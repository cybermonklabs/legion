//go:build unix

package envoybus_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

type privateProjectsHub struct {
	server *testnats.Granted
	seed   string
	public string
	admin  nats.JetStreamContext
	clock  *clocktest.Fake
}

func startPrivateProjectsHub(t *testing.T, write bool) privateProjectsHub {
	t.Helper()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: dispatchGrant(write)})
	js := adminOf(t, server)
	_, err := js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err, "the notification stream a bus client reads at connect")
	if write {
		require.NoError(t, bustest.ProvisionPrivateProjects(js, 1))
	}
	return privateProjectsHub{server: server, seed: seed, public: public, admin: js, clock: clocktest.New(time.Now())}
}

func adminOf(t *testing.T, server *testnats.Granted) nats.JetStreamContext {
	t.Helper()
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	return js
}

func dispatchGrant(write bool) testnats.Grant {
	grant := natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords())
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

func (h privateProjectsHub) listings(t *testing.T) func() int {
	t.Helper()
	conn := testnats.Connect(t, h.server.AdminURL)
	t.Cleanup(conn.Close)
	listings, err := conn.SubscribeSync("$JS.API.STREAM.INFO.KV_" + bus.PrivateProjectsBucket)
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	return func() int {
		t.Helper()
		require.NoError(t, conn.Flush())
		pending, _, err := listings.Pending()
		require.NoError(t, err)
		seen := 0
		for range pending {
			request, err := listings.NextMsgWithContext(testnats.Context(t))
			require.NoError(t, err)
			if len(request.Data) == 0 {
				continue
			}
			var body struct {
				SubjectsFilter string `json:"subjects_filter"`
			}
			require.NoError(t, json.Unmarshal(request.Data, &body))
			if body.SubjectsFilter != "" {
				seen++
			}
		}
		return seen
	}
}

func (h privateProjectsHub) writer(t *testing.T, name string) *envoybus.PrivateProjects {
	t.Helper()
	return h.writerAt(t, name, h.server.URL())
}

func (h privateProjectsHub) writerAt(t *testing.T, name, url string) *envoybus.PrivateProjects {
	t.Helper()
	return h.writerOn(t, name, url, clocktest.WithNow(clock.Real(), h.clock.Now))
}

func (h privateProjectsHub) writerOn(t *testing.T, name, url string, timers clock.Clock, options ...bus.ConnectOption) *envoybus.PrivateProjects {
	t.Helper()
	writer, err := envoybus.ConnectPrivateProjects(name, []string{url}, func(string) (string, bool) { return "", false },
		natscred.Credential{Seed: h.seed, SeedVariable: natscred.NkeySeedEnvVar}, append(options, bus.WithClock(timers))...)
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

type database map[string]envoybus.ProjectPrivacy

func at(revision int64, state string) envoybus.ProjectPrivacy {
	return envoybus.ProjectPrivacy{Explained: true, Newest: revision, NewestState: state}
}

func (d database) read(context.Context, map[string]int64) (map[string]envoybus.ProjectPrivacy, error) {
	return d, nil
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
	want.Compared, want.Marked, want.Complete = true, true, true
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

func TestASyncBringsAKeyToTheNewestSwitchOfAnExplainedProject(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	for _, row := range []struct {
		name string
		key  string
		says envoybus.ProjectPrivacy
		want string
	}{
		{"a committed key and a newer cancelled switch", "5 committed", at(6, cancelled), ""},
		{"a preparing key and a newer cancelled switch", "5 preparing", at(6, cancelled), ""},
		{"a preparing key whose switch is committed", "5 preparing", at(5, committed), "5 committed"},
		{"a committed key of an older switch", "3 committed", at(5, committed), "5 committed"},
		{"a key written by hand, whose switch is committed", "private", at(5, committed), "5 committed"},
		{"a key written by hand, whose switch a newer one cancels", "private", at(6, cancelled), ""},
		{"no key and a committed switch", "", at(5, committed), "5 committed"},
		{"no key and a preparing switch", "", at(5, preparing), "5 preparing"},
		{"no key and a cancelled switch", "", at(6, cancelled), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.NoError(t, hub.bucket(t).Purge("X1"))
			if row.key != "" {
				_, err := hub.bucket(t).Put("X1", []byte(row.key))
				require.NoError(t, err)
			}
			writer, stands := hub.writer(t, "writer"), database{"X1": row.says}
			synced, _, err := syncReading(t, writer, always(stands))
			require.NoError(t, err)
			require.Empty(t, synced.Unexplained)
			require.Equal(t, row.want, hub.value(t, "X1"))
			requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
		})
	}
}

func TestASyncLeavesAnUnexplainedProjectsKeyAndAnswersItsRevision(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	for _, row := range []struct {
		key   string
		names int64
		state string
	}{
		{"", 0, ""},
		{"5 committed", 5, committed},
		{"5 preparing", 5, preparing},
		{"private", 0, ""},
		{"x", 0, ""},
		{"5", 0, ""},
		{"5x committed", 0, ""},
		{"0 committed", 0, ""},
		{"5 done", 0, ""},
		{"5 cancelled", 0, ""},
	} {
		t.Run(row.key, func(t *testing.T) {
			require.NoError(t, hub.bucket(t).Purge("X1"))
			want := envoybus.UnexplainedProject{Project: "X1", Revision: row.names, State: row.state}
			if row.key != "" {
				_, err := hub.bucket(t).Put("X1", []byte(row.key))
				require.NoError(t, err)
			}
			if row.key != "" && row.state == "" {
				entry, err := hub.bucket(t).Get("X1")
				require.NoError(t, err)
				want.Revision = entry.Created().UnixMicro()
			}
			for what, stands := range map[string]database{"unexplained": {"X1": {}}, "not in the database": {}} {
				if row.key == "" && len(stands) == 0 {
					continue
				}
				synced, _, err := syncReading(t, hub.writer(t, "writer"), always(stands))
				require.NoError(t, err)
				require.Equal(t, envoybus.PrivateProjectsSync{Compared: true, Marked: row.key != "", Complete: row.key != "", Unexplained: []envoybus.UnexplainedProject{want}}, synced)
				require.Equal(t, row.key, hub.value(t, "X1"), "a project %s lost or changed its key", what)
			}
		})
	}
}

func TestAWriterWaitsForTheProvisionedBucket(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	require.NoError(t, hub.admin.DeleteKeyValue(bus.PrivateProjectsBucket))
	writer := hub.writer(t, "waiting-writer")
	stands := database{"PRIV": at(1, committed)}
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
	a, b := at(1, committed), at(2, preparing)
	pass(envoybus.PrivateProjectsSync{Put: []string{"AA"}}, 1, database{"AA": a})
	pass(envoybus.PrivateProjectsSync{}, 1, database{"AA": a})
	pass(envoybus.PrivateProjectsSync{}, 1, database{"AA": a})
	pass(envoybus.PrivateProjectsSync{Put: []string{"BB"}}, 2, database{"AA": a, "BB": b})
	pass(envoybus.PrivateProjectsSync{}, 2, database{"AA": a, "BB": b})
	pass(envoybus.PrivateProjectsSync{}, 1, database{"AA": a, "BB": b})
	listings := hub.listings(t)
	for _, quiet := range []struct {
		after time.Duration
		lists int
	}{{0, 0}, {3*time.Second - 1, 0}, {1, 1}, {0, 0}} {
		hub.clock.Advance(quiet.after)
		pass(envoybus.PrivateProjectsSync{}, 1, database{"AA": a, "BB": b})
		require.Equal(t, quiet.lists, listings(), "the lists of a quiet Sync, %v after the one before it", quiet.after)
	}
	pass(envoybus.PrivateProjectsSync{Deleted: []string{"BB"}}, 2, database{"AA": a, "BB": at(3, cancelled)})
	require.Equal(t, []string{"AA"}, hub.keys(t))
	lost := envoybus.PrivateProjectsSync{Unexplained: []envoybus.UnexplainedProject{{Project: "AA", Revision: 1, State: committed}}}
	for range 3 {
		pass(lost, 2, database{})
	}
	require.Equal(t, []string{"AA"}, hub.keys(t))
}

func TestAnUnchangedSyncConfirmsTheBucketAfterItsReadOfThePrivateProjects(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	stands := database{"X": at(1, committed)}
	for range 2 {
		_, _, err := syncReading(t, writer, always(stands))
		require.NoError(t, err)
	}
	_, reads, err := syncReading(t, writer, always(stands))
	require.NoError(t, err)
	require.Equal(t, 1, reads, "control: the Sync after a Sync that listed and wrote nothing lists nothing")
	kv := hub.bucket(t)
	synced, _, err := syncReading(t, writer, func(n int) (database, error) {
		if n == 1 {
			if err := kv.Delete("X"); err != nil {
				return nil, err
			}
		}
		return stands, nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"X"}, hub.keys(t), "reading stream state before the database missed the key deleted during that read")
	require.Equal(t, envoybus.PrivateProjectsSync{Compared: true, Marked: true, Complete: true, Put: []string{"X"}}, synced,
		"reading stream state before the database deferred repair until another Sync")
}

func TestASyncWritesAgainWhatNATSLost(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	const stream = "KV_envoy_private_projects"
	stands := database{"AA": at(1, committed)}
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"AA"}}, stands)
	requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
	before, err := hub.admin.StreamInfo(stream)
	require.NoError(t, err)
	stands["BB"] = at(2, preparing)
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"BB"}}, stands)

	hub.server.CutStream(t, stream, func(int64) int64 { return int64(before.State.Bytes) })
	hub.admin = adminOf(t, hub.server)
	after, err := hub.admin.StreamInfo(stream)
	require.NoError(t, err)
	require.True(t, before.Created.Equal(after.Created), "control: the stream was created at %v, not at %v", after.Created, before.Created)
	require.Equal(t, before.State.LastSeq, after.State.LastSeq, "control: the server did not lose exactly the writes of the last Sync")
	require.Equal(t, []string{"AA"}, hub.keys(t))
	testwait.Eventually(t, "a Sync that reaches the server", func() bool {
		_, _, err := syncReading(t, writer, always(stands))
		return err == nil
	})
	require.Equal(t, []string{"AA", "BB"}, hub.keys(t), "the Sync took the list for the one that it had left")
}

func TestASyncListsAgainAfterARewindWithEqualCounters(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	const stream = "KV_envoy_private_projects"
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"AA"}}, database{"AA": at(1, committed)})
	before, err := hub.admin.StreamInfo(stream)
	require.NoError(t, err)
	backup := database{"AA": at(1, committed), "BB": at(2, committed)}
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"BB"}}, backup)
	requireSync(t, writer, envoybus.PrivateProjectsSync{}, backup)
	remembered, err := hub.admin.StreamInfo(stream)
	require.NoError(t, err)

	hub.server.CutStream(t, stream, func(int64) int64 { return int64(before.State.Bytes) })
	hub.admin = adminOf(t, hub.server)
	require.Equal(t, []string{"AA"}, hub.keys(t), "control: the server lost the key of BB")
	testwait.Eventually(t, "a Sync that reaches the server", func() bool {
		_, _, err := syncReading(t, writer, always(database{"AA": at(1, committed), "BB": at(3, cancelled), "CC": at(4, committed)}))
		return err == nil
	})
	require.Equal(t, []string{"AA", "CC"}, hub.keys(t), "control: the writer wrote the key of CC")
	again, err := hub.admin.StreamInfo(stream)
	require.NoError(t, err)
	require.True(t, remembered.Created.Equal(again.Created), "control: the stream was created at %v, not at %v", again.Created, remembered.Created)
	require.Equal(t, [3]uint64{remembered.State.FirstSeq, remembered.State.LastSeq, remembered.State.Msgs},
		[3]uint64{again.State.FirstSeq, again.State.LastSeq, again.State.Msgs}, "control: the counters of the two lists")

	synced, _, err := syncReading(t, writer, always(backup))
	require.NoError(t, err)
	require.Len(t, synced.Unexplained, 1, "the Sync took the list for an older one, and CC stays public: %+v", synced)
	require.Equal(t, "CC", synced.Unexplained[0].Project)
	require.Equal(t, []string{"AA", "BB", "CC"}, hub.keys(t))
}

func TestASyncListsAgainWhereNATSLostWhatItRead(t *testing.T) {
	t.Parallel()
	const stream = "KV_envoy_private_projects"
	for _, row := range []struct {
		name   string
		change func(kv nats.KeyValue) error
		stands database
		want   []string
	}{
		{"a write", func(kv nats.KeyValue) error {
			_, err := kv.Put("BB", []byte("2 preparing"))
			return err
		}, database{"AA": at(1, committed), "BB": at(2, preparing)}, []string{"AA", "BB"}},
		{"a delete", func(kv nats.KeyValue) error { return kv.Delete("AA") }, database{"AA": at(2, cancelled)}, []string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startPrivateProjectsHub(t, true)
			proxy := testnats.StartProxy(t, hub.server.URL())
			writer := hub.writerAt(t, "writer", proxy.URL())
			requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"AA"}}, database{"AA": at(1, committed)})
			before, err := hub.admin.StreamInfo(stream)
			require.NoError(t, err)
			kv := hub.bucket(t)
			held := proxy.Withhold("$JS.API.STREAM.INFO."+stream, "subjects_filter")
			changed := make(chan error, 1)
			go func() {
				select {
				case <-held.Held():
					changed <- row.change(kv)
					held.Release()
				case <-t.Context().Done():
				}
			}()
			_, _, _ = syncReading(t, writer, func(n int) (database, error) {
				if n == 1 {
					hub.server.CutStream(t, stream, func(int64) int64 { return int64(before.State.Bytes) })
				}
				return row.stands, nil
			})
			select {
			case err := <-changed:
				require.NoError(t, err)
			default:
				t.Fatal("control: the writer listed nothing")
			}
			hub.clock.Advance(3 * time.Second)
			testwait.Eventually(t, "a Sync that reaches the server", func() bool {
				_, _, err := syncReading(t, writer, always(row.stands))
				return err == nil
			})
			hub.admin = adminOf(t, hub.server)
			require.Equal(t, row.want, hub.keys(t), "3 seconds later the Sync still took the list for the one that it had read")
		})
	}
}

func TestASyncMarksTheBucketCompleteAfterItsWrites(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	stands := database{"AA": at(1, committed), "BB": at(1, committed)}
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
	stands["BB"] = at(2, cancelled)
	requireSync(t, writer, envoybus.PrivateProjectsSync{Deleted: []string{"BB"}}, stands)
	require.Greater(t, hub.marked(t), before, "control: the pass that deleted BB did not mark the bucket again")
}

func TestASyncMarksNoBucketThatLacksAPrivateProject(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	stands := database{"AA": at(1, committed), "BB": {}}
	synced, _, err := syncReading(t, writer, always(stands))
	require.NoError(t, err)
	require.Len(t, synced.Unexplained, 1)
	require.Zero(t, hub.marked(t), "the bucket reads as complete without BB, which is private")
	stands["BB"] = at(2, committed)
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"BB"}}, stands)
	require.NotZero(t, hub.marked(t))
}

// TestASyncMarksABucketThatHoldsAPrivateProjectUnderAnotherValue: a listener reads the key alone, so a value
// that Dispatch did not write holds the project private too, until the project's repair writes its own.
func TestASyncMarksABucketThatHoldsAPrivateProjectUnderAnotherValue(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	stands := database{"AA": at(1, committed), "BB": {}}
	_, err := hub.bucket(t).Put("BB", []byte(`{"type":"an answer"}`))
	require.NoError(t, err)
	unexplained := []envoybus.UnexplainedProject{{Project: "BB"}}
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"AA"}, Unexplained: unexplained}, stands)
	require.NotZero(t, hub.marked(t), "the bucket reads as incomplete, although it holds each private project")
	require.Equal(t, `{"type":"an answer"}`, hub.value(t, "BB"))
	stands["BB"] = at(2, committed)
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"BB"}, Foreign: []envoybus.ForeignEntry{{Key: "BB", Found: "another value"}}}, stands)
	require.Equal(t, "2 committed", hub.value(t, "BB"))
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
	stands := database{"PRIV": at(1, committed)}
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, stands)
	requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
	require.NotZero(t, hub.marked(t))

	hub.purgeSubject(t, bus.PrivateProjectsSyncedKey)
	require.Zero(t, hub.marked(t), "the purge must remove the marker")
	requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
	require.NotZero(t, hub.marked(t), "the next Sync must restore the marker")
	require.Equal(t, []string{"PRIV"}, hub.keys(t))
}

func (h privateProjectsHub) requireMarkerOver(t *testing.T, replaced uint64) {
	t.Helper()
	stored, err := h.admin.GetMsg("KV_envoy_private_projects", h.marked(t))
	require.NoError(t, err)
	require.Equal(t, nats.Header{nats.ExpectedLastSubjSeqHdr: []string{strconv.FormatUint(replaced, 10)}}, stored.Header,
		"the headers stored with the completion marker")
}

func TestASyncsMarkerNamesTheRevisionItReplaces(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	stands := database{"AA": at(1, committed)}
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"AA"}}, stands)
	hub.requireMarkerOver(t, 0)

	live := hub.marked(t)
	stands["AA"] = at(2, committed)
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"AA"}}, stands)
	hub.requireMarkerOver(t, live)

	kv := hub.bucket(t)
	for _, remove := range []func(string, ...nats.DeleteOpt) error{kv.Delete, kv.Purge} {
		require.NoError(t, remove(bus.PrivateProjectsSyncedKey))
		require.Zero(t, hub.marked(t), "control: the marker is gone")
		removed, err := hub.admin.GetLastMsg("KV_envoy_private_projects", "$KV.envoy_private_projects."+bus.PrivateProjectsSyncedKey)
		require.NoError(t, err)
		requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
		hub.requireMarkerOver(t, removed.Sequence)
	}
}

const markedByAnOlderBuild = "2026-12-24T08:15:30.123456789Z"

func TestASyncRepairsAnUnconditionalMarkerDuringRollout(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	stands := database{"ONE": at(5, preparing)}
	_, err := hub.bucket(t).Put("ONE", []byte("5 preparing"))
	require.NoError(t, err)
	legacy, err := hub.bucket(t).Put(bus.PrivateProjectsSyncedKey, []byte(markedByAnOlderBuild))
	require.NoError(t, err)
	for range 2 {
		requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
		hub.requireMarkerOver(t, legacy)
		repaired := hub.marked(t)
		requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
		require.Equal(t, repaired, hub.marked(t), "a pass over a conditional marker moved it")
		legacy, err = hub.bucket(t).Put(bus.PrivateProjectsSyncedKey, []byte(markedByAnOlderBuild))
		require.NoError(t, err)
	}
}

func TestASyncRepairsAConditionalMarkerThatHoldsNoTime(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer, stands := hub.writer(t, "writer"), database{}
	requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
	written, err := hub.bucket(t).Update(bus.PrivateProjectsSyncedKey, []byte("by hand"), hub.marked(t))
	require.NoError(t, err)
	requireSync(t, writer, envoybus.PrivateProjectsSync{
		Foreign: []envoybus.ForeignEntry{{Key: bus.PrivateProjectsSyncedKey, Found: "another value"}},
	}, stands)
	hub.requireMarkerOver(t, written)
}

func TestASyncMarksAgainWhereTheLeaderCannotReadTheMarker(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	stands := database{"PRIV": at(1, committed)}
	requireSync(t, hub.writer(t, "setup"), envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, stands)
	unread := bustest.StartUnreadableKeys(t, hub.server.URL(), bus.PrivateProjectsBucket)
	damaged := hub.marked(t)
	unread.FailWhere(func(read bustest.StoredRead) bool {
		return read.Subject == testnats.KVSubject(bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey) || read.Seq == damaged
	})
	writer := hub.writerAt(t, "reader", unread.URL())
	requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
	hub.requireMarkerOver(t, damaged)
	unread.Heal()
	written := hub.marked(t)
	requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
	require.Equal(t, written, hub.marked(t), "a pass over a marker that the leader gives moved it")
}

func TestAConcurrentMarkerWriteRequiresAnotherComparison(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]func(kv nats.KeyValue) error{
		"no marker":        func(nats.KeyValue) error { return nil },
		"a deleted marker": func(kv nats.KeyValue) error { return kv.Delete(bus.PrivateProjectsSyncedKey) },
		"an unconditional marker": func(kv nats.KeyValue) error {
			_, err := kv.Put(bus.PrivateProjectsSyncedKey, []byte(markedByAnOlderBuild))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub := startPrivateProjectsHub(t, true)
			require.NoError(t, before(hub.bucket(t)))
			stands := database{}
			fast := hub.writer(t, "fast")
			proxy := testnats.StartProxy(t, hub.server.URL())
			slow := hub.writerOn(t, "slow", proxy.URL(), hub.clock)
			held := proxy.Withhold("$KV.envoy_private_projects."+bus.PrivateProjectsSyncedKey, "")
			type answer struct {
				synced envoybus.PrivateProjectsSync
				err    error
			}
			answered := make(chan answer, 1)
			go func() {
				synced, err := slow.Sync(testnats.Context(t), stands.read)
				answered <- answer{synced, err}
			}()
			testwait.Receive(t, "the slow marker write", held.Held())
			requireSync(t, fast, envoybus.PrivateProjectsSync{}, stands)
			first := hub.marked(t)
			require.NotZero(t, first, "control: the fast writer marked the bucket")
			held.Release()
			got := testwait.Receive(t, "the slow comparison", answered)
			require.NoError(t, got.err)
			require.Equal(t, envoybus.PrivateProjectsSync{Overtaken: true}, got.synced)
			require.Equal(t, first, hub.marked(t), "the slow writer replaced a marker that it had not listed")
			listings := hub.listings(t)
			requireSync(t, slow, envoybus.PrivateProjectsSync{}, stands)
			require.Positive(t, listings(), "the incomplete comparison reused its list")
		})
	}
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
			stands := database{"PRIV": at(1, committed)}
			requireSync(t, hub.writer(t, "earlier"), envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, stands)
			synced, reads, err := syncReading(t, hub.writer(t, "writer"), func(n int) (database, error) {
				if n == 1 {
					take(t, hub)
				}
				return stands, nil
			})
			require.NoError(t, err)
			require.Equal(t, 2, reads, "a bucket that moved during the read must be listed again")
			require.Equal(t, envoybus.PrivateProjectsSync{Compared: true, Marked: true, Complete: true, Put: []string{"PRIV"}}, synced)
			require.Equal(t, []string{"PRIV"}, hub.keys(t))
		})
	}
}

func TestASyncReadsTheDatabaseAfterTheKeys(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	before := database{"XX": at(1, committed)}
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"XX"}}, before)
	after := database{"XX": at(3, committed)}
	synced, reads, err := syncReading(t, writer, func(n int) (database, error) {
		if n == 1 {
			if _, err := hub.bucket(t).Put("XX", []byte("3 committed")); err != nil {
				return nil, err
			}
		}
		return after, nil
	})
	require.NoError(t, err)
	require.Equal(t, 2, reads, "a key written after the list must be listed before it is judged")
	require.Equal(t, envoybus.PrivateProjectsSync{Compared: true, Marked: true, Complete: true}, synced)
	require.Equal(t, "3 committed", hub.value(t, "XX"))
}

func TestASlowWriterCannotUndoANewerKey(t *testing.T) {
	t.Parallel()
	one, opened, again := at(1, committed), at(2, cancelled), at(3, committed)
	for _, row := range []struct {
		name  string
		first database
		slow  database
		then  []database
		want  []string
	}{
		{"its delete", database{"XX": one}, database{"XX": opened}, []database{{"XX": again}}, []string{"XX 3 committed"}},
		{"its write", database{"XX": one}, database{"XX": at(2, preparing)}, []database{{"XX": again}}, []string{"XX 3 committed"}},
		{"its first write", database{}, database{"XX": one}, []database{{"XX": again}}, []string{"XX 3 committed"}},
		{"its first write over a later delete", database{}, database{"XX": one}, []database{{"XX": one}, {"XX": opened}}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startPrivateProjectsHub(t, true)
			fast := hub.writer(t, "fast")
			_, _, err := syncReading(t, fast, always(row.first))
			require.NoError(t, err)
			proxy := testnats.StartProxy(t, hub.server.URL())
			slow := hub.writerOn(t, "slow", proxy.URL(), hub.clock)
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
			for _, stands := range row.then {
				synced, _, err := syncReading(t, fast, always(stands))
				require.NoError(t, err)
				require.Len(t, append(synced.Put, synced.Deleted...), 1, "control: the fast writer wrote nothing")
			}
			held.Release()
			got := <-answered
			require.NoError(t, got.err)
			require.Equal(t, envoybus.PrivateProjectsSync{Compared: true, Overtaken: true, Marked: true, Lost: []string{"XX"}}, got.synced)
			var left []string
			for _, key := range hub.keys(t) {
				left = append(left, key+" "+hub.value(t, key))
			}
			require.Equal(t, row.want, left)
		})
	}
}

// TestASyncWritesOverADeletionThatItListed: the writer may read no stored message once it listed the bucket. It
// makes the project private again all the same, with the deletion's revision from the listing.
func TestASyncWritesOverADeletionThatItListed(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	_, err := hub.bucket(t).Put("XX", []byte("1 committed"))
	require.NoError(t, err)
	require.NoError(t, hub.bucket(t).Delete("XX"))
	grant := dispatchGrant(true)
	grant.Publish.Deny = append(grant.Publish.Deny, "$JS.API.STREAM.MSG.GET.KV_"+bus.PrivateProjectsBucket)
	writer := hub.writer(t, "writer")
	synced, err := writer.Sync(testnats.Context(t), func(context.Context, map[string]int64) (map[string]envoybus.ProjectPrivacy, error) {
		hub.server.Regrant(t, testnats.GrantedUser{Public: hub.public, Grant: grant})
		return database{"XX": at(5, committed)}, nil
	})
	require.NoError(t, err)
	require.Equal(t, envoybus.PrivateProjectsSync{Compared: true, Marked: true, Complete: true, Put: []string{"XX"}}, synced)
	require.Equal(t, "5 committed", hub.value(t, "XX"))
}

func TestASyncWhoseReadOfTheDatabaseFailsChangesNoKey(t *testing.T) {
	t.Parallel()
	for _, failing := range []int{1, 2} {
		t.Run(fmt.Sprintf("read %d", failing), func(t *testing.T) {
			t.Parallel()
			hub := startPrivateProjectsHub(t, true)
			writer := hub.writer(t, "writer")
			stands := database{"OLD": at(1, committed)}
			requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"OLD"}}, stands)
			requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
			unreadable := errors.New("the database did not answer")
			changed := database{"NEW": at(2, committed), "OLD": at(2, cancelled)}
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
		for _, key := range []string{"AA", "BB", "CC", "DD"} {
			state := cancelled
			if slices.Contains(private, key) {
				state = committed
			}
			if stands[key].NewestState != state {
				stands[key] = at(int64(round+1), state)
			}
		}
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
		return map[string]bus.ProjectPrivacy{"AA": {Explained: true, Newest: 1, NewestState: committed}}, nil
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
	stands := database{"AA": at(1, committed)}
	_, err := writer.Sync(ctx, stands.read)
	require.ErrorIs(t, err, envoybus.ErrRefused)
	_, err = writer.Sync(ctx, stands.read)
	require.ErrorIs(t, err, bus.ErrCopiedBucketGrantBackoff, "a Sync inside the backoff asked the server")
	require.True(t, strings.Contains(err.Error(), "asks again in 1m0s") || strings.Contains(err.Error(), "asks again in 59s"),
		"the backoff left after a refusal is not a minute: %v", err)
}

func TestAnUnreadPrivateProjectsListingChangesNoMetadata(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"private value", "public deletion marker", "completion marker"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			hub := startPrivateProjectsHub(t, true)
			stands := database{"PRIV": at(1, committed)}
			setup := hub.writer(t, "setup")
			requireSync(t, setup, envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, stands)
			key, want := "PRIV", "1 committed"
			if kind == "public deletion marker" {
				stands["PRIV"] = at(2, cancelled)
				requireSync(t, setup, envoybus.PrivateProjectsSync{Deleted: []string{"PRIV"}}, stands)
				want = ""
			} else if kind == "completion marker" {
				key = bus.PrivateProjectsSyncedKey
			}
			before, err := hub.admin.StreamInfo("KV_" + bus.PrivateProjectsBucket)
			require.NoError(t, err)
			message, err := hub.admin.GetLastMsg("KV_"+bus.PrivateProjectsBucket, testnats.KVSubject(bus.PrivateProjectsBucket, key))
			require.NoError(t, err, "control: the stream holds the unread subject, including a public project's deletion marker")
			unread := bustest.StartUnreadableCopies(t, hub.server.URL(), bus.PrivateProjectsBucket)
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, key), -1)
			writer := hub.writerAt(t, "reader", unread.URL())
			reads := 0
			read := func(ctx context.Context, named map[string]int64) (map[string]envoybus.ProjectPrivacy, error) {
				reads++
				return stands.read(ctx, named)
			}
			for pass := range 2 {
				synced, err := writer.Sync(testnats.Context(t), read)
				require.ErrorIs(t, err, bus.ErrUnreadableSubject, "pass %d", pass+1)
				var named *bus.UnreadKeysError
				require.ErrorAs(t, err, &named)
				require.Equal(t, []string{key}, named.Keys)
				require.Equal(t, envoybus.PrivateProjectsSync{}, synced)
				require.Zero(t, reads, "an incomplete listing must not consult the database")
				after, err := hub.admin.StreamInfo("KV_" + bus.PrivateProjectsBucket)
				require.NoError(t, err)
				require.Equal(t, before.State.LastSeq, after.State.LastSeq, "neither a project nor completion marker may be written")
				stored, err := hub.admin.GetLastMsg("KV_"+bus.PrivateProjectsBucket, testnats.KVSubject(bus.PrivateProjectsBucket, key))
				require.NoError(t, err)
				require.Equal(t, message, stored)
				require.Equal(t, want, hub.value(t, "PRIV"))
			}
			unread.Heal()
			requireSync(t, writer, envoybus.PrivateProjectsSync{}, stands)
			require.Equal(t, want, hub.value(t, "PRIV"), "healing must not change the project's privacy")
			after, err := hub.admin.StreamInfo("KV_" + bus.PrivateProjectsBucket)
			require.NoError(t, err)
			require.Equal(t, before.State.LastSeq, after.State.LastSeq)
		})
	}
}

func TestThePrivateProjectsAreWrittenWhereOnlyTheLeadersCopyIsUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, key string
		deleted   bool
		byHand    string
		revision  int64
		state     string
		rewritten bool
	}{
		{name: "a private value", key: "PRIV", rewritten: true},
		{name: "an old deletion", key: "PRIV", deleted: true, rewritten: true},
		{name: "a switch that the database does not explain", key: "PRIV", byHand: "5 preparing", revision: 5, state: preparing, rewritten: true},
		{name: "a value of the old form that the database does not explain", key: "PRIV", byHand: "private"},
		{name: "the completion marker", key: bus.PrivateProjectsSyncedKey},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startPrivateProjectsHub(t, true)
			stands := database{"PRIV": at(1, committed)}
			setup := hub.writer(t, "setup")
			requireSync(t, setup, envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, stands)
			value, want := "1 committed", envoybus.PrivateProjectsSync{Put: []string{"NEXT"}}
			if row.deleted {
				stands["PRIV"], value = at(2, cancelled), ""
				requireSync(t, setup, envoybus.PrivateProjectsSync{Deleted: []string{"PRIV"}}, stands)
			}
			if row.byHand != "" {
				_, err := hub.bucket(t).Put("PRIV", []byte(row.byHand))
				require.NoError(t, err)
				entry, err := hub.bucket(t).Get("PRIV")
				require.NoError(t, err)
				stands["PRIV"], value = envoybus.ProjectPrivacy{}, row.byHand
				want.Unexplained = []envoybus.UnexplainedProject{{Project: "PRIV", Revision: cmp.Or(row.revision, entry.Created().UnixMicro()), State: row.state}}
			}
			if row.rewritten {
				want.Rewritten = []string{"PRIV"}
			}
			stored := func() *nats.RawStreamMsg {
				message, err := hub.admin.GetLastMsg("KV_"+bus.PrivateProjectsBucket, testnats.KVSubject(bus.PrivateProjectsBucket, "PRIV"))
				require.NoError(t, err)
				return message
			}
			damaged := stored()
			unread := bustest.StartUnreadableKeys(t, hub.server.URL(), bus.PrivateProjectsBucket)
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, row.key), -1)
			logs := &logtest.Buffer{}
			writer := hub.writerOn(t, "reader", unread.URL(), clocktest.WithNow(clock.Real(), hub.clock.Now), bus.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
			stands["NEXT"] = at(1, committed)
			requireSync(t, writer, want, stands)
			require.Equal(t, "1 committed", hub.value(t, "NEXT"))
			require.Equal(t, value, hub.value(t, "PRIV"), "the entry that the leader cannot read keeps its state")
			after := stored()
			require.Equal(t, damaged.Data, after.Data)
			require.Equal(t, damaged.Header.Get("KV-Operation"), after.Header.Get("KV-Operation"))
			if row.rewritten {
				require.Equal(t, strconv.FormatUint(damaged.Sequence, 10), after.Header.Get(nats.ExpectedLastSubjSeqHdr), "the message that the new one replaces")
				require.Less(t, after.Sequence, hub.marked(t), "the marker was not written after the key")
			} else {
				require.Equal(t, damaged.Sequence, after.Sequence)
			}
			stands["PRIV"] = at(6, committed)
			requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, stands)
			require.Equal(t, "6 committed", hub.value(t, "PRIV"))
			said := logs.String()
			require.Equal(t, 1, strings.Count(said, "another copy of the stream gave them"), "the WARN of two listings:\n%s", said)
			require.Contains(t, said, fmt.Sprintf(`"keys":[%q]`, row.key))
		})
	}
}

func TestAKeyWrittenDuringTheComparisonIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		says envoybus.ProjectPrivacy
	}{
		{"the key of a private project", at(1, committed)},
		{"the deletion of a public project", at(2, cancelled)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startPrivateProjectsHub(t, true)
			setup, stands := hub.writer(t, "setup"), database{"PRIV": at(1, committed)}
			requireSync(t, setup, envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, stands)
			if stands["PRIV"] = row.says; row.says.NewestState == cancelled {
				requireSync(t, setup, envoybus.PrivateProjectsSync{Deleted: []string{"PRIV"}}, stands)
			}
			require.NoError(t, hub.bucket(t).Delete(bus.PrivateProjectsSyncedKey))
			unread := bustest.StartUnreadableKeys(t, hub.server.URL(), bus.PrivateProjectsBucket)
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, "PRIV"), -1)
			proxy := testnats.StartProxy(t, unread.URL())
			writer := hub.writerAt(t, "slow", proxy.URL())
			held := proxy.Withhold(testnats.KVSubject(bus.PrivateProjectsBucket, "PRIV"), "")
			type answer struct {
				synced envoybus.PrivateProjectsSync
				err    error
			}
			answered := make(chan answer, 1)
			go func() {
				synced, err := writer.Sync(testnats.Context(t), stands.read)
				answered <- answer{synced, err}
			}()
			testwait.Receive(t, "the write of the key as it stood", held.Held())
			_, err := hub.bucket(t).Put("PRIV", []byte("7 committed"))
			require.NoError(t, err)
			held.Release()
			got := testwait.Receive(t, "the slow comparison", answered)
			require.NoError(t, got.err)
			require.Equal(t, envoybus.PrivateProjectsSync{Compared: true, Overtaken: true, Lost: []string{"PRIV"}}, got.synced)
			require.Equal(t, "7 committed", hub.value(t, "PRIV"), "an older state stands over a newer switch")
			require.Zero(t, hub.marked(t), "a comparison that a newer key overtook marked the list complete")
		})
	}
}

func TestAPassJudgesItsEntriesByTheirFirstRead(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	setup, stands := hub.writer(t, "setup"), database{"PRIV": at(1, committed)}
	requireSync(t, setup, envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, stands)
	stands["PRIV"] = at(2, cancelled)
	requireSync(t, setup, envoybus.PrivateProjectsSync{Deleted: []string{"PRIV"}}, stands)
	unread := bustest.StartUnreadableKeys(t, hub.server.URL(), bus.PrivateProjectsBucket)
	unread.FailWhere(func(read bustest.StoredRead) bool { return read.Kind == bustest.SequenceRead })
	written := hub.marked(t)
	requireSync(t, hub.writerAt(t, "reader", unread.URL()), envoybus.PrivateProjectsSync{}, stands)
	require.Equal(t, written, hub.marked(t), "a pass over Dispatch's own entries moved the marker")
}

func TestARewriteThatHangsHoldsUpNoPrivateProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		says  envoybus.ProjectPrivacy
		plant func(kv nats.KeyValue) error
		wrote envoybus.PrivateProjectsSync
	}{
		{"a deletion that is written again", at(2, cancelled), func(kv nats.KeyValue) error { return kv.Delete("AA") },
			envoybus.PrivateProjectsSync{RewritesFailed: true, Rewritten: []string{"BB"}}},
		{"the key of a private project under another value", at(2, committed), func(kv nats.KeyValue) error {
			_, err := kv.Put("AA", []byte(`{"type":"an answer"}`))
			return err
		}, envoybus.PrivateProjectsSync{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startPrivateProjectsHub(t, true)
			stands := database{}
			requireSync(t, hub.writer(t, "setup"), envoybus.PrivateProjectsSync{}, stands)
			require.NoError(t, row.plant(hub.bucket(t)))
			require.NoError(t, hub.bucket(t).Delete("BB"))
			unread := bustest.StartUnreadableKeys(t, hub.server.URL(), bus.PrivateProjectsBucket)
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, "AA"), -1)
			proxy := testnats.StartProxy(t, unread.URL())
			writer := hub.writerAt(t, "writer", proxy.URL())
			held := proxy.Withhold(testnats.KVSubject(bus.PrivateProjectsBucket, "AA"), "")
			stands["AA"], stands["BB"], stands["ZZ"] = row.says, at(1, cancelled), at(3, committed)
			synced, _, err := syncReading(t, writer, always(stands))
			testwait.Receive(t, "the write over what only another copy gave", held.Held())
			require.ErrorIs(t, err, context.DeadlineExceeded, "control: that write was answered")
			row.wrote.Compared, row.wrote.Marked, row.wrote.Put = true, true, []string{"ZZ"}
			require.Equal(t, row.wrote, synced)
			require.Equal(t, "3 committed", hub.value(t, "ZZ"))
		})
	}
}

func (h privateProjectsHub) deleteByTheServer(t *testing.T, key string) *nats.RawStreamMsg {
	t.Helper()
	const stream = "KV_" + bus.PrivateProjectsBucket
	subject := testnats.KVSubject(bus.PrivateProjectsBucket, key)
	require.NoError(t, h.bucket(t).Delete(key))
	deletion, err := h.admin.GetLastMsg(stream, subject)
	require.NoError(t, err)
	conn := testnats.Connect(t, h.server.AdminURL)
	defer conn.Close()
	require.NoError(t, conn.PublishRequest("$JS.API.DIRECT.GET."+stream, subject, fmt.Appendf(nil, `{"seq":%d}`, deletion.Sequence)))
	return testwait.Until(t, "the server's own deletion", func() (*nats.RawStreamMsg, bool) {
		stored, err := h.admin.GetLastMsg(stream, subject)
		require.NoError(t, err)
		return stored, stored.Header.Get("KV-Operation") == "DEL" && stored.Header.Get("Nats-Stream") == stream
	})
}

func TestADeletionThatDispatchDidNotWriteIsAnsweredByTheDatabase(t *testing.T) {
	t.Parallel()
	foreign := []envoybus.ForeignEntry{{Key: "PRIV", Found: "a deletion"}}
	for _, origin := range []struct {
		name                  string
		byTheServer, fromCopy bool
	}{{"by hand", false, false}, {"by the server", true, false}, {"by the server and unread at the leader", true, true}} {
		for _, row := range []struct {
			name            string
			stands          database
			want, ofServers envoybus.PrivateProjectsSync
		}{
			{"a public project", database{"PRIV": at(2, cancelled)},
				envoybus.PrivateProjectsSync{Rewritten: []string{"PRIV"}}, envoybus.PrivateProjectsSync{Foreign: foreign}},
			{"a private project", database{"PRIV": at(3, committed)},
				envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, envoybus.PrivateProjectsSync{Put: []string{"PRIV"}, Foreign: foreign}},
			{"a private project without its switch", database{"PRIV": {}},
				envoybus.PrivateProjectsSync{Unexplained: []envoybus.UnexplainedProject{{Project: "PRIV"}}},
				envoybus.PrivateProjectsSync{Unexplained: []envoybus.UnexplainedProject{{Project: "PRIV"}}}},
			{"no project of the database", database{},
				envoybus.PrivateProjectsSync{NoProject: []string{"PRIV"}}, envoybus.PrivateProjectsSync{Foreign: foreign}},
		} {
			want := row.want
			if origin.byTheServer && !origin.fromCopy {
				want = row.ofServers
			}
			t.Run(origin.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				hub := startPrivateProjectsHub(t, true)
				stored := func() *nats.RawStreamMsg {
					message, err := hub.admin.GetLastMsg("KV_"+bus.PrivateProjectsBucket, testnats.KVSubject(bus.PrivateProjectsBucket, "PRIV"))
					require.NoError(t, err)
					return message
				}
				url := hub.server.URL()
				if origin.byTheServer {
					hub.deleteByTheServer(t, "PRIV")
				} else {
					require.NoError(t, hub.bucket(t).Delete("PRIV"))
				}
				if origin.fromCopy {
					unread := bustest.StartUnreadableKeys(t, url, bus.PrivateProjectsBucket)
					unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, "PRIV"), -1)
					url = unread.URL()
				}
				deletion, writer := stored(), hub.writerAt(t, "writer", url)
				if want.Unexplained != nil {
					synced, _, err := syncReading(t, writer, always(row.stands))
					require.NoError(t, err)
					want.Compared = true
					require.Equal(t, want, synced)
					require.Equal(t, deletion, stored(), "the deletion was taken for a person's switch")
					return
				}
				requireSync(t, writer, want, row.stands)
				after := stored()
				require.Equal(t, strconv.FormatUint(deletion.Sequence, 10), after.Header.Get(nats.ExpectedLastSubjSeqHdr), "the message that the new one replaces")
				require.Less(t, after.Sequence, hub.marked(t), "the marker was not written after the key")
				if want.Put == nil && want.NoProject == nil {
					require.Equal(t, "DEL", after.Header.Get("KV-Operation"))
					require.Len(t, after.Header, 2)
					requireSync(t, hub.writer(t, "at the leader"), envoybus.PrivateProjectsSync{}, row.stands)
					return
				}
				revision, state, _ := strings.Cut(string(after.Data), " ")
				require.Equal(t, committed, state)
				if says, known := row.stands["PRIV"]; known {
					require.Equal(t, strconv.FormatInt(says.Newest, 10), revision)
					return
				}
				restored, err := strconv.ParseInt(revision, 10, 64)
				require.NoError(t, err)
				require.WithinRange(t, time.UnixMicro(restored), deletion.Time.Add(-time.Minute), after.Time.Add(time.Minute))
				requireSync(t, hub.writer(t, "at the leader"), envoybus.PrivateProjectsSync{
					Unexplained: []envoybus.UnexplainedProject{{Project: "PRIV", Revision: restored, State: committed}},
				}, row.stands)
			})
		}
	}
}

func TestDispatchsOwnDeletionStandsWhereTheDatabaseLacksTheProject(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer, stands := hub.writer(t, "writer"), database{"PRIV": at(1, committed)}
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, stands)
	stands["PRIV"] = at(2, cancelled)
	requireSync(t, writer, envoybus.PrivateProjectsSync{Deleted: []string{"PRIV"}}, stands)
	before, err := hub.admin.StreamInfo("KV_" + bus.PrivateProjectsBucket)
	require.NoError(t, err)
	requireSync(t, writer, envoybus.PrivateProjectsSync{}, database{})
	after, err := hub.admin.StreamInfo("KV_" + bus.PrivateProjectsBucket)
	require.NoError(t, err)
	require.Equal(t, before.State.LastSeq, after.State.LastSeq)
}

// TestAProjectIsMadePrivateAgainBesideAServerThatKnowsNoLeader: the project was private and is public, so its
// deletion stands in the bucket, right before the completion marker. The state that the member answers with
// ends before both. The listing read the deletion, and the write that makes the project private again needs no
// other read.
func TestAProjectIsMadePrivateAgainBesideAServerThatKnowsNoLeader(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	grant := dispatchGrant(true)
	grant.Publish.Allow = append(grant.Publish.Allow, "test.leaderless.>")
	hub.server.Regrant(t, testnats.GrantedUser{Public: hub.public, Grant: grant})
	member := testnats.StartLeaderlessMemberAs(t, hub.server.AdminURL, hub.server.URL(), "KV_"+bus.PrivateProjectsBucket)
	member.Answers(testnats.AnswersNever, testnats.AnswersNever)
	writer := hub.writerAt(t, "beside", member.URL())
	member.Answers(testnats.AnswersFirst, testnats.AnswersFirst)
	stands := database{"PRIV": at(1, committed)}
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, stands)
	stands["PRIV"] = at(2, cancelled)
	requireSync(t, writer, envoybus.PrivateProjectsSync{Deleted: []string{"PRIV"}}, stands)
	stands["PRIV"] = at(3, committed)
	requireSync(t, writer, envoybus.PrivateProjectsSync{Put: []string{"PRIV"}}, stands)
	require.Equal(t, "3 committed", hub.value(t, "PRIV"))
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

// TestPrivateProjectsReaderRequiresASynchronizedSnapshot reads the list under theorem-session's watch's
// grant (natsgrant.SessionWatch), which looks the bucket up by its stream info and stream message get
// alone. The reader gives a list only where the completion marker is there and counts, as the listener
// reads it (bus.ReadPrivateProjects), and a grant without the message get is refused.
func TestPrivateProjectsReaderRequiresASynchronizedSnapshot(t *testing.T) {
	t.Parallel()
	withoutInbox, err := envoybus.ConnectPrivateProjectsReader(t.Name(), nil, nil, "")
	require.ErrorContains(t, err, "inbox prefix")
	require.Nil(t, withoutInbox)

	readSeed, readPublic := testnats.User(t)
	deniedSeed, deniedPublic := testnats.User(t)
	watch := natsgrant.SessionWatch()
	grant := testnats.Grant{
		Publish:   testnats.GrantRules{Allow: watch.Publish, Deny: watch.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: watch.Subscribe, Deny: watch.SubscribeDeny},
	}
	messageGet := "$JS.API.STREAM.MSG.GET.KV_" + bus.PrivateProjectsBucket
	require.Contains(t, grant.Publish.Allow, messageGet)
	denied := grant
	denied.Publish.Allow = slices.DeleteFunc(slices.Clone(grant.Publish.Allow), func(subject string) bool { return subject == messageGet })
	hub := testnats.StartGranted(t,
		testnats.GrantedUser{Public: readPublic, Grant: grant},
		testnats.GrantedUser{Public: deniedPublic, Grant: denied},
	)
	admin := adminOf(t, hub)
	_, err = admin.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	readerFor := func(seed, url string) *envoybus.PrivateProjectsReader {
		reader, err := envoybus.ConnectPrivateProjectsReader(t.Name(), []string{url}, func(key string) (string, bool) {
			if key == bus.NkeySeedEnvVar {
				return seed, true
			}
			return "", false
		}, natsgrant.SessionWatchInbox)
		require.NoError(t, err)
		t.Cleanup(reader.Close)
		testwait.Eventually(t, "the private projects reader to connect", reader.Connected)
		return reader
	}
	reader := readerFor(readSeed, hub.URL())
	ctx := testnats.Context(t)
	projects, err := reader.Read(ctx)
	require.True(t, envoybus.BucketMissing(err), "read of an absent bucket returned %v", err)
	require.Nil(t, projects)

	require.NoError(t, bustest.ProvisionPrivateProjects(admin, 1))
	bucket, err := admin.KeyValue(bus.PrivateProjectsBucket)
	require.NoError(t, err)
	require.NoError(t, bucket.Delete(bus.PrivateProjectsSyncedKey))
	for _, key := range []string{"SECOND", "FIRST"} {
		_, err := bucket.Put(key, []byte("private"))
		require.NoError(t, err)
	}
	projects, err = reader.Read(ctx)
	require.ErrorIs(t, err, envoybus.ErrPrivateProjectsUnsynced, "a bucket with no completion marker")
	require.Nil(t, projects)

	_, err = bucket.Put(bus.PrivateProjectsSyncedKey, []byte("by hand"))
	require.NoError(t, err)
	projects, err = reader.Read(ctx)
	require.ErrorIs(t, err, envoybus.ErrPrivateProjectsMarker, "a completion marker that holds no time")
	require.Nil(t, projects)

	_, err = bucket.Put(bus.PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano)))
	require.NoError(t, err)
	projects, err = reader.Read(ctx)
	require.NoError(t, err, "a complete list under the watch's grant")
	require.Equal(t, []string{"FIRST", "SECOND"}, projects)

	projects, err = readerFor(deniedSeed, hub.URL()).Read(ctx)
	require.ErrorIs(t, err, envoybus.ErrRefused, "a grant without the stream message get")
	require.Nil(t, projects)

	t.Run("deletion after listing", func(t *testing.T) {
		proxy := bustest.StartUnreadableKeys(t, hub.URL(), bus.PrivateProjectsBucket)
		subject := testnats.KVSubject(bus.PrivateProjectsBucket, "FIRST")
		deleted := sync.OnceFunc(func() {
			if err := bucket.Delete("FIRST"); err != nil {
				t.Errorf("delete the listed key before its lookup: %v", err)
			}
		})
		proxy.Before(func(read bustest.StoredRead) {
			if read.Subject == subject {
				deleted()
			}
		})
		projects, err := readerFor(readSeed, proxy.URL()).Read(ctx)
		require.NoError(t, err)
		require.Equal(t, []string{"SECOND"}, projects)
		_, err = bucket.Get("FIRST")
		require.ErrorIs(t, err, nats.ErrKeyNotFound)
	})

	t.Run("unreadable listed key", func(t *testing.T) {
		proxy := bustest.StartUnreadableKeys(t, hub.URL(), bus.PrivateProjectsBucket)
		proxy.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, "SECOND"), -1)
		projects, err := readerFor(readSeed, proxy.URL()).Read(ctx)
		require.ErrorIs(t, err, bus.ErrUnreadableSubject)
		require.Nil(t, projects)
	})

	require.NoError(t, bucket.Delete("SECOND"))
	projects, err = reader.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, []string{}, projects, "a synchronized bucket with no private projects returns an explicit empty slice")

	_, err = bucket.Put("THIRD", []byte("private"))
	require.NoError(t, err)
	require.NoError(t, bucket.Delete(bus.PrivateProjectsSyncedKey))
	projects, err = reader.Read(ctx)
	require.ErrorIs(t, err, envoybus.ErrPrivateProjectsUnsynced)
	require.Nil(t, projects)
}
