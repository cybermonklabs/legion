package bus

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const unopenedStream = "KV_" + PrivateProjectsBucket

type unopenedList struct {
	kv     nats.KeyValue
	js     nats.JetStreamContext
	writer *PrivateProjects
	proxy  *testnats.Proxy
	block  string
}

func privateSince(revision int64) ProjectPrivacy {
	return ProjectPrivacy{Explained: true, Newest: revision, NewestState: switchCommitted}
}

func publicSince(revision int64) ProjectPrivacy {
	return ProjectPrivacy{Explained: true, Newest: revision, NewestState: switchCancelled}
}

func startUnopenedList(t *testing.T, markerInTheBlock bool) unopenedList {
	t.Helper()
	const damaged = 2
	cluster := testnats.StartCluster(t, 3)
	conn, js := guardMember(t, cluster)
	list := unopenedList{
		kv: cluster.CreateKeyValue(t, conn, guardBucket(PrivateProjectsBucket, 3)), js: js,
		proxy: testnats.StartProxy(t, cluster.Servers[0].URL()),
	}
	writer, err := ConnectPrivateProjects([]string{list.proxy.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeClient(t, writer.client) })
	testwait.Eventually(t, "the writer's connection", writer.Connected)
	list.writer = writer
	list.requirePass(t, map[string]ProjectPrivacy{"OPEN": privateSince(1), "PRIV": privateSince(1)},
		PrivateProjectsSync{Compared: true, Marked: true, Complete: true, Put: []string{"OPEN", "PRIV"}}, "OPEN", "PRIV", PrivateProjectsSyncedKey)
	list.requirePass(t, map[string]ProjectPrivacy{"OPEN": publicSince(2), "PRIV": privateSince(1)},
		PrivateProjectsSync{Compared: true, Marked: true, Complete: true, Deleted: []string{"OPEN"}}, "OPEN", PrivateProjectsSyncedKey)

	rollPastFirstBlock(t, list.kv)
	if _, err := list.kv.Put("NEXT", []byte("1 committed")); err != nil {
		t.Fatal(err)
	}
	if !markerInTheBlock {
		list.remove(t, PrivateProjectsSyncedKey)
	}
	last := list.lastSeq(t)
	cluster.AwaitStreamStored(t, "$G", unopenedStream, 3, last)
	list.block = firstBlock(t, cluster.Servers[damaged], unopenedStream)
	cluster.Servers[damaged].Stop(t)
	makeUnopenable(t, list.block)
	cluster.Servers[damaged].Start(t)
	t.Cleanup(func() { cluster.Servers[damaged].Stop(t) })
	cluster.AwaitReady(t)
	cluster.AwaitStreamStored(t, "$G", unopenedStream, 3, last)
	cluster.MoveStreamLeader(t, unopenedStream, damaged)
	return list
}

func (l unopenedList) remove(t *testing.T, key string) {
	t.Helper()
	if err := l.kv.Delete(key); err != nil {
		t.Fatal(err)
	}
}

func (l unopenedList) lastSeq(t *testing.T) uint64 {
	t.Helper()
	info, err := l.js.StreamInfo(unopenedStream)
	if err != nil {
		t.Fatal(err)
	}
	return info.State.LastSeq
}

func (l unopenedList) pass(t *testing.T, says map[string]ProjectPrivacy) (PrivateProjectsSync, error) {
	ctx, cancel := context.WithTimeout(testwait.Context(t), 20*time.Second)
	defer cancel()
	for {
		synced, err := l.writer.Sync(ctx, func(context.Context, map[string]int64) (map[string]ProjectPrivacy, error) { return says, nil })
		if !errors.Is(err, ErrUnreadableSubject) || ctx.Err() != nil {
			return synced, err
		}
	}
}

func (l unopenedList) requireAnswer(t *testing.T, before uint64, got PrivateProjectsSync, err error, want PrivateProjectsSync, wrote ...string) {
	t.Helper()
	if err != nil {
		t.Fatalf("the pass: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the pass answered %+v, want %+v", got, want)
	}
	var stored []string
	for seq := before + 1; seq <= l.lastSeq(t); seq++ {
		message, err := l.js.GetMsg(unopenedStream, seq)
		if err != nil {
			t.Fatalf("read what the pass wrote at %d: %v", seq, err)
		}
		stored = append(stored, strings.TrimPrefix(message.Subject, subjectsPrefix(PrivateProjectsBucket)))
	}
	if !slices.Equal(stored, wrote) {
		t.Errorf("the pass wrote %v, want %v", stored, wrote)
	}
}

func (l unopenedList) requirePass(t *testing.T, says map[string]ProjectPrivacy, want PrivateProjectsSync, wrote ...string) {
	t.Helper()
	before := l.lastSeq(t)
	got, err := l.pass(t, says)
	l.requireAnswer(t, before, got, err, want, wrote...)
}

func TestAPassWhereTheLeaderCannotOpenTheBlockOfTheMarker(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	list := startUnopenedList(t, true)
	t.Run("a new private project beside the refused key of another", func(t *testing.T) {
		list.requirePass(t, map[string]ProjectPrivacy{"NEXT": privateSince(1), "OPEN": publicSince(2), "PRIV": privateSince(1), "ZULU": privateSince(1)},
			PrivateProjectsSync{Compared: true, Marked: true, Put: []string{"ZULU"}, Refused: []string{"OPEN", "PRIV"}}, "ZULU")
		list.remove(t, "ZULU")
	})
	t.Run("the completion marker is refused", func(t *testing.T) {
		list.requirePass(t, map[string]ProjectPrivacy{"NEXT": privateSince(1), "OPEN": publicSince(2), "PRIV": publicSince(3), "ZULU": privateSince(1)},
			PrivateProjectsSync{Compared: true, Marked: true, Put: []string{"ZULU"}, Refused: []string{"PRIV", "OPEN", PrivateProjectsSyncedKey}}, "ZULU")
		list.remove(t, "ZULU")
	})
}

