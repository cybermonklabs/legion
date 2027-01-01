package bus

import (
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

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
			got, newest, err := kv.LastGood(testwait.Context(t), key, func(value []byte) bool { return string(value[:min(4, len(value))]) == "good" })
			if got.Kind != c.kind || string(got.Value) != c.value || !errors.Is(err, c.err) {
				t.Errorf("LastGood = %+v, %v, want kind %d, value %q and error %v", got, err, c.kind, c.value, c.err)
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

func TestLastGoodGivesWhatItHasReadBesideAnError(t *testing.T) {
	t.Parallel()
	const (
		bucket  = "kv_last_good_cut"
		subject = "$KV." + bucket + ".group.small"
		passes  = ""
		fails   = "{"
		nothing = `{"seq":1,"next_by_subj":"$KV.` + bucket + `.nobody"}`
		spoiled = `{"seq":2,"next_by_subj":"` + subject + `"}`
	)
	direct, err := Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(direct.Close)
	js, err := direct.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureKeyValue(t.Context(), direct.Conn, js, &nats.KeyValueConfig{Bucket: bucket, History: 3, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	for _, message := range []*nats.Msg{
		{Subject: subject, Header: nats.Header{nats.ExpectedLastSubjSeqHdr: {"0"}}, Data: []byte("good")}, {Subject: subject}, {Subject: subject},
	} {
		if _, err := js.PublishMsg(message); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	var requests []string
	relay := testnats.StartPublishRewriteRelayOn(t, testnats.URL(t), "$JS.API.STREAM.>", func(request []byte) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(requests) == 0 {
			return request, nil
		}
		next := requests[0]
		requests = requests[1:]
		if next == passes {
			return request, nil
		}
		return []byte(next), nil
	})
	client, err := Connect([]string{relay.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	relayed, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := OpenKeyValue(t.Context(), client.Conn, relayed, bucket)
	if err != nil {
		t.Fatal(err)
	}
	firstWalk := []string{passes, passes, passes, passes, nothing}
	for name, c := range map[string]struct {
		requests []string
		err      error
	}{
		"the walk fails":                         {requests: []string{passes, passes, passes, fails}},
		"the newest value is refused then":       {requests: append(firstWalk[:5:5], fails)},
		"the values are not listed again":        {requests: append(firstWalk[:5:5], passes, fails)},
		"a listed value is not returned":         {requests: append(firstWalk[:5:5], passes, passes, nothing), err: ErrUnreadableSubject},
		"the second walk finds no good one left": {requests: append(firstWalk[:5:5], passes, passes, spoiled, spoiled, spoiled), err: ErrNoGoodValue},
	} {
		t.Run(name, func(t *testing.T) {
			mu.Lock()
			requests = c.requests
			mu.Unlock()
			got, _, err := kv.LastGood(testwait.Context(t), "group.small", func(value []byte) bool { return string(value) == "good" })
			if err == nil || c.err != nil && !errors.Is(err, c.err) || got.Kind != LeaderPut || string(got.Value) != "good" {
				t.Errorf("LastGood = %+v, %v, want the good value beside an error (%v)", got, err, c.err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(requests) > 0 {
				t.Errorf("LastGood ended %d requests before the one that this case is about", len(requests))
			}
		})
	}
}
