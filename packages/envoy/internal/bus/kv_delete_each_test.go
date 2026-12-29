package bus

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const eachKey = "ACME.reviewer"

type eachRig struct {
	*testing.T
	url    string
	bucket string
	js     nats.JetStreamContext
	kv     KeyValue

	mu    sync.Mutex
	asked []string
}

// newEachRig makes the stream by itself, since a bucket that the client library makes denies the delete of a message.
func newEachRig(t *testing.T, bucket string, change ...func(*nats.StreamConfig)) *eachRig {
	t.Helper()
	r := &eachRig{T: t, url: testnats.URL(t), bucket: bucket}
	client := r.connect(r.url)
	var err error
	if r.js, err = client.Conn.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	config := nats.StreamConfig{Name: "KV_" + bucket, Subjects: []string{"$KV." + bucket + ".>"}, Storage: nats.MemoryStorage, MaxMsgsPerSubject: 3}
	for _, change := range change {
		change(&config)
	}
	if _, err := r.js.AddStream(&config); err != nil {
		t.Fatal(err)
	}
	if r.kv, err = OpenKeyValue(t.Context(), client.Conn, r.js, bucket); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *eachRig) connect(url string) *Client {
	r.Helper()
	client, err := Connect([]string{url})
	if err != nil {
		r.Fatal(err)
	}
	r.Cleanup(client.Close)
	return client
}

// through is the bucket behind a relay that sees each call for it, and calls before with a delete's or a purge's.
func (r *eachRig) through(before func(call string, request []byte)) KeyValue {
	r.Helper()
	url := r.url
	for _, call := range []string{"STREAM.MSG.GET", "STREAM.MSG.DELETE", "STREAM.PURGE"} {
		url = testnats.StartPublishRewriteRelayOn(r.T, url, "$JS.API."+call+".KV_"+r.bucket, func(request []byte) ([]byte, error) {
			r.mu.Lock()
			var ask struct{ Seq uint64 }
			_ = json.Unmarshal(request, &ask)
			r.asked = append(r.asked, fmt.Sprintf("%s %d", strings.TrimPrefix(call, "STREAM."), ask.Seq))
			r.mu.Unlock()
			if before != nil {
				before(call, request)
			}
			return request, nil
		}).URL()
	}
	client := r.connect(url)
	js, err := client.Conn.JetStream(testnats.MaxWait(r.T))
	if err != nil {
		r.Fatal(err)
	}
	kv, err := OpenKeyValue(r.Context(), client.Conn, js, r.bucket)
	if err != nil {
		r.Fatal(err)
	}
	return kv
}

func (r *eachRig) calls(prefix string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(r.asked), func(call string) bool { return !strings.HasPrefix(call, prefix) })
}

// writes puts one value for each text over the last one, and gives their revisions.
func (r *eachRig) writes(key string, last uint64, texts ...string) []uint64 {
	r.Helper()
	revisions := make([]uint64, len(texts))
	for i, text := range texts {
		var err error
		if last, err = r.kv.UpdateWithin(testwait.Context(r.T), key, []byte(text), last); err != nil {
			r.Fatal(err)
		}
		revisions[i] = last
	}
	return revisions
}

func (r *eachRig) spoils(key string) {
	r.Helper()
	if _, err := r.js.PublishMsg(&nats.Msg{Subject: "$KV." + r.bucket + "." + key, Data: []byte("spoiled")}); err != nil {
		r.Fatal(err)
	}
}

func (r *eachRig) holds(key string, want ...string) {
	r.Helper()
	var got []string
	for from := uint64(1); ; {
		value, _, err := r.kv.valueFromLeader(testwait.Context(r.T), key, from)
		if err != nil {
			break
		}
		got, from = append(got, string(value.Value)), value.Revision+1
	}
	if !slices.Equal(got, want) {
		r.Errorf("%s holds %q, want %q", key, got, want)
	}
}

func TestEachValueOfAKeyIsDeletedByItsNumberTheOldestFirst(t *testing.T) {
	t.Parallel()
	r := newEachRig(t, "kv_each")
	r.writes("other", 0, "x")
	at := r.writes(eachKey, 0, "one", "two", "three")
	r.writes("other", 1, "y")
	deleted, err := r.through(nil).DeleteEach(testwait.Context(t), eachKey, at[2])
	if err != nil || !deleted {
		t.Fatalf("DeleteEach = %t (%v)", deleted, err)
	}
	r.holds(eachKey)
	r.holds("other", "x", "y")
	want := []string{fmt.Sprintf("MSG.DELETE %d", at[0]), fmt.Sprintf("MSG.DELETE %d", at[1]), fmt.Sprintf("MSG.DELETE %d", at[2])}
	if got := r.calls("MSG.DELETE"); !slices.Equal(got, want) {
		t.Errorf("the deletes are %q, want %q", got, want)
	}
	if purges := r.calls("PURGE"); len(purges) > 0 {
		t.Errorf("the stream is purged: %q", purges)
	}
	if again, err := r.kv.DeleteEach(testwait.Context(t), eachKey, at[2]); again || err != nil {
		t.Errorf("a second DeleteEach = %t (%v), want nothing deleted", again, err)
	}
	r.writes(eachKey, 0, "four")
	r.holds(eachKey, "four")
}

