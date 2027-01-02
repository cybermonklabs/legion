package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAListOfSubjectsTakesNoAnswerToAnotherRequest(t *testing.T) {
	t.Parallel()
	const (
		info = "io.nats.jetstream.api.v1.stream_info_response"
		get  = "io.nats.jetstream.api.v1.stream_msg_get_response"
	)
	for name, row := range map[string]struct {
		answer string
		want   error
	}{
		"its own":                       {`{"type":"` + info + `","config":{"name":"S"},"state":{}}`, nil},
		"its own, without the stream":   {`{"type":"` + info + `","error":{"code":404,"err_code":10059}}`, nats.ErrStreamNotFound},
		"a message's, without a stream": {`{"type":"` + get + `","error":{"code":404,"err_code":10059}}`, ErrOtherAnswer},
		"another stream's":              {`{"type":"` + info + `","config":{"name":"OTHER"},"state":{}}`, ErrOtherAnswer},
		"a write's":                     {`{"stream":"S","seq":7}`, ErrOtherAnswer},
	} {
		if _, err := decodeSubjectsPage([]byte(row.answer), "S"); !errors.Is(err, row.want) || errors.Is(err, nats.ErrStreamNotFound) && row.want == ErrOtherAnswer {
			t.Errorf("%s: the list of S's subjects answered %v, want %v", name, err, row.want)
		}
	}
}

func TestTheStateOfABucketTakesNoAnswerAboutAnotherStream(t *testing.T) {
	t.Parallel()
	const asked, other = "kv_answer_asked", "kv_answer_other"
	uri, _ := leaderReadBucket(t, asked)
	leaderReadBucket(t, other)
	relay := testnats.StartUnansweredRelayOn(t, uri, jsAPI("STREAM.INFO", "KV_"+asked))
	client, err := Connect([]string{relay.URL()})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	misled, err := OpenKeyValue(ctx, client.Conn, client.JS(), asked)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	relay.Misdirect(0, math.MaxInt, jsAPI("STREAM.INFO", "KV_"+other))
	if state, err := misled.ReadStreamState(ctx); !errors.Is(err, ErrOtherAnswer) || !strings.Contains(err.Error(), "KV_"+other) {
		t.Fatalf("the read answered %+v, %v; want ErrOtherAnswer that names the other stream", state, err)
	}
}

func TestNoReadTakesTheAnswerAboutAnotherStream(t *testing.T) {
	t.Parallel()
	const asked, other = "kv_read_asked", "kv_read_other"
	uri, _ := leaderReadBucket(t, asked)
	leaderReadBucket(t, other)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("create %s: %v", Stream, err)
	}
	t.Cleanup(owner.Close)
	open := func(ctx context.Context, client *Client) error {
		_, err := OpenKeyValue(ctx, client.Conn, client.JS(), asked)
		return err
	}
	for name, row := range map[string]struct {
		stream string
		right  int
		read   func(ctx context.Context, client *Client) error
	}{
		"the open of a bucket":        {stream: "KV_" + asked, read: open},
		"the open of a second handle": {stream: "KV_" + asked, right: 1, read: open},
		"StreamInfo of the JetStream": {stream: Stream, read: func(ctx context.Context, client *Client) error {
			_, err := client.JS().StreamInfo(Stream, nats.Context(ctx))
			return err
		}},
		"StreamEpochFromLeader": {stream: Stream, read: func(ctx context.Context, client *Client) error {
			_, _, err := StreamEpochFromLeader(ctx, client.Conn, Stream)
			return err
		}},
		"CIStreamInfo": {stream: Stream, read: func(ctx context.Context, client *Client) error {
			_, err := client.CIStreamInfo(ctx, Stream)
			return err
		}},
		"readStreamState": {stream: Stream, read: func(ctx context.Context, client *Client) error {
			_, err := client.readStreamState(ctx)
			return err
		}},
		"ExpiryStream": {stream: Stream, read: func(ctx context.Context, client *Client) error {
			_, err := client.ExpiryStream(ctx)
			return err
		}},
		"ServedStreamConfig": {stream: Stream, read: func(ctx context.Context, client *Client) error {
			_, err := ServedStreamConfig(ctx, client.Conn, Stream)
			return err
		}},
		"readStreamServed": {stream: Stream, read: func(ctx context.Context, client *Client) error {
			_, err := readStreamServed(ctx, client.Conn, Stream)
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			relay := testnats.StartUnansweredRelayOn(t, uri, jsAPI("STREAM.INFO", row.stream))
			client := serverClient(t, relay.URL())
			ctx := testwait.Context(t)
			if err := row.read(ctx, client); err != nil {
				t.Fatalf("control: the read of %s: %v", row.stream, err)
			}
			relay.Misdirect(row.right, math.MaxInt, jsAPI("STREAM.INFO", "KV_"+other))
			if err := row.read(ctx, client); !errors.Is(err, ErrOtherAnswer) || !strings.Contains(err.Error(), other) {
				t.Fatalf("the read of %s, answered with KV_%s, ended with %v; want ErrOtherAnswer that names the other stream", row.stream, other, err)
			}
		})
	}
}

