package bus

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A newer nats-server can answer the read of a message that it cannot load with its store's error, and not
// with "no message found".
func TestLastGoodGoesByTheListWhereTheStoreFailsToReadAValue(t *testing.T) {
	t.Parallel()
	const (
		bucket = "kv_last_good_failed"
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
	made, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, History: 3, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := made.Create(key, []byte("good")); err != nil {
		t.Fatal(err)
	}
	failing := testnats.AnswerStoreFailure(t, client.Conn)
	crossed := 0
	lists := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.INFO."+stream, func(request []byte) ([]byte, error) {
		if crossed == 0 || !bytes.Contains(request, []byte(key)) {
			return request, nil
		}
		crossed--
		return bytes.Replace(request, []byte(key), []byte("group.rest"), 1), nil
	})
	relay := testnats.StartUnansweredRelayOn(t, lists.URL(), "$JS.API.STREAM.MSG.GET."+stream)
	read, err := Connect([]string{relay.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(read.Close)
	readJS, err := read.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := OpenKeyValue(t.Context(), read.Conn, readJS, bucket)
	if err != nil {
		t.Fatal(err)
	}
	good := func(e LeaderEntry) bool { return string(e.Value) == "good" }
	for failures, want := range map[int]error{1: nil, 2: nil, 4: ErrUnreadableSubject} {
		relay.Misdirect(0, failures, failing)
		got, _, err := kv.LastGood(testwait.Context(t), key, good)
		if !errors.Is(err, want) || (err == nil) != (want == nil) || (err == nil) != (string(got.Value) == "good") {
			t.Errorf("after %d failed reads LastGood = %+v, %v; want the error %v", failures, got, err, want)
		}
	}
	relay.Misdirect(0, 4, failing)
	if got, newest, err := kv.LastGood(testwait.Context(t), "group.rest", good); err != nil || got.Kind != LeaderAbsent || newest != 0 {
		t.Errorf("of a key that nobody wrote LastGood = %+v, %d, %v; want nothing", got, newest, err)
	}
	crossed = 1
	relay.Misdirect(0, 1, failing)
	if got, _, err := kv.LastGood(testwait.Context(t), key, good); err != nil || string(got.Value) != "good" {
		t.Errorf("after a failed read and a list of another key LastGood = %+v, %v; want the good value", got, err)
	}
}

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
		kind   LeaderKind
		value  string
		err    error
	}{
		"a key without a value":                 {},
		"the newest value is good":              {stored: []func(){good("good one"), good("good two")}, kind: LeaderPut, value: "good two"},
		"a good value under two answers":        {stored: []func(){good("good one"), failure, notFound}, kind: LeaderPut, value: "good one"},
		"the newest of two good values":         {stored: []func(){good("good one"), good("good two"), failure}, kind: LeaderPut, value: "good two"},
		"a delete marker":                       {stored: []func(){good("good one"), deleted, failure}, kind: LeaderPut, value: "good one"},
		"answers under a key that had no value": {stored: []func(){failure, notFound}},
		"as many answers as the bucket keeps":   {stored: []func(){good("good one"), failure, notFound, failure}, err: ErrNoGoodValue},
		"an answer that copies a good value":    {stored: []func(){good("good one"), copyOf("copied.value")}, kind: LeaderPut, value: "good one"},
		"an answer that copies a deletion":      {stored: []func(){good("good one"), copyOf("copied.deletion")}, kind: LeaderPut, value: "good one"},
		"an answer that hides its headers":      {stored: []func(){good("good one"), hidden("")}, kind: LeaderPut, value: "good one"},
		"a deletion that hides its headers":     {stored: []func(){good("good one"), hidden(kvOperationHeader + ": " + kvDeleteMarker + "\r\n")}, kind: LeaderPut, value: "good one"},
		"an answer without a header":            {stored: []func(){good("good one"), bare}, kind: LeaderPut, value: "good one"},
		"a put that names no revision":          {stored: []func(){good("good one"), plain}, kind: LeaderPut, value: "good one"},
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
			got, newest, err := kv.LastGood(testwait.Context(t), key, func(e LeaderEntry) bool { return strings.HasPrefix(string(e.Value), "good") })
			if got.Kind != c.kind || string(got.Value) != c.value || !errors.Is(err, c.err) {
				t.Errorf("LastGood = %+v, %v, want kind %d, value %q and error %v", got, err, c.kind, c.value, c.err)
			}
			if len(c.stored) > 0 && newest != stored {
				t.Errorf("LastGood says that the newest revision is %d, want %d", newest, stored)
			}
			if after := last(); after != stored {
				t.Errorf("LastGood wrote: the stream went from %d to %d", stored, after)
			}
		})
	}
}