func TestADeleteOfEachValueKeepsANewerOne(t *testing.T) {
	t.Parallel()
	for name, deletes := range map[string]int{"before the first delete": 1, "before the last delete": 3} {
		t.Run(name, func(t *testing.T) {
			r := newEachRig(t, "kv_each_newer")
			at := r.writes(eachKey, 0, "one", "two", "three")
			seen := 0
			kv := r.through(func(call string, _ []byte) {
				if call != "STREAM.MSG.DELETE" {
					return
				}
				if seen++; seen == deletes {
					r.writes(eachKey, at[2], "newer")
				}
			})
			if deleted, err := kv.DeleteEach(testwait.Context(t), eachKey, at[2]); deleted || err != nil {
				t.Errorf("DeleteEach = %t (%v), want a key that still stands", deleted, err)
			}
			r.holds(eachKey, "newer")
		})
	}
}

// A value that a client did not write names none that it replaced, and one that was copied from another stream can
// name a number under which another key stands, or none.
func TestTheValuesThatNoneNamesAreDeletedByAPurge(t *testing.T) {
	t.Parallel()
	named := func(r *eachRig, text string, replaced uint64) uint64 {
		r.Helper()
		header := nats.Header{nats.ExpectedLastSubjSeqHdr: {fmt.Sprint(replaced)}, "Nats-Expected-Last-Subject-Sequence-Subject": {"$KV." + r.bucket + ".other"}}
		ack, err := r.js.PublishMsg(&nats.Msg{Subject: "$KV." + r.bucket + "." + eachKey, Header: header, Data: []byte(text)})
		if err != nil {
			r.Fatal(err)
		}
		return ack.Sequence
	}
	for name, store := range map[string]func(r *eachRig) uint64{
		"a spoiled one above good ones": func(r *eachRig) uint64 {
			at := r.writes(eachKey, 0, "one", "two")
			r.spoils(eachKey)
			return at[1] + 1
		},
		"a spoiled one below a good one": func(r *eachRig) uint64 {
			at := r.writes(eachKey, 0, "one")
			r.spoils(eachKey)
			return r.writes(eachKey, at[0]+1, "two")[0]
		},
		"the number of another key's value": func(r *eachRig) uint64 {
			r.writes(eachKey, 0, "one")
			other := r.writes("other", 0, "z")
			return named(r, "two", other[0])
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newEachRig(t, "kv_each_broken")
			newest := store(r)
			before := r.count("other")
			if deleted, err := r.through(nil).DeleteEach(testwait.Context(t), eachKey, newest); !deleted || err != nil {
				t.Errorf("DeleteEach = %t (%v)", deleted, err)
			}
			r.holds(eachKey)
			if after := r.count("other"); after != before {
				t.Errorf("another key has %d values, want its %d", after, before)
			}
			if len(r.calls("PURGE")) != 1 {
				t.Errorf("the calls are %q, want one purge", r.asked)
			}
		})
	}
}

func (r *eachRig) count(key string) int {
	r.Helper()
	listed, _, err := r.kv.valuesListed(testwait.Context(r.T), key)
	if err != nil {
		r.Fatal(err)
	}
	return listed
}

func TestRoomIsMadeOnlyInAFullKeyWhoseValuesAreKnown(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		store func(r *eachRig) uint64
		want  []string
	}{
		"a key without a value": {func(*eachRig) uint64 { return 0 }, nil},
		"two values":            {func(r *eachRig) uint64 { return r.writes(eachKey, 0, "one", "two")[1] }, []string{"one", "two"}},
		"three values":          {func(r *eachRig) uint64 { return r.writes(eachKey, 0, "one", "two", "three")[2] }, []string{"two", "three"}},
		"a spoiled one between them": {func(r *eachRig) uint64 {
			at := r.writes(eachKey, 0, "one")
			r.spoils(eachKey)
			return r.writes(eachKey, at[0]+1, "two")[0]
		}, []string{"one", "spoiled", "two"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newEachRig(t, "kv_room")
			if err := r.kv.MakeRoom(testwait.Context(t), eachKey, c.store(r), 3); err != nil {
				t.Fatal(err)
			}
			r.holds(eachKey, c.want...)
		})
	}
}

func TestADeleteOfAValueThatTheServerRefusesIsAnError(t *testing.T) {
	t.Parallel()
	r := newEachRig(t, "kv_each_refused", func(c *nats.StreamConfig) { c.DenyDelete = true })
	at := r.writes(eachKey, 0, "one", "two", "three")
	if deleted, err := r.kv.DeleteEach(testwait.Context(t), eachKey, at[2]); deleted || err == nil {
		t.Errorf("DeleteEach = %t (%v), want the refusal", deleted, err)
	}
	if err := r.kv.MakeRoom(testwait.Context(t), eachKey, at[2], 3); err == nil {
		t.Error("MakeRoom hides the refusal")
	}
	r.holds(eachKey, "one", "two", "three")
}