func TestAPassWhereTheLeaderCannotOpenTheBlockOfItsKeys(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	list := startUnopenedList(t, false)
	for _, row := range []struct {
		name  string
		says  map[string]ProjectPrivacy
		want  PrivateProjectsSync
		wrote []string
	}{
		{"no completion marker and only keys of public projects refused",
			map[string]ProjectPrivacy{"NEXT": privateSince(1), "OPEN": publicSince(2), "PRIV": publicSince(3)},
			PrivateProjectsSync{Compared: true, Marked: true, Complete: true, Refused: []string{"PRIV", "OPEN"}}, []string{PrivateProjectsSyncedKey}},
		{"no completion marker and the key of a private project refused",
			map[string]ProjectPrivacy{"NEXT": privateSince(1), "OPEN": publicSince(2), "PRIV": privateSince(1)},
			PrivateProjectsSync{Compared: true, Refused: []string{"OPEN", "PRIV"}}, nil},
		{"no completion marker and a refused key that no switch explains",
			map[string]ProjectPrivacy{"NEXT": privateSince(1), "OPEN": publicSince(2), "PRIV": {}},
			PrivateProjectsSync{Compared: true, Refused: []string{"OPEN", "PRIV"}, Unexplained: []UnexplainedProject{{Project: "PRIV", Revision: 1, State: switchCommitted}}}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			list.remove(t, PrivateProjectsSyncedKey)
			list.requirePass(t, row.says, row.want, row.wrote...)
		})
	}

	says := map[string]ProjectPrivacy{"NEXT": privateSince(1), "OPEN": publicSince(2), "PRIV": publicSince(3)}
	t.Run("a completion marker that another writer moved", func(t *testing.T) {
		list.remove(t, PrivateProjectsSyncedKey)
		before := list.lastSeq(t)
		held := list.proxy.Withhold(testnats.KVSubject(PrivateProjectsBucket, PrivateProjectsSyncedKey), "")
		type answer struct {
			synced PrivateProjectsSync
			err    error
		}
		answered := make(chan answer, 1)
		go func() {
			synced, err := list.pass(t, says)
			answered <- answer{synced, err}
		}()
		select {
		case <-held.Held():
		case got := <-answered:
			t.Fatalf("the pass ended without a write of the marker: %+v", got)
		}
		if _, err := list.kv.Put(PrivateProjectsSyncedKey, []byte("2026-12-24T08:15:30Z")); err != nil {
			t.Fatal(err)
		}
		held.Release()
		got := testwait.Receive(t, "the pass", answered)
		list.requireAnswer(t, before, got.synced, got.err, PrivateProjectsSync{Overtaken: true, Refused: []string{"PRIV", "OPEN"}}, PrivateProjectsSyncedKey)
	})
	t.Run("the list is remembered with its refused keys", func(t *testing.T) {
		refused := PrivateProjectsSync{Compared: true, Marked: true, Complete: true, Refused: []string{"PRIV", "OPEN"}}
		list.requirePass(t, says, refused, PrivateProjectsSyncedKey)
		for range 2 {
			list.requirePass(t, says, refused)
			if list.writer.listed == nil {
				t.Fatal("the pass forgot the list")
			}
			if named, want := list.writer.listed.named, map[string]int64{"NEXT": 1, "OPEN": 0, "PRIV": 1}; !maps.Equal(named, want) {
				t.Errorf("the database is asked for %v, want %v", named, want)
			}
		}
	})

	restorePermissions(t, list.block)
	list.requirePass(t, map[string]ProjectPrivacy{"NEXT": privateSince(1), "OPEN": privateSince(5), "PRIV": publicSince(4)},
		PrivateProjectsSync{Compared: true, Marked: true, Complete: true, Put: []string{"OPEN"}, Deleted: []string{"PRIV"}}, "OPEN", "PRIV", PrivateProjectsSyncedKey)
}

func TestAProjectIsMadePrivateAgainWhereTheLeaderCannotOpenItsDeletion(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	list := startUnopenedList(t, false)
	says := map[string]ProjectPrivacy{"NEXT": privateSince(1), "OPEN": privateSince(5), "PRIV": privateSince(1), "ZULU": privateSince(1)}
	got, err := list.pass(t, says)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the pass whose write the leader cannot store: %v, want %v", err, context.DeadlineExceeded)
	}
	if want := (PrivateProjectsSync{Compared: true, Put: []string{"ZULU"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("the pass answered %+v, want %+v", got, want)
	}
	testwait.Eventually(t, "a pass at another leader", func() bool {
		got, err = list.pass(t, says)
		return err == nil && got.Compared
	})
	if len(got.Refused) > 0 {
		t.Errorf("the other leader refused %v", got.Refused)
	}
	for project, want := range map[string]string{"NEXT": "1 committed", "OPEN": "5 committed", "PRIV": "1 committed", "ZULU": "1 committed"} {
		if entry, err := list.kv.Get(project); err != nil || string(entry.Value()) != want {
			t.Errorf("the list holds %v for %s (%v), want %q", entry, project, err, want)
		}
	}
}
