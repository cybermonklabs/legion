package bus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openThrough(t *testing.T, url, bucket string) KeyValue {
	t.Helper()
	client, err := Connect([]string{url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := OpenKeyValue(t.Context(), client.Conn, js, bucket)
	if err != nil {
		t.Fatalf("open bucket %s: %v", bucket, err)
	}
	return kv
}

func TestAReadAsksOnceMoreAfterACrossedAnswer(t *testing.T) {
	t.Parallel()
	crossed, silent := fmt.Errorf("a read: %w", ErrCrossed), errors.New("no answer")
	for name, row := range map[string]struct {
		answers []error
		asks    int
		want    error
	}{
		"its own answer":                            {[]error{nil}, 1, nil},
		"another error":                             {[]error{silent}, 1, silent},
		"no stream at the first try":                {[]error{nats.ErrStreamNotFound}, 1, nats.ErrStreamNotFound},
		"a crossed answer, then its own":            {[]error{crossed, nil}, 2, nil},
		"a crossed answer, then none":               {[]error{crossed, silent}, 2, silent},
		"two crossed answers":                       {[]error{crossed, crossed}, 2, ErrCrossed},
		"a crossed answer, then no stream is there": {[]error{crossed, nats.ErrStreamNotFound}, 2, ErrCrossed},
	} {
		asks := 0
		got, err := AskTwice(func() (int, error) { asks++; return asks, row.answers[asks-1] })
		if !errors.Is(err, row.want) || asks != row.asks || err == nil && got != row.asks {
			t.Errorf("%s: %d, %v after %d tries; want %v after %d", name, got, err, asks, row.want, row.asks)
		}
	}
}

func TestACrossedAnswerForAnotherKeyIsNoAnswer(t *testing.T) {
	t.Parallel()
	const bucket, get, info = "kv_crossed_keys", "STREAM.MSG.GET", "STREAM.INFO"
	uri, stored := leaderReadBucket(t, bucket)
	put(t, stored.Legacy(), "other.a")
	asked := put(t, stored.Legacy(), "asked.a")
	revision := func(entry nats.KeyValueEntry, err error) (any, error) {
		if err != nil {
			return nil, err
		}
		return entry.Revision(), nil
	}
	for name, row := range map[string]struct {
		api  string
		want any
		read func(ctx context.Context, kv KeyValue) (any, error)
	}{
		"every key": {info, []string{"asked.a", "other.a"}, func(ctx context.Context, kv KeyValue) (any, error) {
			return kv.AllStoredKeys(ctx)
		}},
		"the newest message of a key": {get, asked, func(ctx context.Context, kv KeyValue) (any, error) {
			return revision(kv.NewestFromLeader(ctx, "asked.a"))
		}},
		"the newest value of a key": {get, asked, func(ctx context.Context, kv KeyValue) (any, error) {
			entry, err := kv.valueFromLeader(ctx, "asked.a", 0)
			return entry.Revision, err
		}},
		"the next value of a key": {get, asked, func(ctx context.Context, kv KeyValue) (any, error) {
			entry, err := kv.valueFromLeader(ctx, "asked.a", 1)
			return entry.Revision, err
		}},
		"the next message under a filter": {get, asked, func(ctx context.Context, kv KeyValue) (any, error) {
			return revision(kv.NextFromLeader(ctx, "asked.*", 1))
		}},
		"the last revision under a filter": {get, asked, func(ctx context.Context, kv KeyValue) (any, error) {
			return kv.LastRevisionFromLeader(ctx, "asked.*")
		}},
		"the count of a key's values": {info, 1, func(ctx context.Context, kv KeyValue) (any, error) {
			listed, _, err := kv.valuesListed(ctx, "asked.a")
			return listed, err
		}},
		"the keys under a filter": {info, []string{"asked.a"}, func(ctx context.Context, kv KeyValue) (any, error) {
			return kv.StoredKeys(ctx, "asked.*", 0)
		}},
	} {
		for others, fails := range map[int]error{1: nil, 2: ErrCrossed} {
			t.Run(fmt.Sprintf("%s, %d", name, others), func(t *testing.T) {
				left := others
				relay := testnats.StartPublishRewriteRelayOn(t, uri, jsAPI(row.api, "KV_"+bucket), func(request []byte) ([]byte, error) {
					ofAnother := bytes.Replace(request, []byte("asked."), []byte("other."), 1)
					ofAnother = bytes.Replace(ofAnother, []byte(bucket+`.\u003e`), []byte(bucket+".other.a"), 1)
					if left == 0 || bytes.Equal(ofAnother, request) {
						return request, nil
					}
					left--
					return ofAnother, nil
				})
				got, err := row.read(testwait.Context(t), openThrough(t, relay.URL(), bucket))
				if !errors.Is(err, fails) || errors.Is(err, nats.ErrKeyNotFound) || err == nil && !reflect.DeepEqual(got, row.want) {
					t.Errorf("after %d answers for another key the read gives %v, %v; want %v, %v", others, got, err, row.want, fails)
				}
			})
		}
	}
}

func TestACrossedAnswerOfAnotherStreamIsNoEmptyOne(t *testing.T) {
	t.Parallel()
	const bucket, empty = "kv_crossed_stream", "kv_crossed_empty"
	uri, stored := leaderReadBucket(t, bucket)
	leaderReadBucketAt(t, uri, empty)
	asked := put(t, stored.Legacy(), "asked.a")
	subject := subjectsPrefix(bucket) + "asked.a"
	for name, row := range map[string]struct {
		want any
		read func(ctx context.Context, kv KeyValue) (any, error)
	}{
		"the keys under a filter": {[]string{"asked.a"}, func(ctx context.Context, kv KeyValue) (any, error) {
			return kv.StoredKeys(ctx, "asked.*", 0)
		}},
		"the count of a key's values": {1, func(ctx context.Context, kv KeyValue) (any, error) {
			listed, _, err := kv.valuesListed(ctx, "asked.a")
			return listed, err
		}},
		"the last sequence": {asked, func(ctx context.Context, kv KeyValue) (any, error) {
			state, err := kv.ReadStreamState(ctx)
			return state.LastSeq, err
		}},
		"whether a subject is listed": {SubjectRead{Listed: true, Seq: asked}, func(ctx context.Context, kv KeyValue) (any, error) {
			return ReadSubject(ctx, JetStreamAPI{Requests: kv.Conn()}, "KV_"+bucket, subject, guardWriter)
		}},
		"the subjects under a filter": {[]string{subject}, func(ctx context.Context, kv KeyValue) (any, error) {
			return ListSubjects(ctx, JetStreamAPI{Requests: kv.Conn()}, "KV_"+bucket, subjectsPrefix(bucket)+">")
		}},
	} {
		for others, fails := range map[int]error{1: nil, 2: ErrCrossed} {
			t.Run(fmt.Sprintf("%s, %d", name, others), func(t *testing.T) {
				relay := testnats.StartUnansweredRelayOn(t, uri, jsAPI("STREAM.INFO", "KV_"+bucket))
				kv := openThrough(t, relay.URL(), bucket)
				relay.Misdirect(0, others, jsAPI("STREAM.INFO", "KV_"+empty))
				got, err := row.read(testwait.Context(t), kv)
				if !errors.Is(err, fails) || BucketMissing(err) || err == nil && !reflect.DeepEqual(got, row.want) || relay.Sent() != 2 {
					t.Errorf("after %d answers of another stream the read gives %v, %v in %d requests; want %v, %v in 2", others, got, err, relay.Sent(), row.want, fails)
				}
			})
		}
	}
}

func TestACrossedAnswerBelowTheAskedRevisionIsNoAnswer(t *testing.T) {
	t.Parallel()
	const bucket = "kv_crossed_revision"
	uri := testnats.URL(t)
	js, err := testnats.Connect(t, uri).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	stored, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, History: 3, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create bucket %s: %v", bucket, err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	first, err := stored.Create("asked", []byte("v1"))
	if err != nil {
		t.Fatalf("create asked: %v", err)
	}
	asked, err := stored.Update("asked", []byte("v2"), first)
	if err != nil {
		t.Fatalf("update asked: %v", err)
	}
	spoiled := put(t, stored, "asked")
	for name, row := range map[string]struct {
		want []uint64
		read func(ctx context.Context, kv KeyValue) ([]uint64, error)
	}{
		"the next message under a filter": {[]uint64{asked}, func(ctx context.Context, kv KeyValue) ([]uint64, error) {
			entry, err := kv.NextFromLeader(ctx, "asked", asked)
			if err != nil {
				return nil, err
			}
			return []uint64{entry.Revision()}, nil
		}},
		"the next value of a key": {[]uint64{asked}, func(ctx context.Context, kv KeyValue) ([]uint64, error) {
			entry, err := kv.valueFromLeader(ctx, "asked", asked)
			return []uint64{entry.Revision}, err
		}},
		"the last good value and the newest": {[]uint64{asked, spoiled}, func(ctx context.Context, kv KeyValue) ([]uint64, error) {
			last, newest, err := kv.LastGood(ctx, "asked", func([]byte) bool { return true })
			return []uint64{last.Revision, newest}, err
		}},
		"the next value of a stream": {[]uint64{asked}, func(ctx context.Context, kv KeyValue) ([]uint64, error) {
			value, err := NextValue(ctx, JetStreamAPI{Requests: kv.Conn()}, "KV_"+bucket, subjectsPrefix(bucket)+"asked", asked)
			return []uint64{value.Seq}, err
		}},
	} {
		for others, fails := range map[int]error{1: nil, 2: ErrCrossed} {
			t.Run(fmt.Sprintf("%s, %d", name, others), func(t *testing.T) {
				var left atomic.Int32
				left.Store(int32(others))
				from := fmt.Appendf(nil, `"seq":%d,`, asked)
				relay := testnats.StartPublishRewriteRelayOn(t, uri, jsAPI("STREAM.MSG.GET", "KV_"+bucket), func(request []byte) ([]byte, error) {
					if left.Load() == 0 || !bytes.Contains(request, from) {
						return request, nil
					}
					left.Add(-1)
					return bytes.Replace(request, from, fmt.Appendf(nil, `"seq":%d,`, first), 1), nil
				})
				got, err := row.read(testwait.Context(t), openThrough(t, relay.URL(), bucket))
				if !errors.Is(err, fails) || err == nil && !slices.Equal(got, row.want) || left.Load() != 0 {
					t.Errorf("after %d answers of revision %d the read from revision %d on gives %v, %v; want %v, %v", others, first, asked, got, err, row.want, fails)
				}
			})
		}
	}
}
