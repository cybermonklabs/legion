package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func bucketMaxAge(t *testing.T, conn *natsgo.Conn) time.Duration {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	stream, err := js.Stream(testnats.Context(t), "KV_"+bus.CIStateBucket)
	if err != nil {
		t.Fatalf("read the CI bucket's stream: %v", err)
	}
	return stream.CachedInfo().Config.MaxAge
}

func verifyRequestStored(t *testing.T, kv bus.KeyValue, st State) time.Time {
	t.Helper()
	entry, err := kv.WatchHandle().Get(testnats.Context(t), verifyKey(st.Owner, st.Repo, st.Number, st.SHA))
	if err != nil {
		t.Fatalf("read the verify request of %s: %v", st.SHA, err)
	}
	return entry.Created()
}

func TestAListingForgetsARequestOlderThanTheBucketsMaxAge(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	st := writeVerifyRequest(t, openVerifyingStore(t, conn, verifyFake()), strings.Repeat("c", 40))
	requests := newVerifyWatch(t)
	kv := dispatchWriter(t, conn).store.kv()
	stored := verifyRequestStored(t, kv, st)
	now := stored
	requests.now = func() time.Time { return now }
	list := func() []contracts.CIVerifyRequest {
		t.Helper()
		listed, err := requests.list(testwait.Context(t), kv)
		if err != nil {
			t.Fatalf("list the requests: %v", err)
		}
		return listed
	}
	if listed := list(); len(listed) != 1 || listed[0].Head.SHA != st.SHA {
		t.Fatalf("the first listing answered %+v, want the request", listed)
	}

	maxAge := bucketMaxAge(t, conn)
	now = stored.Add(maxAge + time.Minute)
	if listed := list(); len(listed) != 0 {
		t.Fatalf("a listing past the bucket's MaxAge %v since the request was written answered %+v, want it forgotten", maxAge, listed)
	}
}

func TestALookupOfAVerifyRequestAnswersTheWatchsCopyAsItIsNow(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openVerifyingStore(t, conn, verifyFake())
	st := writeVerifyRequest(t, s, strings.Repeat("d", 40))
	head := st.head()
	writer := dispatchWriter(t, conn)
	lookup := func() (contracts.CIVerifyRequest, time.Time, bool) {
		t.Helper()
		request, written, held, err := writer.VerifyRequest(head)
		if err != nil {
			t.Fatalf("look up the head's request once the watch follows its bucket: %v", err)
		}
		return request, written, held
	}

	if request, _, held, err := writer.VerifyRequest(head); !errors.Is(err, errVerifyWatchDown) || held {
		t.Fatalf("the lookup before any listing answered %+v, held %v, error %v; want no request and %v", request, held, err, errVerifyWatchDown)
	}
	listed, err := writer.VerifyRequests(testwait.Context(t))
	if err != nil || len(listed) != 1 {
		t.Fatalf("the listing answered %+v (error %v), want the one request", listed, err)
	}
	request, written, held := lookup()
	if !held || request != listed[0] || written.IsZero() {
		t.Fatalf("the lookup after the listing answered %+v written at %v, held %v; want the request listed, %+v, at its write", request, written, held, listed[0])
	}

	rewritten, err := s.requestVerify(t.Context(), head, 2, "")
	if err != nil {
		t.Fatalf("write the request again: %v", err)
	}
	var rewrittenAt time.Time
	newest := testwait.Until(t, "a lookup of the request written again", func() (contracts.CIVerifyRequest, bool) {
		request, at, held := lookup()
		rewrittenAt = at
		return request, held && request.Revision == rewritten
	})
	if newest.Episode != 2 || newest.Stream != listed[0].Stream {
		t.Fatalf("the lookup of the request written again answered %+v, want episode 2 in the stream listed, %d", newest, listed[0].Stream)
	}
	if !rewrittenAt.After(written) {
		t.Fatalf("the lookup of the request written again answered its write at %v, want the later write, after the first at %v", rewrittenAt, written)
	}

	key := verifyKey(head.Owner, head.Repo, head.Number, head.SHA)
	if err := s.kv().Delete(key); err != nil {
		t.Fatalf("delete the request: %v", err)
	}
	testwait.Until(t, "a lookup that holds no request once its delete has reached the watch", func() (contracts.CIVerifyRequest, bool) {
		request, _, held := lookup()
		return request, !held
	})

	if _, err := s.requestVerify(t.Context(), head, 3, ""); err != nil {
		t.Fatalf("write a request of a new episode: %v", err)
	}
	testwait.Until(t, "a lookup of the new episode's request", func() (contracts.CIVerifyRequest, bool) {
		request, _, held := lookup()
		return request, held && request.Episode == 3
	})
	stored := verifyRequestStored(t, writer.store.kv(), st)
	writer.requests.now = func() time.Time { return stored.Add(bucketMaxAge(t, conn) + time.Minute) }
	if request, _, held := lookup(); held {
		t.Fatalf("the lookup of a request the bucket stored longer ago than its MaxAge answered %+v, want none", request)
	}
}