func TestNoReadTakesAnotherMessage(t *testing.T) {
	t.Parallel()
	const bucket, topic = "kv_message_asked", "notifications.agent.ses_asked"
	const starred, literal = "notifications.dispatch.agent.*.ses_asked", "notifications.dispatch.agent.>.ses_asked"
	uri, _ := leaderReadBucket(t, bucket)
	answers := testnats.Connect(t, uri)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(owner.Close)
	if _, err := owner.JS().Publish(literal, nil); err != nil {
		t.Fatalf("publish on %s: %v", literal, err)
	}
	type message struct {
		Subject  string    `json:"subject"`
		Sequence uint64    `json:"seq"`
		Time     time.Time `json:"time"`
	}
	key, anotherKey := subjectsPrefix(bucket)+"asked", subjectsPrefix(bucket)+"another"
	inBucket := func(read func(ctx context.Context, kv KeyValue) error) func(context.Context, *Client) error {
		return func(ctx context.Context, client *Client) error {
			kv, err := OpenKeyValue(ctx, client.Conn, client.JS(), bucket)
			if err != nil {
				return err
			}
			return read(ctx, kv)
		}
	}
	nextKey := inBucket(func(ctx context.Context, kv KeyValue) error {
		_, err := kv.NextFromLeader(ctx, "asked", 7)
		return err
	})
	next := func(ctx context.Context, client *Client) error {
		_, err := client.NextStoredMessage(ctx, topic, 7)
		return err
	}
	for name, row := range map[string]struct {
		stream, subject string
		answer          message
		read            func(ctx context.Context, client *Client) error
	}{
		"valueFromLeader, of another key": {"KV_" + bucket, key, message{Subject: anotherKey, Sequence: 7}, inBucket(func(ctx context.Context, kv KeyValue) error {
			_, err := kv.valueFromLeader(ctx, "asked", 0)
			return err
		})},
		"valueFromLeader, before the asked number": {"KV_" + bucket, key, message{Subject: key, Sequence: 6}, inBucket(func(ctx context.Context, kv KeyValue) error {
			_, err := kv.valueFromLeader(ctx, "asked", 7)
			return err
		})},
		"NextFromLeader, of another key":             {"KV_" + bucket, key, message{Subject: anotherKey, Sequence: 7}, nextKey},
		"NextFromLeader, before the asked number":    {"KV_" + bucket, key, message{Subject: key, Sequence: 6}, nextKey},
		"NextStoredMessage, of another subject":      {Stream, topic, message{Subject: topic + "_other", Sequence: 7}, next},
		"NextStoredMessage, before the asked number": {Stream, topic, message{Subject: topic, Sequence: 6}, next},
		"NextStoredMessage under a star, whose own message has a literal > there": {Stream, literal, message{Subject: literal + "_other", Sequence: 7}, func(ctx context.Context, client *Client) error {
			_, err := client.NextStoredMessage(ctx, starred, 7)
			return err
		}},
		"LastStoredSequence under a star, whose own message has a literal > there": {Stream, literal, message{Subject: literal + "_other", Sequence: 7}, func(ctx context.Context, client *Client) error {
			_, err := client.LastStoredSequence(ctx, starred)
			return err
		}},
		"LastStoredMessage, of another subject": {Stream, topic, message{Subject: topic + "_other", Sequence: 7}, func(ctx context.Context, client *Client) error {
			_, err := client.LastStoredMessage(ctx, topic)
			return err
		}},
		"FirstStoredAfter, not above the number": {Stream, topic, message{Subject: topic, Sequence: 6}, func(ctx context.Context, client *Client) error {
			_, _, err := client.FirstStoredAfter(ctx, 6, []string{topic})
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			relay := testnats.StartUnansweredRelayOn(t, uri, jsAPI("STREAM.MSG.GET", row.stream))
			client := serverClient(t, relay.URL())
			readAnsweredWith := func(answer message) error {
				t.Helper()
				answer.Time = time.Unix(1, 0)
				body, err := json.Marshal(map[string]message{"message": answer})
				if err != nil {
					t.Fatal(err)
				}
				answerer := nats.NewInbox()
				testnats.RespondOn(t, answers, answerer, string(body))
				relay.Misdirect(0, math.MaxInt, answerer)
				return row.read(testwait.Context(t), client)
			}
			if err := readAnsweredWith(message{Subject: row.subject, Sequence: 7}); err != nil {
				t.Fatalf("control: the read answered with its own message: %v", err)
			}
			if err := readAnsweredWith(row.answer); !errors.Is(err, ErrOtherAnswer) {
				t.Fatalf("the read for message 7 of %s, answered with %d of %s, ended with %v; want ErrOtherAnswer", row.subject, row.answer.Sequence, row.answer.Subject, err)
			}
		})
	}
}

