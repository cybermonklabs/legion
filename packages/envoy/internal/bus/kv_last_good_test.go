package bus

import (
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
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
	url := testnats.URL(t)
	client, err := Connect([]string{url})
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
	good := func(value string) func() {
		return func() {
			t.Helper()
			info, err := js.StreamInfo(stream, &nats.StreamInfoRequest{SubjectsFilter: "$KV." + bucket + "." + key})
			if err != nil {
				t.Fatal(err)
			}
			replaced := uint64(0)
			if len(info.State.Subjects) > 0 {
				replaced = last()
			}
			put(key, value, nats.Header{nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(replaced, 10)}})
		}
	}
	plain := func() { t.Helper(); put(key, "good plain", nil) }
	hidden := func(operation string) func() {
		return func() {
			t.Helper()
			before := last()
			block := fmt.Sprintf("NATS/1.0\r\n%s%s: %d\r\n%s: $KV.%s.%s\r\n\r\nAfter: the empty line\r\n\r\n",
				operation, nats.ExpectedLastSubjSeqHdr, before, jetstream.ExpectedLastSubjSeqSubjHeader, bucket, key)
			testnats.PublishHeaderBlock(t, url, "", "$KV."+bucket+".hidden", []byte(block), []byte("good other"))
			testwait.Until(t, "the raw message to be stored", func() (uint64, bool) { now := last(); return now, now > before })
			copyOf("hidden")()
		}
	}
	bare := answer("$JS.API.DIRECT.GET."+stream, `{"last_by_subj":"$KV.`+bucket+`.copied.value","no_hdr":true}`)
	deleted := func() { t.Helper(); put(key, "", nats.Header{kvOperationHeader: {kvDeleteMarker}}) }
	failure, notFound := answer("$JS.API.STREAM.INFO.NOBODY", ""), copyOf("nobody")

	for name, c := range map[string]struct {
		stored []func()
		value  string
		err    error
	}{
		"a key without a value":                 {},
		"the newest value is good":              {stored: []func(){good("good one"), good("good two")}, value: "good two"},
		"a good value under two answers":        {stored: []func(){good("good one"), failure, notFound}, value: "good one"},
		"the newest of two good values":         {stored: []func(){good("good one"), good("good two"), failure}, value: "good two"},
		"a delete marker":                       {stored: []func(){good("good one"), deleted, failure}, value: "good one"},
		"answers under a key that had no value": {stored: []func(){failure, notFound}},
		"as many answers as the bucket keeps":   {stored: []func(){good("good one"), failure, notFound, failure}, err: ErrNoGoodValue},
		"an answer that copies a good value":    {stored: []func(){good("good one"), copyOf("copied.value")}, value: "good one"},
		"an answer that copies a deletion":      {stored: []func(){good("good one"), copyOf("copied.deletion")}, value: "good one"},
		"an answer that hides its headers":      {stored: []func(){good("good one"), hidden("")}, value: "good one"},
		"a deletion that hides its headers":     {stored: []func(){good("good one"), hidden(kvOperationHeader + ": " + kvDeleteMarker + "\r\n")}, value: "good one"},
		"an answer without a header":            {stored: []func(){good("good one"), bare}, value: "good one"},
		"a put that names no revision":          {stored: []func(){good("good one"), plain}, value: "good one"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := js.PurgeStream(stream); err != nil {
				t.Fatal(err)
			}
			put("copied.value", "good other", nil)
			put("copied.deletion", "", nats.Header{kvOperationHeader: {kvDeleteMarker}})
			for _, store := range c.stored {
				store()
			}
			stored := last()
			got, newest, err := kv.LastGood(testwait.Context(t), key, func(value []byte) bool { return string(value[:min(4, len(value))]) == "good" })
			if (got.Revision > 0) != (c.value != "") || string(got.Value) != c.value || !errors.Is(err, c.err) {
				t.Errorf("LastGood = %+v, %v, want value %q and error %v", got, err, c.value, c.err)
			}
			if err == nil && len(c.stored) > 0 && newest != stored {
				t.Errorf("LastGood says that the newest revision is %d, want %d", newest, stored)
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
		value, _, err := kv.valueFromLeader(testwait.Context(t), "asked", 1)
		return value.Revision, err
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

// Not parallel: it installs the event log of the process.
func TestADeletionThatTheServerRefusesWritesItsLine(t *testing.T) {
	const bucket = "kv_refused_deletion"
	lines := eventlinetest.Install(t, eventline.Listener, "a", time.Hour)
	client, err := Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "KV_" + bucket, Subjects: []string{"$KV." + bucket + ".>"}, Storage: nats.MemoryStorage, MaxMsgsPerSubject: 1, DenyPurge: true}); err != nil {
		t.Fatal(err)
	}
	kv, err := OpenKeyValue(t.Context(), client.Conn, js, bucket)
	if err != nil {
		t.Fatal(err)
	}
	if deleted, err := kv.DeleteThrough(testwait.Context(t), "a", 1); deleted || err == nil {
		t.Fatalf("a deletion in a bucket that allows none = %t, %v", deleted, err)
	}
	found := testwait.Until(t, "the line of the refusal", func() ([]eventlinetest.APIError, bool) {
		found := lines.APIErrors(t)
		return found, len(found) > 0
	})
	if len(found) != 1 || found[0].Family != "STREAM.PURGE" {
		t.Errorf("the lines are %+v, want one of STREAM.PURGE", found)
	}
}