type afterVerifyDelete struct {
	jetstream.KeyValue
	after func()
}

func (kv afterVerifyDelete) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if err := kv.KeyValue.Delete(ctx, key, opts...); err != nil {
		return err
	}
	kv.after()
	return nil
}

func TestDoneVerifyingKeepsAReplacementCopiedBeforeItsDeleteReturns(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openVerifyingStore(t, conn, verifyFake())
	revision, err := store.requestVerify(t.Context(), verifyHead, 1, "old-claim")
	if err != nil {
		t.Fatalf("write the old claim's request: %v", err)
	}
	writer := dispatchWriter(t, conn)
	old := listedRequest(t, writer, revision)
	base := writer.store.kv()
	var fresh contracts.CIVerifyRequest
	wrapped := afterVerifyDelete{KeyValue: base.WatchHandle(), after: func() {
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("bind JetStream: %v", err)
		}
		if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
			t.Fatalf("delete the old request's bucket after its delete committed: %v", err)
		}
		testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{
			Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour,
		})
		kv, err := js.KeyValue(bus.CIStateBucket)
		if err != nil {
			t.Fatalf("bind the replacement bucket: %v", err)
		}
		for next := uint64(1); next < old.Revision; next++ {
			if _, err := kv.Put(fmt.Sprintf("pad.%d", next), []byte("{}")); err != nil {
				t.Fatalf("pad the replacement bucket before revision %d: %v", old.Revision, err)
			}
		}
		value, err := json.Marshal(verifyRequest{
			Kind: verifyKeyPrefix, Owner: verifyHead.Owner, Repo: verifyHead.Repo,
			Number: verifyHead.Number, SHA: verifyHead.SHA, Generation: old.Episode, ClaimID: "new-claim",
		})
		if err != nil {
			t.Fatalf("encode the new claim's request: %v", err)
		}
		repeated, err := kv.Put(verifyKey(verifyHead.Owner, verifyHead.Repo, verifyHead.Number, verifyHead.SHA), value)
		if err != nil || repeated != old.Revision {
			t.Fatalf("write the replacement request at revision %d: got %d (%v)", old.Revision, repeated, err)
		}
		if err := writer.requests.watcher.Rewatch(testwait.Context(t), conn); err != nil {
			t.Fatalf("refresh the process watch before the old delete returns: %v", err)
		}
		fresh = listedRequest(t, writer, repeated)
		if fresh.Stream == old.Stream || fresh.ClaimID == old.ClaimID || fresh.Revision != old.Revision {
			t.Fatalf("the replacement did not preserve only the numeric revision: old %+v, fresh %+v", old, fresh)
		}
	}}
	writer.store.kv = func() bus.KeyValue {
		return bus.NewKeyValue(base.Legacy(), wrapped, base.Streams())
	}

	if err := writer.DoneVerifying(t.Context(), old); err != nil {
		t.Fatalf("finish the old stream's committed request deletion: %v", err)
	}

	held, _, queued, err := writer.VerifyRequest(fresh.Head)
	if err != nil || !queued || held != fresh {
		t.Fatalf("the old deletion removed the new incarnation from the local watch: %+v, queued %v (%v), want %+v", held, queued, err, fresh)
	}
	entry, err := base.Get(verifyKey(fresh.Head.Owner, fresh.Head.Repo, fresh.Head.Number, fresh.Head.SHA))
	if err != nil || entry.Revision() != fresh.Revision {
		t.Fatalf("the replacement request no longer exists in storage: %v (%v), want revision %d", entry, err, fresh.Revision)
	}
	if requests, err := writer.VerifyRequests(testwait.Context(t)); err != nil || len(requests) != 1 || requests[0] != fresh {
		t.Fatalf("the replacement request is not queued for its own read: %+v (%v)", requests, err)
	}
}