func TestAMessageFromBeforeTheTimeIsPassedBy(t *testing.T) {
	t.Parallel()
	const topic = "notifications.agent.ses_passed_by"
	uri, ctx := testnats.URL(t), testwait.Context(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(owner.Close)
	var stored [2]StoredMessage
	for i := range stored {
		if _, err := owner.JS().Publish(topic, nil); err != nil {
			t.Fatalf("publish on %s: %v", topic, err)
		}
		if stored[i], err = owner.LastStoredMessage(ctx, topic); err != nil {
			t.Fatalf("read the newest message on %s: %v", topic, err)
		}
	}
	early, since := stored[0], stored[1].Time
	body, err := json.Marshal(map[string]any{"message": map[string]any{"subject": early.Subject, "seq": early.Sequence, "time": early.Time}})
	if err != nil {
		t.Fatal(err)
	}
	answerer := nats.NewInbox()
	testnats.RespondOn(t, testnats.Connect(t, uri), answerer, string(body))
	relay := testnats.StartUnansweredRelayOn(t, uri, jsAPI("STREAM.MSG.GET", Stream))
	client := serverClient(t, relay.URL())
	relay.Misdirect(0, 1, answerer)
	if got, err := client.FirstStoredMessageSince(ctx, topic, since); err != nil || got.Sequence != stored[1].Sequence {
		t.Fatalf("the first message since %s, after an answer with message %d of %s, is %d (%v); want %d", since, early.Sequence, early.Time, got.Sequence, err, stored[1].Sequence)
	}
}

func TestStoredKeysListsEveryKeyTheStreamHoldsAMessageOn(t *testing.T) {
	t.Parallel()
	const bucket = "kv_stored_keys"
	_, kv := leaderReadBucket(t, bucket)
	ctx := testwait.Context(t)
	_, legacy := testnats.LegacyKeys(bucket, "u")
	if _, err := kv.Legacy().Put(legacy, []byte("1")); err != nil {
		t.Fatalf("put the %d-byte legacy key: %v", len(legacy), err)
	}
	for _, key := range []string{"held", "deleted", "purged", "p.a", "p.b", "q.c"} {
		if _, err := kv.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	if err := kv.Delete("deleted"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := kv.Purge("purged"); err != nil {
		t.Fatalf("purge: %v", err)
	}
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		t.Fatalf("read the stream's state: %v", err)
	}
	through := state.LastSeq

	for _, row := range []struct {
		keys string
		want []string
	}{
		{keys: ">", want: []string{"deleted", "held", legacy, "p.a", "p.b", "purged", "q.c"}},
		{keys: "p.*", want: []string{"p.a", "p.b"}},
	} {
		keys, err := kv.StoredKeys(ctx, row.keys, through)
		if err != nil {
			t.Fatalf("StoredKeys(%s) through the stream's last sequence %d: %v", row.keys, through, err)
		}
		slices.Sort(keys)
		want := slices.Sorted(slices.Values(row.want))
		if !slices.Equal(keys, want) {
			t.Fatalf("StoredKeys(%s) = %v, want %v: every key under the pattern with a message, markers included", row.keys, keys, want)
		}
	}
	if _, err := kv.StoredKeys(ctx, ">", through+1); !errors.Is(err, ErrKeyListBehind) {
		t.Fatalf("StoredKeys through %d, past the stream's last sequence %d = %v, want %v", through+1, through, err, ErrKeyListBehind)
	}
}

func TestHeldEntriesLeavesOutAKeyWhoseNewestMessageIsAMarker(t *testing.T) {
	t.Parallel()
	const bucket = "kv_held_entries"
	_, kv := leaderReadBucket(t, bucket)
	ctx := testwait.Context(t)
	revision, err := kv.Put("held", []byte("value"))
	if err != nil {
		t.Fatalf("put held: %v", err)
	}
	for _, key := range []string{"deleted", "purged"} {
		if _, err := kv.Put(key, []byte("gone")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	if err := kv.Delete("deleted"); err != nil {
		t.Fatalf("delete deleted: %v", err)
	}
	if err := kv.Purge("purged"); err != nil {
		t.Fatalf("purge purged: %v", err)
	}
	want, err := kv.ReadStreamState(ctx)
	if err != nil {
		t.Fatalf("read the stream's state: %v", err)
	}
	listed, err := kv.StoredKeys(ctx, ">", want.LastSeq)
	slices.Sort(listed)
	if err != nil || !slices.Equal(listed, []string{"deleted", "held", "purged"}) {
		t.Fatalf("StoredKeys = %v, %v; want [deleted held purged], the markers' keys listed", listed, err)
	}

	held, err := kv.HeldEntries(ctx, ">")
	if err != nil {
		t.Fatalf("HeldEntries: %v", err)
	}
	state, entries := held.State, held.Entries
	if state.Name != want.Name || state.LastSeq != want.LastSeq {
		t.Errorf("HeldEntries read stream %s through %d, want %s through its last sequence %d", state.Name, state.LastSeq, want.Name, want.LastSeq)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, fmt.Sprintf("%s@%d=%q (%v)", entry.Key(), entry.Revision(), entry.Value(), entry.Operation()))
	}
	if len(entries) != 1 || entries[0].Key() != "held" || entries[0].Revision() != revision ||
		string(entries[0].Value()) != "value" || entries[0].Operation() != nats.KeyValuePut {
		t.Fatalf("HeldEntries = %v, want held alone, a put at revision %d of \"value\"", got, revision)
	}
}

// A bucket of more keys than one STREAM.INFO answer holds, 100,000 (JSMaxSubjectDetails), is
// listed whole by a real server, and not only when it holds still. The known-session bucket is
// sized for about 100,000 records over its 30 days, and its live sessions rewrite their records
// all the time, so its list pages while it is written to. Here one key is replaced between the
// first page and the second, so the stream's last sequence moves between them, and then the
// subject of the first key is purged between the first page and the second, which shifts every
// later subject back by one and would carry a page asked at the count of subjects taken so far
// one subject past the boundary. Each change is made inside the read of the list's second page,
// before that page is asked, so it falls between the two pages on every run. The scripted pages
// of TestStoredKeysListsEveryKeyTheStoreHoldsWhateverChangesBetweenItsPages never send a page's
// request to a server; this test does, so a request that left out its offset fails here.
func TestStoredKeysListsABucketPastOnePageWhileItChanges(t *testing.T) {
	t.Parallel()
	const bucket = "kv_stored_keys_pages"
	const count = 100_050
	_, kv := leaderReadBucket(t, bucket)
	ctx := testwait.Context(t)
	js := kv.Streams()
	prefix := subjectsPrefix(bucket)
	key := func(i int) string { return fmt.Sprintf("k%06d", i) }
	for i := range count {
		if _, err := js.PublishAsync(prefix+key(i), []byte("1")); err != nil {
			t.Fatalf("store key %d: %v", i, err)
		}
		if i%2000 == 1999 || i == count-1 {
			testwait.Receive(t, fmt.Sprintf("the stores up to key %d to be acknowledged", i), js.PublishAsyncComplete())
		}
	}
	stream, err := js.Stream(ctx, "KV_"+bucket)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("read the bucket's stream state: %v", err)
	}
	through := info.State.LastSeq
	holdsEvery := func(t *testing.T, keys []string, from int) {
		t.Helper()
		listed := map[string]bool{}
		for _, k := range keys {
			listed[k] = true
		}
		for i := from; i < count; i++ {
			if !listed[key(i)] {
				t.Fatalf("StoredKeys listed %d keys and not %s, which the bucket holds throughout", len(keys), key(i))
			}
		}
	}

	t.Run("while a key is replaced between pages", func(t *testing.T) {
		asks := 0
		keys, err := storedKeys(prefix, through, func(offset int) (subjectsPage, error) {
			if asks == 1 {
				if _, err := kv.Put(key(count-1), []byte("2")); err != nil {
					return subjectsPage{}, fmt.Errorf("replace %s: %w", key(count-1), err)
				}
			}
			asks++
			return kv.subjectsPageAt(ctx, ">", offset, anyPage)
		})
		if err != nil {
			t.Fatalf("StoredKeys of %d keys with one replaced after the first page = %v", count, err)
		}
		if asks < 2 {
			t.Fatalf("the list asked %d times, want a second page, asked after the replacement", asks)
		}
		holdsEvery(t, keys, 0)
	})

	t.Run("while a key before the page boundary is removed between pages", func(t *testing.T) {
		asks := 0
		keys, err := storedKeys(prefix, through, func(offset int) (subjectsPage, error) {
			if asks == 1 {
				if err := stream.Purge(ctx, jetstream.WithPurgeSubject(prefix+key(0))); err != nil {
					return subjectsPage{}, fmt.Errorf("purge %s: %w", key(0), err)
				}
			}
			asks++
			return kv.subjectsPageAt(ctx, ">", offset, anyPage)
		})
		if err != nil {
			t.Fatalf("StoredKeys of %d keys with the first one removed after the first page = %v", count, err)
		}
		holdsEvery(t, keys, 1)
		if asks < 3 {
			t.Fatalf("the list asked %d times, want a step back past the removed subject", asks)
		}
	})
}

func TestAListOfKeysGivesEachPageTheLimitOfABucketRead(t *testing.T) {
	t.Parallel()
	const bucket, limit = "scripted", time.Second
	for name, list := range map[string]func(KeyValue) ([]string, error){
		"StoredKeys":    func(kv KeyValue) ([]string, error) { return kv.StoredKeys(context.Background(), ">", 3) },
		"AllStoredKeys": func(kv KeyValue) ([]string, error) { return kv.AllStoredKeys(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := []string{"a", "b", "c", "d", "e"}
			_, url := testnats.StartConfig(t, "", nil, true)
			hub, err := nats.Connect(url)
			if err != nil {
				t.Fatalf("connect the server by hand: %v", err)
			}
			t.Cleanup(hub.Close)
			fake, store := clocktest.New(time.Now()), newPagedStore(t, subjectsPrefix(bucket), 2, want...)
			if _, err := hub.Subscribe(jsAPI("STREAM.INFO", "KV_"+bucket), func(request *nats.Msg) {
				var asked struct {
					Offset int `json:"offset"`
				}
				if err := json.Unmarshal(request.Data, &asked); err != nil {
					t.Errorf("read the request %s: %v", request.Data, err)
					return
				}
				fake.Advance(limit - time.Millisecond)
				page, err := store.read(asked.Offset)
				if err != nil {
					t.Errorf("read the page at %d: %v", asked.Offset, err)
					return
				}
				body, err := json.Marshal(page)
				if err != nil {
					t.Errorf("render the page at %d: %v", asked.Offset, err)
					return
				}
				_ = request.Respond(body)
			}); err != nil {
				t.Fatalf("answer the list by hand: %v", err)
			}
			if err := hub.Flush(); err != nil {
				t.Fatalf("flush the subscription: %v", err)
			}
			streams, err := jetstream.New(serverClient(t, url, WithClock(fake), WithBucketReadTimeout(limit)).Connection())
			if err != nil {
				t.Fatalf("open the jetstream context: %v", err)
			}
			keys, err := list(NewKeyValue(namedBucket{name: bucket}, nil, streams))
			if err != nil || !slices.Equal(keys, want) {
				t.Fatalf("the list whose pages each take just under the limit = %v, %v after %d pages; want %v", keys, err, store.asks, want)
			}
			if store.asks < 2 {
				t.Fatalf("the list took %d pages, want several", store.asks)
			}
		})
	}
}

func TestStoredKeysListsEveryKeyTheStoreHoldsWhateverChangesBetweenItsPages(t *testing.T) {
	t.Parallel()
	const prefix = "$KV.b."
	for _, row := range []struct {
		name   string
		before map[int]func(s *pagedStore)
		must   []string
	}{
		{name: "a store that does not change", must: []string{"a", "b", "c", "d", "e"}},
		{
			name:   "a key replaced between pages",
			before: map[int]func(s *pagedStore){1: func(s *pagedStore) { s.replace("a") }, 2: func(s *pagedStore) { s.replace("d") }},
			must:   []string{"a", "b", "c", "d", "e"},
		},
		{
			name:   "keys added before the page boundary",
			before: map[int]func(s *pagedStore){1: func(s *pagedStore) { s.put("0a"); s.put("0b") }},
			must:   []string{"a", "b", "c", "d", "e"},
		},
		{
			name:   "a key before the page boundary removed",
			before: map[int]func(s *pagedStore){1: func(s *pagedStore) { s.remove("a") }},
			must:   []string{"b", "c", "d", "e"},
		},
		{
			name:   "the last key taken removed",
			before: map[int]func(s *pagedStore){1: func(s *pagedStore) { s.remove("b") }},
			must:   []string{"a", "c", "d", "e"},
		},
		{
			name:   "a key removed before the boundary and one added after it",
			before: map[int]func(s *pagedStore){1: func(s *pagedStore) { s.remove("a"); s.put("f") }},
			must:   []string{"b", "c", "d", "e"},
		},
		{
			name:   "every key at or before the boundary removed",
			before: map[int]func(s *pagedStore){1: func(s *pagedStore) { s.remove("a"); s.remove("b") }},
			must:   []string{"c", "d", "e"},
		},
		{
			name:   "the store ends before the page asked",
			before: map[int]func(s *pagedStore){1: func(s *pagedStore) { s.remove("c"); s.remove("d"); s.remove("e") }},
			must:   []string{"a", "b"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			store := newPagedStore(t, prefix, 2, "a", "b", "c", "d", "e")
			store.before = row.before
			keys, err := storedKeys(prefix, 3, store.read)
			if err != nil {
				t.Fatalf("storedKeys = %v, %v; want every key the store holds throughout", keys, err)
			}
			for _, key := range row.must {
				if !slices.Contains(keys, key) {
					t.Fatalf("storedKeys = %v after %d asks, want %s, which the store holds at every ask", keys, store.asks, key)
				}
			}
			for _, key := range keys {
				if !store.ever[key] {
					t.Fatalf("storedKeys = %v, listing %s, which the store never held as a key", keys, key)
				}
			}
			if len(keys) != len(slices.Compact(slices.Sorted(slices.Values(keys)))) {
				t.Fatalf("storedKeys = %v, listing a key twice", keys)
			}
		})
	}

	pages := func(t *testing.T, byOffset map[int]answer) func(int) (subjectsPage, error) {
		return func(offset int) (subjectsPage, error) {
			scripted, ok := byOffset[offset]
			if !ok {
				return subjectsPage{}, fmt.Errorf("no page scripted at offset %d", offset)
			}
			return scripted.page(t, prefix), nil
		}
	}
	for _, row := range []struct {
		name  string
		pages map[int]answer
		want  []string
		fails error
	}{
		{
			name:  "one page",
			pages: map[int]answer{0: {total: 2, first: 1, last: 3, msgs: 3, subjects: []string{"a", "b"}}},
			want:  []string{"a", "b"},
		},
		{
			name:  "a page short of the end that lists one subject",
			pages: map[int]answer{0: {total: 3, first: 1, last: 3, msgs: 3, subjects: []string{"a"}}},
			fails: ErrIncompleteKeyList,
		},
		{
			name:  "a page from a copy behind the sequence asked for",
			pages: map[int]answer{0: {total: 1, first: 1, last: 2, msgs: 2, subjects: []string{"a"}}},
			fails: ErrKeyListBehind,
		},
		{
			name:  "a page from a member while the stream has no leader",
			pages: map[int]answer{0: {total: 1, first: 1, last: 3, msgs: 3, subjects: []string{"a"}, leaderless: true, others: []string{"n1", "n2", "n3"}}},
			fails: ErrKeyListBehind,
		},
		{
			name:  "a page from a member while another server leads",
			pages: map[int]answer{0: {total: 1, first: 1, last: 3, msgs: 3, subjects: []string{"a"}, leader: "n1", others: []string{"n1", "n3"}}},
			fails: ErrKeyListBehind,
		},
		{
			name:  "a page from the leader of a clustered stream",
			pages: map[int]answer{0: {total: 1, first: 1, last: 3, msgs: 3, subjects: []string{"a"}, leader: "n2", others: []string{"n1", "n3"}}},
			want:  []string{"a"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			keys, err := storedKeys(prefix, 3, pages(t, row.pages))
			if row.fails != nil {
				if !errors.Is(err, row.fails) {
					t.Fatalf("storedKeys = %v, %v; want %v", keys, err, row.fails)
				}
				return
			}
			slices.Sort(keys)
			if err != nil || !slices.Equal(keys, row.want) {
				t.Fatalf("storedKeys = %v, %v; want %v", keys, err, row.want)
			}
		})
	}
	outside := map[int]answer{0: {total: 1, first: 1, last: 1, msgs: 1}}
	outsidePage := func(offset int) (subjectsPage, error) {
		page, err := pages(t, outside)(offset)
		page.State.Subjects = map[string]uint64{"$KV.other.a": 1}
		return page, err
	}
	if _, err := storedKeys(prefix, 0, outsidePage); err == nil || !strings.Contains(err.Error(), "outside "+prefix) {
		t.Fatalf("storedKeys of a subject outside the filter = %v, want it refused", err)
	}
}

type pagedStore struct {
	t        *testing.T
	prefix   string
	pageSize int
	keys     map[string]bool
	ever     map[string]bool
	lastSeq  uint64
	asks     int
	before   map[int]func(s *pagedStore)
}

func newPagedStore(t *testing.T, prefix string, pageSize int, keys ...string) *pagedStore {
	s := &pagedStore{t: t, prefix: prefix, pageSize: pageSize, keys: map[string]bool{}, ever: map[string]bool{}, lastSeq: 3}
	for _, key := range keys {
		s.put(key)
	}
	return s
}

func (s *pagedStore) put(key string) {
	s.keys[key], s.ever[key] = true, true
	s.lastSeq++
}

func (s *pagedStore) replace(key string) { s.lastSeq++ }

func (s *pagedStore) remove(key string) { delete(s.keys, key) }

func (s *pagedStore) read(offset int) (subjectsPage, error) {
	if change := s.before[s.asks]; change != nil {
		change(s)
	}
	s.asks++
	if s.asks > 100 {
		s.t.Fatalf("the list asked the store more than 100 times")
	}
	sorted := slices.Sorted(maps.Keys(s.keys))
	start := min(offset, len(sorted))
	end := min(start+s.pageSize, len(sorted))
	return answer{total: len(sorted), first: 1, last: s.lastSeq, msgs: uint64(len(sorted)), subjects: sorted[start:end]}.page(s.t, s.prefix), nil
}

type answer struct {
	total             int
	first, last, msgs uint64
	subjects          []string
	leader            string
	leaderless        bool
	others            []string
}

func (a answer) page(t *testing.T, prefix string) subjectsPage {
	t.Helper()
	subjects := map[string]uint64{}
	for _, subject := range a.subjects {
		subjects[prefix+subject] = 1
	}
	cluster := map[string]any{"name": "c"}
	switch {
	case a.leaderless:
	case a.leader != "":
		cluster["leader"] = a.leader
	default:
		cluster["leader"] = "s1"
	}
	var peers []map[string]any
	for _, name := range a.others {
		peers = append(peers, map[string]any{"name": name, "current": true, "active": 1000000})
	}
	if peers != nil {
		cluster["replicas"] = peers
	}
	data, err := json.Marshal(map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_info_response",
		"config":  map[string]any{"name": "KV_scripted"},
		"total":   a.total,
		"state":   map[string]any{"first_seq": a.first, "last_seq": a.last, "messages": a.msgs, "subjects": subjects},
		"cluster": cluster,
	})
	if err != nil {
		t.Fatalf("render the scripted answer: %v", err)
	}
	page, err := decodeSubjectsPage(data, "KV_scripted")
	if err != nil {
		t.Fatalf("decode the scripted answer: %v", err)
	}
	return page
}
