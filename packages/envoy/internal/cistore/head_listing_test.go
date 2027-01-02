package cistore

import (
	"errors"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func settlerReader(t *testing.T, conn *natsgo.Conn) *Reader {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	reader, err := OpenReader(t.Context(), conn, js, WithSettlerLookup(), WithReaderClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the settler's reader: %v", err)
	}
	return reader
}

func headRead(t *testing.T, conn *natsgo.Conn, h head) func() error {
	t.Helper()
	reader, ctx := settlerReader(t, conn), testwait.Context(t)
	return func() error {
		_, _, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha)
		return err
	}
}

func TestNoReadOfAHeadsRecordsMakesAConsumer(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	h := head{"example-org", "example-repo", "71", "7777777777777777777777777777777777777771"}
	for _, spelling := range []head{h, {"Example-Org", h.repo, h.number, h.sha}} {
		if err := record(store, spelling.check("build", 901, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
			t.Fatalf("record %s: %v", spelling.key(), err)
		}
	}
	read := headRead(t, conn, h)
	creates := testnats.FollowConsumerCreates(t, conn, "KV_"+bus.CIStateBucket)
	if err := read(); err != nil {
		t.Fatalf("Reader.Head: %v", err)
	}
	if made := creates.Take(t); len(made) != 0 {
		t.Errorf("Reader.Head made %d consumers %+v, want none", len(made), made)
	}
}

// TestARecordThatIsGoneReadsAsMissingAndOneUnderAnotherSpellingIsFound: the bucket's stream still
// holds the marker of a deleted and of a purged record, so its leader lists the key; no read takes
// that key for a record, nor the record of another repository's pull request with the same number and
// commit.
func TestARecordThatIsGoneReadsAsMissingAndOneUnderAnotherSpellingIsFound(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "72", "7777777777777777777777777777777777777772"}
	removed := func(t *testing.T, remove func(kv jetstream.KeyValue) error) (*Store, *natsgo.Conn) {
		t.Helper()
		conn, cleanup := connectNATS(t)
		t.Cleanup(cleanup)
		store := openStore(t, conn)
		if err := record(store, h.check("build", 902, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
			t.Fatalf("record %s: %v", h.key(), err)
		}
		if err := remove(store.kv().WatchHandle()); err != nil {
			t.Fatalf("remove %s: %v", h.key(), err)
		}
		return store, conn
	}
	for _, row := range []struct {
		name           string
		gone           func(t *testing.T) (*Store, *natsgo.Conn)
		expiresEachPut bool
	}{
		{name: "deleted", gone: func(t *testing.T) (*Store, *natsgo.Conn) {
			return removed(t, func(kv jetstream.KeyValue) error { return kv.Delete(testnats.Context(t), h.key()) })
		}},
		{name: "purged", gone: func(t *testing.T) (*Store, *natsgo.Conn) {
			return removed(t, func(kv jetstream.KeyValue) error { return kv.Purge(testnats.Context(t), h.key()) })
		}},
		{name: "expired", gone: func(t *testing.T) (*Store, *natsgo.Conn) { return expiredHead(t, h, "completed", "success") }, expiresEachPut: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			store, conn := row.gone(t)
			reader, ctx := settlerReader(t, conn), testwait.Context(t)
			if state, held, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha); err != nil || held {
				t.Fatalf("Reader.Head = %+v, held %t (%v), want no record", state, held, err)
			}
			if row.expiresEachPut {
				return
			}

			elsewhere := head{h.owner, "another-repo", h.number, h.sha}
			if err := record(store, elsewhere.check("build", 906, "completed", "success", "2026-12-01T09:00:30Z")); err != nil {
				t.Fatalf("record %s: %v", elsewhere.key(), err)
			}
			if state, held, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha); err != nil || held {
				t.Fatalf("Reader.Head beside %s = %+v, held %t (%v), want no record", elsewhere.key(), state, held, err)
			}

			other := head{"Example-Org", h.repo, h.number, h.sha}
			if err := record(store, other.check("lint", 903, "completed", "success", "2026-12-01T09:01:00Z")); err != nil {
				t.Fatalf("record %s: %v", other.key(), err)
			}
			if state, held, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha); err != nil || !held || len(state.HeadRecords) != 1 || state.Checks["lint"].CheckRunID != 903 {
				t.Fatalf("Reader.Head beside the record of %s = %+v, held %t (%v), want that record alone", other.key(), state, held, err)
			}
		})
	}
}

