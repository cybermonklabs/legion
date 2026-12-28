package bus

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestLastGoodPassesOverWhatTheServerStored(t *testing.T) {
	t.Parallel()
	const (
		bucket = "kv_last_good"
		stream = "KV_" + bucket
		key    = "group.small"
	)
	client, err := Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, History: 3, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	last := func() uint64 {
		t.Helper()
		info, err := js.StreamInfo(stream)
		if err != nil {
			t.Fatal(err)
		}
		return info.State.LastSeq
	}
	put := func(key, value string, header nats.Header) {
		t.Helper()
		if _, err := js.PublishMsg(&nats.Msg{Subject: "$KV." + bucket + "." + key, Header: header, Data: []byte(value)}); err != nil {
			t.Fatal(err)
		}
	}
	answer := func(subject, request string) func() {
		return func() {
			t.Helper()
			before := last()
			if err := client.Conn.PublishRequest(subject, "$KV."+bucket+"."+key, []byte(request)); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "the server's answer to be stored", func() (uint64, bool) { now := last(); return now, now > before })
		}
	}
	copyOf := func(key string) func() {
		return answer("$JS.API.DIRECT.GET."+stream, `{"last_by_subj":"$KV.`+bucket+`.`+key+`"}`)
	}
	good := func(value string) func() { return func() { t.Helper(); put(key, value, nil) } }
	deleted := func() { t.Helper(); put(key, "", nats.Header{kvOperationHeader: {kvDeleteMarker}}) }
	failure, notFound := answer("$JS.API.STREAM.INFO.NOBODY", ""), copyOf("nobody")

	for name, c := range map[string]struct {
		stored []func()
		kind   LeaderKind
		value  string
		err    error
	}{
		"a key without a value":                  {},
		"the newest value is good":               {stored: []func(){good("good one"), good("good two")}, kind: LeaderPut, value: "good two"},
		"a good value under two answers":         {stored: []func(){good("good one"), failure, notFound}, kind: LeaderPut, value: "good one"},
		"the newest of two good values":          {stored: []func(){good("good one"), good("good two"), failure}, kind: LeaderPut, value: "good two"},
		"a deletion under an answer":             {stored: []func(){good("good one"), deleted, failure}, kind: LeaderMarker},
		"answers under a key that had no value":  {stored: []func(){failure, notFound}},
		"as many answers as the bucket keeps":    {stored: []func(){good("good one"), failure, notFound, failure}, err: ErrNoGoodValue},
		"an answer that copies a good value":     {stored: []func(){good("good one"), copyOf("copied.value")}, kind: LeaderPut, value: "good one"},
		"an answer that copies a deletion":       {stored: []func(){good("good one"), copyOf("copied.deletion")}, kind: LeaderPut, value: "good one"},
		"an answer that rolled up what was good": {stored: []func(){good("good one"), copyOf("copied.rollup")}, err: ErrNoGoodValue},
	} {
		t.Run(name, func(t *testing.T) {
			if err := js.PurgeStream(stream); err != nil {
				t.Fatal(err)
			}
			put("copied.value", "good other", nil)
			put("copied.deletion", "", nats.Header{kvOperationHeader: {kvDeleteMarker}})
			put("copied.rollup", "good other", nats.Header{nats.MsgRollup: {nats.MsgRollupSubject}})
			for _, store := range c.stored {
				store()
			}
			stored := last()
			got, spoiled, err := kv.LastGood(testwait.Context(t), key, func(value []byte) bool { return string(value[:min(4, len(value))]) == "good" })
			if got.Kind != c.kind || string(got.Value) != c.value || !errors.Is(err, c.err) {
				t.Errorf("LastGood = %+v, %v, want kind %d, value %q and error %v", got, err, c.kind, c.value, c.err)
			}
			if newest := append([]uint64{got.Revision}, spoiled...); err == nil && len(c.stored) > 0 && newest[len(spoiled)] != stored {
				t.Errorf("LastGood names %d as the last good revision and %d as spoiled, want %d at the end", got.Revision, spoiled, stored)
			}
			if after := last(); after != stored {
				t.Errorf("LastGood wrote: the stream went from %d to %d", stored, after)
			}
		})
	}
}

func TestTheNextLeaderReadRefusesAnAnswerForAnotherSubject(t *testing.T) {
	t.Parallel()
	const bucket = "kv_next_two_keys"
	uri, kv := leaderReadBucket(t, bucket)
	put(t, kv.Legacy(), "other")
	refusesOther(t, uri, bucket, "STREAM.MSG.GET", put(t, kv.Legacy(), "asked"), func(kv KeyValue) (uint64, error) {
		entry, err := kv.nextFromLeader(testwait.Context(t), "asked", 1)
		return entry.Revision, err
	})
}

func TestTheCountOfAKeysValuesRefusesAPageThatListsAnotherSubject(t *testing.T) {
	t.Parallel()
	const bucket = "kv_values_two_keys"
	uri, kv := leaderReadBucket(t, bucket)
	put(t, kv.Legacy(), "asked")
	put(t, kv.Legacy(), "other")
	refusesOther(t, uri, bucket, "STREAM.INFO", 1, func(kv KeyValue) (int, error) {
		listed, _, err := kv.valuesListed(testwait.Context(t), "asked")
		return listed, err
	})
}
