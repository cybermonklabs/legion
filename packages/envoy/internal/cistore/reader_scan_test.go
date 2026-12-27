package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func readerScanBarrier(t *testing.T, sender, observer *natsgo.Conn, creates *testnats.ConsumerCreates) {
	t.Helper()
	marker := natsgo.NewInbox()
	arrived, err := observer.SubscribeSync(marker)
	if err != nil {
		t.Fatal(err)
	}
	defer arrived.Unsubscribe()
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := sender.Publish(marker, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := arrived.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if got := creates.Take(t); len(got) != 0 {
		t.Fatalf("settler read constructed temporary consumers: %+v", got)
	}
}

func TestSettlerReaderNeedsNoConsumerPermissionAndKeepsRevisionOrder(t *testing.T) {
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: append(natsgrant.KVRead(bus.CIStateBucket), "_INBOX.>")},
		Subscribe: testnats.GrantRules{Allow: []string{"_INBOX.>"}},
	}})
	admin := testnats.Connect(t, granted.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Storage: natsgo.MemoryStorage, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := testnats.AwaitConnectSeed(t, granted.URL(), seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	readerJS, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReader(conn, readerJS, WithSettlerLookup())
	if err != nil {
		t.Fatal(err)
	}
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	spelling := []string{"acme", "aCme", "Acme"}
	ids := []string{"first-id", "second-id", ""}
	for i, owner := range spelling {
		state := State{Owner: owner, Repo: "Widgets", Number: "9", SHA: sha, RepositoryID: ids[i], RepositoryNodeID: ids[i] + "-node"}
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Put(Key(owner, "Widgets", "9", sha), raw); err != nil {
			t.Fatal(err)
		}
	}
	creates := testnats.FollowConsumerCreates(t, admin, "KV_"+bus.CIStateBucket)
	state, present, err := reader.Head(testwait.Context(t), "ACME", "widgets", "9", sha)
	if err != nil || !present || state.RepositoryID != "first-id" {
		t.Fatalf("reader = present %t, %+v, %v; want first revision fallback", present, state, err)
	}
	var got []string
	for _, record := range state.HeadRecords {
		got = append(got, record.Owner)
	}
	if !slices.Equal(got, spelling) {
		t.Fatalf("HeadRecords owners=%v, want revision order %v", got, spelling)
	}
	readerScanBarrier(t, conn, admin, creates)
	for i, marker := range []string{"deleted", "purged", "expired"} {
		key := Key("acme", "widgets", fmt.Sprint(i+10), sha)
		if _, err := kv.Put(key, []byte("not a CI record")); err != nil {
			t.Fatal(err)
		}
		switch marker {
		case "deleted":
			err = kv.Delete(key)
		case "purged":
			err = kv.Purge(key)
		case "expired":
			_, err = js.PublishMsg(&natsgo.Msg{Subject: testnats.KVSubject(bus.CIStateBucket, key), Header: natsgo.Header{jetstream.MarkerReasonHeader: []string{"MaxAge"}}})
		}
		if err != nil {
			t.Fatal(err)
		}
		cold, err := OpenReader(conn, readerJS, WithSettlerLookup())
		if err != nil {
			t.Fatal(err)
		}
		if _, present, err := cold.Head(testwait.Context(t), "acme", "widgets", fmt.Sprint(i+10), sha); err != nil || present {
			t.Fatalf("%s cold reader: present %t, err %v; want absent", marker, present, err)
		}
		if age := cold.maxAge.Load(); age != 0 {
			t.Fatalf("%s cold absence read MaxAge=%d", marker, age)
		}
	}
	readerScanBarrier(t, conn, admin, creates)
	for _, owner := range []string{"aCme", "Acme"} {
		if _, err := kv.Put(Key(owner, "widgets", "20", sha), []byte("not a CI record")); err != nil {
			t.Fatal(err)
		}
	}
	if _, present, err := reader.Head(testwait.Context(t), "acme", "widgets", "20", sha); present || err == nil || !strings.Contains(err.Error(), "under "+Key("aCme", "widgets", "20", sha)+":") {
		t.Fatalf("ordered decode failure: present %t, error %v; want the first stored revision's key", present, err)
	}
	readerScanBarrier(t, conn, admin, creates)
	requests, err := admin.SubscribeSync("$JS.API.>")
	if err != nil {
		t.Fatal(err)
	}
	defer requests.Unsubscribe()
	if err := admin.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, number := range []string{":", "\t", strings.Repeat("x", 5000)} {
		if _, present, err := reader.Head(testwait.Context(t), "acme", "widgets", number, sha); present || !errors.Is(err, bus.ErrRefused) {
			t.Fatalf("invalid %d-byte head: present %t, error %v; want a local refusal", len(number), present, err)
		}
	}
	readerScanBarrier(t, conn, admin, creates)
	if pending, _, err := requests.Pending(); err != nil || pending != 0 {
		t.Fatalf("invalid-head preflight sent %d JetStream requests (%v); want none", pending, err)
	}
}

func TestSettlerReaderListEndsOnItsClockOrCallerWithoutAConsumer(t *testing.T) {
	for _, end := range []string{"reader-clock", "caller"} {
		t.Run(end, func(t *testing.T) {
			rig := newBoundRig(t)
			reader := &Reader{bucket: rig.writer.store.kv(), settler: true, clock: rig.fake}
			observer := rig.listener.watcher.KV().Conn()
			creates := testnats.FollowConsumerCreates(t, observer, "KV_"+bus.CIStateBucket)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			held := rig.proxy.Withhold(ciStreamRead, `"subjects_filter"`)
			defer held.Release()
			result := make(chan error, 1)
			go func() {
				_, present, err := reader.Head(ctx, "acme", "widgets", "9", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
				if present {
					err = errors.New("unread list returned present")
				}
				result <- err
			}()
			testwait.Receive(t, "filtered list request to reach transport", held.Held())
			if end == "caller" {
				cancel()
			} else {
				if armed := rig.armed(); !slices.Equal(armed, []time.Duration{RecordWait}) {
					t.Fatalf("reader armed %v, want its scan RecordWait", armed)
				}
				rig.fake.Advance(RecordWait - time.Nanosecond)
				select {
				case err := <-result:
					t.Fatalf("list ended early: %v", err)
				default:
				}
				rig.fake.Advance(time.Nanosecond)
			}
			err := testwait.Receive(t, "reader scan to answer its end", result)
			want := context.DeadlineExceeded
			if end == "caller" {
				want = context.Canceled
			}
			if !errors.Is(err, want) {
				t.Fatalf("%s returned %v, want %v", end, err, want)
			}
			held.Release()
			readerScanBarrier(t, rig.conn, observer, creates)
		})
	}
}

func TestSettlerReaderReadsAListedKeyAsItStandsAtTheLeader(t *testing.T) {
	h := head{"acme", "widgets", "9", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	for _, row := range []struct {
		name    string
		change  func(t *testing.T, rig *boundRig)
		present bool
	}{
		{"a later record", func(t *testing.T, rig *boundRig) {
			rig.put(h, func(st *State) {
				check := st.Checks["build"]
				check.CheckRunID = 802
				st.Checks["build"] = check
			})
		}, true},
		{"a deleted key", func(t *testing.T, rig *boundRig) {
			if err := rig.listener.watcher.KV().WatchHandle().Delete(testnats.Context(t), h.key()); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newBoundRig(t)
			rig.put(h, nil)
			reader := &Reader{bucket: rig.writer.store.kv(), settler: true, clock: rig.fake}
			held := rig.proxy.Withhold(ciLeaderRead, h.key())
			defer held.Release()
			type answer struct {
				state   State
				present bool
				err     error
			}
			answered := make(chan answer, 1)
			go func() {
				state, present, err := reader.Head(testwait.Context(t), "Acme", "Widgets", h.number, h.sha)
				answered <- answer{state, present, err}
			}()
			testwait.Receive(t, "the listed key's leader read to be held", held.Held())
			rig.fake.Advance(RecordWait)
			row.change(t, rig)
			held.Release()
			got := testwait.Receive(t, "the reader to answer after the change", answered)
			if got.err != nil || got.present != row.present || row.present && got.state.Checks["build"].CheckRunID != 802 {
				t.Fatalf("the reader answered present %t, run %d, %v; want present %t from the key as it stands", got.present, got.state.Checks["build"].CheckRunID, got.err, row.present)
			}
		})
	}
}

func TestSettlerReaderDoesNotReturnPartialDataAfterALeaderReadFails(t *testing.T) {
	rig := newBoundRig(t)
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	rig.put(head{"Acme", "widgets", "9", sha}, nil)
	lower := head{"acme", "widgets", "9", sha}
	rig.put(lower, nil)
	reader := &Reader{bucket: rig.writer.store.kv(), settler: true, clock: rig.fake}
	held := rig.proxy.Withhold(ciLeaderRead, lower.key())
	defer held.Release()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	type answer struct {
		state   State
		present bool
		err     error
	}
	answered := make(chan answer, 1)
	go func() {
		state, present, err := reader.Head(ctx, "ACME", "widgets", "9", sha)
		answered <- answer{state, present, err}
	}()
	testwait.Receive(t, "the second spelling's leader read to be held", held.Held())
	cancel()
	got := testwait.Receive(t, "the failed read to discard the first spelling", answered)
	if got.present || !errors.Is(got.err, context.Canceled) || got.state.Owner != "" || len(got.state.HeadRecords) != 0 {
		t.Fatalf("failed second read returned present %t, %+v, %v; want no partial data and context.Canceled", got.present, got.state, got.err)
	}
}

func TestSettlerReaderDoesNotReturnPartialDataAfterALeaderRefusal(t *testing.T) {
	rig := newBoundRig(t)
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	rig.put(head{"Acme", "widgets", "9", sha}, nil)
	lower := head{"acme", "widgets", "9", sha}
	rig.put(lower, nil)
	base := rig.writer.store.kv()
	refused := errors.New("the second leader read was refused")
	wrapped := &afterLeaderKV{KeyValue: base.Legacy(), leader: base, failure: func(key string) error {
		if key == lower.key() {
			return refused
		}
		return nil
	}}
	reader := &Reader{bucket: bus.NewKeyValue(wrapped, base.WatchHandle(), base.Streams()), settler: true, clock: rig.fake}
	state, present, err := reader.Head(testwait.Context(t), "ACME", "widgets", "9", sha)
	if present || !errors.Is(err, refused) || state.Owner != "" || len(state.HeadRecords) != 0 {
		t.Fatalf("refused second read returned present %t, %+v, %v; want no partial data and the leader refusal", present, state, err)
	}
}

func TestSettlerReaderListReportsConnectionLossBeforeReconnect(t *testing.T) {
	rig := newCILossRig(t)
	js, err := rig.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReader(rig.conn, js, WithSettlerLookup(), WithReaderClock(clocktest.TimeoutsAtGiveUp(t, rig.store.clock)))
	if err != nil {
		t.Fatal(err)
	}
	observer := rig.store.watcher.KV().Conn()
	creates := testnats.FollowConsumerCreates(t, observer, "KV_"+bus.CIStateBucket)
	err = rig.lose(t, ciStreamRead, func() error {
		_, present, err := reader.Head(rig.ctx, "acme", "widgets", "9", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		if present {
			return errors.New("lost list returned present")
		}
		return err
	})
	requireLost(t, "settler reader list", err)
	if _, present, err := reader.Head(testwait.Context(t), "acme", "widgets", "9", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); err != nil || present {
		t.Fatalf("recovered absent read: present %t, error %v", present, err)
	}
	readerScanBarrier(t, rig.conn, observer, creates)
}
