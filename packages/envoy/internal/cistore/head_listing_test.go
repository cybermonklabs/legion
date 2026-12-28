package cistore

import (
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type headKeysCaller struct {
	name string
	call func() error
}

func settlerReader(t *testing.T, conn *natsgo.Conn) *Reader {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	reader, err := OpenReader(conn, js, WithSettlerLookup(), WithReaderClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the settler's reader: %v", err)
	}
	return reader
}

func headKeysCallers(t *testing.T, conn *natsgo.Conn, h head) []headKeysCaller {
	t.Helper()
	reader, writer, ctx := settlerReader(t, conn), dispatchWriter(t, conn), testwait.Context(t)
	return []headKeysCaller{
		{"Reader.Head", func() error {
			_, _, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha)
			return err
		}},
		{"Writer.CarriesHead", func() error {
			_, err := writer.CarriesHead(h.owner, h.repo, h.number, h.sha)
			return err
		}},
		{"Writer.HasRecord", func() error {
			_, _, err := writer.HasRecord(ctx, h.owner, h.repo, h.number, h.sha)
			return err
		}},
		{"Writer.recordOtherSpellings", func() error {
			return writer.recordOtherSpellings(ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head(), nil)
		}},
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
	callers := headKeysCallers(t, conn, h)
	creates := testnats.FollowConsumerCreates(t, conn, "KV_"+bus.CIStateBucket)
	for _, caller := range callers {
		if err := caller.call(); err != nil {
			t.Fatalf("%s: %v", caller.name, err)
		}
		if made := creates.Take(t); len(made) != 0 {
			t.Errorf("%s made %d consumers %+v, want none", caller.name, len(made), made)
		}
	}
}

// TestARecordThatIsGoneReadsAsMissingAndOneUnderAnotherSpellingIsFound: the bucket's stream still
// holds the marker of a deleted and of a purged record, so its leader lists the key; no read takes
// that key for a record, nor the record of another repository's pull request with the same number and
// commit. The control is a HasRecord that answers by the listed keys alone.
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
			reader, writer := settlerReader(t, conn), dispatchWriter(t, conn)
			ctx := testwait.Context(t)
			if state, held, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha); err != nil || held {
				t.Fatalf("Reader.Head = %+v, held %t (%v), want no record", state, held, err)
			}
			if exists, created, err := writer.HasRecord(ctx, h.owner, h.repo, h.number, h.sha); err != nil || exists || !created.IsZero() {
				t.Fatalf("HasRecord = %t at %s (%v), want no record", exists, created, err)
			}
			if carriage, err := writer.CarriesHead(h.owner, h.repo, h.number, h.sha); err != nil || carriage != (Carriage{}) {
				t.Fatalf("CarriesHead = %+v (%v), want nothing carried", carriage, err)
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
			if exists, _, err := writer.HasRecord(ctx, h.owner, h.repo, h.number, h.sha); err != nil || exists {
				t.Fatalf("HasRecord beside %s = %t (%v), want no record", elsewhere.key(), exists, err)
			}

			other := head{"Example-Org", h.repo, h.number, h.sha}
			if err := writer.recordOtherSpellings(ctx, State{Owner: other.owner, Repo: other.repo, Number: other.number, SHA: other.sha}.head(), nil); err != nil {
				t.Fatalf("recordOtherSpellings of %s beside the marker of %s: %v", other.key(), h.key(), err)
			}
			if err := record(store, other.check("lint", 903, "completed", "success", "2026-12-01T09:01:00Z")); err != nil {
				t.Fatalf("record %s: %v", other.key(), err)
			}
			entry, err := store.kv().WatchHandle().Get(ctx, other.key())
			if err != nil {
				t.Fatalf("read %s: %v", other.key(), err)
			}
			if state, held, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha); err != nil || !held || len(state.HeadRecords) != 1 || state.Checks["lint"].CheckRunID != 903 {
				t.Fatalf("Reader.Head beside the record of %s = %+v, held %t (%v), want that record alone", other.key(), state, held, err)
			}
			if exists, created, err := writer.HasRecord(ctx, h.owner, h.repo, h.number, h.sha); err != nil || !exists || !created.Equal(entry.Created()) {
				t.Fatalf("HasRecord beside the record of %s = %t at %s (%v), want one put at %s", other.key(), exists, created, err, entry.Created())
			}
		})
	}
}