func TestAnUnreadListingOfAHeadsKeysIsAnErrorOfItsRead(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "73", "7777777777777777777777777777777777777773"}
	t.Run("refused", func(t *testing.T) {
		seed, public := testnats.User(t)
		grant := testnats.StartNkeyGranted(t, public, ">")
		client, err := bus.Connect([]string{grant.URL}, bus.WithEnvironment(testnats.SeedOnly(seed)))
		if err != nil {
			t.Fatalf("connect the granted client: %v", err)
		}
		t.Cleanup(client.Close)
		ciBucketOn(t, client.Connection())
		read := headRead(t, client.Connection(), h)
		grant.Grant(t, "_INBOX.>", "$JS.API.INFO")
		if err := read(); !errors.Is(err, bus.ErrPublishDenied) {
			t.Errorf("Reader.Head over a listing the grant refuses = %v, want bus.ErrPublishDenied", err)
		}
	})
	t.Run("cut", func(t *testing.T) {
		r := newCILossRig(t)
		if err := record(r.store, h.check("build", 904, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
			t.Fatalf("record %s: %v", h.key(), err)
		}
		read := headRead(t, r.conn, h)
		requireLost(t, "Reader.Head over a listing the drop cut", r.lose(t, ciStreamRead, read))
		if err := read(); err != nil {
			t.Errorf("Reader.Head made again once the connection was back: %v", err)
		}
	})
	t.Run("a listed key's read cut", func(t *testing.T) {
		r := newCILossRig(t)
		for _, spelling := range []head{h, {"Example-Org", h.repo, h.number, h.sha}} {
			if err := record(r.store, spelling.check("build", 907, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
				t.Fatalf("record %s: %v", spelling.key(), err)
			}
		}
		requireLost(t, "Reader.Head over a listed key whose read the drop cut", r.lose(t, ciLeaderRead, headRead(t, r.conn, h)))
	})
}

func TestAReadListingAnswersTheRequestsInTheOrderOfTheirWrites(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	var asked []contracts.CIHead
	for _, number := range []string{"83", "81", "82"} {
		request := State{Owner: "example-org", Repo: "example-repo", Number: number, SHA: "7777777777777777777777777777777777777781"}.head()
		if _, _, err := store.requestRead(t.Context(), request, 0); err != nil {
			t.Fatalf("write the read request of #%s: %v", number, err)
		}
		asked = append(asked, request)
	}
	requests, err := newReadLister(t, conn, nil).list(testwait.Context(t))
	if err != nil {
		t.Fatalf("list the read requests: %v", err)
	}
	var listed []contracts.CIHead
	for _, request := range requests {
		listed = append(listed, request.Head)
	}
	if !slices.Equal(listed, asked) {
		t.Fatalf("the listing answered %+v, want %+v, the oldest first", listed, asked)
	}
}

func TestAWatchThatEndsBeforeAKeyHidesNoRecordAndNoReadRequest(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	h := head{"example-org", "example-repo", "74", "7777777777777777777777777777777777777774"}
	if err := record(store, h.check("build", 905, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
		t.Fatalf("record %s: %v", h.key(), err)
	}
	asked := askRead(t, store, h)
	var watches *kvwatchtest.EarlyWatches
	requests := newReadLister(t, conn, func(kv bus.KeyValue) bus.KeyValue {
		watches = &kvwatchtest.EarlyWatches{KeyValue: kv.WatchHandle()}
		return bus.NewKeyValue(kv.Legacy(), watches, kv.Streams())
	})
	ctx := testwait.Context(t)

	reader := settlerReader(t, conn)
	reader.bucket = requests.kv
	watches.End(0)
	if state, held, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha); err != nil || !held || state.Checks["build"].CheckRunID != 905 {
		t.Errorf("Reader.Head = %+v, held %t (%v), want the record of %s", state, held, err, h.key())
	}
	watches.End(0)
	if read, err := requests.list(ctx); err != nil || !sameReads(read, []contracts.CIReadRequest{asked}) {
		t.Errorf("the listing = %+v (%v), want the request of %s", read, err, h.key())
	}
	if watches.Made() == 0 {
		t.Error("the listing made no watch, so none ended early")
	}
}