func TestAnUnreadListingOfAHeadsKeysIsAnErrorOfEachCaller(t *testing.T) {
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
		callers := headKeysCallers(t, client.Connection(), h)
		grant.Grant(t, "_INBOX.>", "$JS.API.INFO")
		for _, caller := range callers {
			if err := caller.call(); !errors.Is(err, bus.ErrPublishDenied) {
				t.Errorf("%s over a listing the grant refuses = %v, want bus.ErrPublishDenied", caller.name, err)
			}
		}
	})
	t.Run("cut", func(t *testing.T) {
		r := newCILossRig(t)
		if err := record(r.store, h.check("build", 904, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
			t.Fatalf("record %s: %v", h.key(), err)
		}
		for _, caller := range headKeysCallers(t, r.conn, h) {
			requireLost(t, caller.name+" over a listing the drop cut", r.lose(t, ciStreamRead, caller.call))
			if err := caller.call(); err != nil {
				t.Errorf("%s made again once the connection was back: %v", caller.name, err)
			}
		}
	})
	t.Run("a listed key's read cut", func(t *testing.T) {
		r := newCILossRig(t)
		for _, spelling := range []head{h, {"Example-Org", h.repo, h.number, h.sha}} {
			if err := record(r.store, spelling.check("build", 907, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
				t.Fatalf("record %s: %v", spelling.key(), err)
			}
		}
		for _, caller := range headKeysCallers(t, r.conn, h) {
			requireLost(t, caller.name+" over a listed key whose read the drop cut", r.lose(t, ciLeaderRead, caller.call))
		}
	})
}

func TestReadRequestsAnswersTheRequestsInTheOrderOfTheirWrites(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	var asked []contracts.CIHead
	for _, number := range []string{"83", "81", "82"} {
		request := State{Owner: "example-org", Repo: "example-repo", Number: number, SHA: "7777777777777777777777777777777777777781"}.head()
		if written, err := store.requestRead(t.Context(), request); err != nil || !written {
			t.Fatalf("write the read request of #%s: %t (%v)", number, written, err)
		}
		asked = append(asked, request)
	}
	requests, err := dispatchWriter(t, conn).ReadRequests(testwait.Context(t))
	if err != nil {
		t.Fatalf("list the read requests: %v", err)
	}
	var listed []contracts.CIHead
	for _, request := range requests {
		listed = append(listed, request.Head)
	}
	if !slices.Equal(listed, asked) {
		t.Fatalf("ReadRequests answered %+v, want %+v, the oldest first", listed, asked)
	}
}

// TestAWatchThatEndsBeforeAKeyHidesNoRecordNoReadRequestAndNoMark: the first watch that a read makes
// delivers its end marker before the key the bucket holds, as a watch does that is made while a write
// replaces a message (TestARecordRewrittenWithoutPauseIsNeverReadAsMissing). Reader.Head makes none.
func TestAWatchThatEndsBeforeAKeyHidesNoRecordNoReadRequestAndNoMark(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn)
	h := head{"example-org", "example-repo", "74", "7777777777777777777777777777777777777774"}
	if err := record(store, h.check("build", 905, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
		t.Fatalf("record %s: %v", h.key(), err)
	}
	asked := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head()
	if _, err := store.requestRead(t.Context(), asked); err != nil {
		t.Fatalf("write the read request: %v", err)
	}
	writer := dispatchWriter(t, conn)
	base := writer.store.kv()
	watches := &kvwatchtest.EarlyWatches{KeyValue: base.WatchHandle()}
	writer.store.kv = func() bus.KeyValue { return bus.NewKeyValue(base.Legacy(), watches, base.Streams()) }
	ctx, now := testwait.Context(t), time.Now()

	reader := settlerReader(t, conn)
	reader.bucket = bus.NewKeyValue(base.Legacy(), watches, base.Streams())
	watches.End(0)
	if state, held, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha); err != nil || !held || state.Checks["build"].CheckRunID != 905 {
		t.Errorf("Reader.Head = %+v, held %t (%v), want the record of %s", state, held, err, h.key())
	}
	watches.End(0)
	if requests, err := writer.ReadRequests(ctx); err != nil || len(requests) != 1 || requests[0].Head != asked {
		t.Errorf("ReadRequests = %+v (%v), want the request of %s", requests, err, h.key())
	}
	if watches.Made() == 0 {
		t.Error("ReadRequests made no watch, so none ended early")
	}
	watches.End(0)
	if marks, err := writer.ReadMarks(ctx, now, now.Add(-time.Hour), MarksCursor{At: now}); err != nil || marks.Newest.IsZero() {
		t.Errorf("ReadMarks = %+v (%v), want the mark of %s", marks, err, h.key())
	}
	if watches.Made() == 0 {
		t.Error("ReadMarks made no watch, so none ended early")
	}
}
