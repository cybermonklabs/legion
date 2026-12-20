package bus

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

// bankCounts is every count bank holds, each under a key naming its counter and its labels: "A
// family origin caller" for an attempt, "R family origin caller code" for an answer, "F family
// caller cause" for a proved raw refusal and "O caller kind outcome code" for an operation's
// outcome.
func bankCounts(bank *JetStreamAPIBank) map[string]uint64 {
	c := bank.cut()
	counts := map[string]uint64{}
	for i, k := range c.attempts.keys {
		counts[strings.Join([]string{"A", jetStreamAPIFamilies[k.family], originNames[k.origin], callerNames[k.caller]}, " ")] = c.attempts.counts[i]
	}
	for i, k := range c.answers.keys {
		counts[strings.Join([]string{"R", jetStreamAPIFamilies[k.family], originNames[k.origin], callerNames[k.caller], jetStreamAPICodes[k.code]}, " ")] = c.answers.counts[i]
	}
	for i, k := range c.refusals.keys {
		counts[strings.Join([]string{"F", jetStreamAPIFamilies[k.family], callerNames[k.caller], causeNames[k.cause]}, " ")] = c.refusals.counts[i]
	}
	for i, k := range c.operations.keys {
		counts[strings.Join([]string{"O", callerNames[k.caller], kindNames[k.kind], outcomeNames[k.outcome], jetStreamAPICodes[k.code]}, " ")] = c.operations.counts[i]
	}
	return counts
}

// countsSince is each count that moved from before to after, by its key (bankCounts).
func countsSince(before, after map[string]uint64) map[string]uint64 {
	moved := map[string]uint64{}
	for key, n := range after {
		if d := n - before[key]; d != 0 {
			moved[key] = d
		}
	}
	return moved
}

// sortedCounts is counts one to a line, in the order of their keys.
func sortedCounts(counts map[string]uint64) string {
	var b strings.Builder
	for _, key := range slices.Sorted(maps.Keys(counts)) {
		fmt.Fprintf(&b, "  %s = %d\n", key, counts[key])
	}
	return b.String()
}

// countsOf is parts added up, key by key.
func countsOf(parts ...map[string]uint64) map[string]uint64 {
	counts := map[string]uint64{}
	for _, part := range parts {
		for key, n := range part {
			counts[key] += n
		}
	}
	return counts
}

// sdkAnswered is n SDK requests of family, each answered with code.
func sdkAnswered(family, code string, n uint64) map[string]uint64 {
	return map[string]uint64{"A " + family + " sdk none": n, "R " + family + " sdk none " + code: n}
}

// sdkUnanswered is n SDK requests of family that no answer reached.
func sdkUnanswered(family string, n uint64) map[string]uint64 {
	return map[string]uint64{"A " + family + " sdk none": n}
}

// rawAnswered is n raw requests of family from caller, each answered with code.
func rawAnswered(family, caller, code string, n uint64) map[string]uint64 {
	return map[string]uint64{"A " + family + " raw " + caller: n, "R " + family + " raw " + caller + " " + code: n}
}

// rawUnanswered is n raw requests of family from caller that no answer reached.
func rawUnanswered(family, caller string, n uint64) map[string]uint64 {
	return map[string]uint64{"A " + family + " raw " + caller: n}
}

// rawRefused is n raw requests of family from caller whose send proved them refused for cause.
func rawRefused(family, caller, cause string, n uint64) map[string]uint64 {
	return map[string]uint64{"A " + family + " raw " + caller: n, "F " + family + " " + caller + " " + cause: n}
}

// operation is n operations of caller and kind that returned outcome with code.
func operation(caller, kind, outcome, code string, n uint64) map[string]uint64 {
	return map[string]uint64{"O " + caller + " " + kind + " " + outcome + " " + code: n}
}

// apiRigInbox is the inbox prefix of the clients whose requests a rig's recorder gives them.
const apiRigInbox = "_INBOX_JSAPI_RIG"

// apiRig is a client that counts in a bank of its own, and, when the rig's server lets one, a
// recorder of `$JS.API.>` in the client's account that gives the client the requests sent under
// apiRigInbox.
type apiRig struct {
	uri      string
	bank     *JetStreamAPIBank
	client   *Client
	recorder *jsapitap.Recorder
}

// newAPIRig connects a client (Connect, ConnectOwningStream when owning) to the server at uri,
// counting in a bank of its own, under apiRigInbox, holding off its keeper's passes and its reads
// of the deployed subjects again, so the only requests it sends are those of the rig's rows, and
// with the recorder first where recorded. options are the client's own besides.
func newAPIRig(t *testing.T, uri string, owning, recorded bool, options ...ConnectOption) *apiRig {
	t.Helper()
	rig := &apiRig{uri: uri, bank: NewJetStreamAPIBank(metrics.NewProcessIdentity())}
	if recorded {
		rig.recorder = testnats.RecordJSAPI(t, uri, apiRigInbox)
	}
	connect := Connect
	if owning {
		connect = ConnectOwningStream
	}
	client, err := connect([]string{uri}, answered(t, append([]ConnectOption{WithName(t.Name()), WithJetStreamAPIBank(rig.bank), WithInboxPrefix(apiRigInbox),
		WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour)}, options...)...)...)
	if err != nil {
		t.Fatalf("connect the rig's client: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	rig.client = client
	return rig
}

// twin is a client of the rig's server that counts nothing, connected as the rig's is with
// options, for a row that holds a call's returned value against the same call with no bank.
func (r *apiRig) twin(t *testing.T, options ...ConnectOption) *Client {
	t.Helper()
	client, err := Connect([]string{r.uri}, answered(t, append([]ConnectOption{WithName(t.Name() + " twin"), WithStreamSubjectsRefresh(time.Hour)}, options...)...)...)
	if err != nil {
		t.Fatalf("connect the twin that counts nothing: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	return client
}

// flushedSubjects is the subject of each request the rig's recorder gave the rig's client, once the
// server has received every request the client sent before it (Flush) and the recorder has
// recorded every request the server received by then (Recorder.Flush).
func (r *apiRig) flushedSubjects(t *testing.T) []string {
	t.Helper()
	if err := r.client.Connection().Flush(); err != nil {
		t.Fatalf("flush the rig's client: %v", err)
	}
	if err := r.recorder.Flush(testnats.Context(t)); err != nil {
		t.Fatalf("flush the recorder: %v", err)
	}
	return r.recorder.Subjects()[apiRigInbox]
}

// row runs call as a subtest named name and requires the counts call moved in the rig's bank to be
// want, exactly. Where the rig records, the server's requests of each family under the client's
// inbox are at least the answers counted and at most the attempts less the proved refusals:
// equal to both for a row whose every request was answered. A request the test sends between two
// rows reaches the recorder in its own time, so the row flushes it in before it reads where its
// own requests start, and it falls in no row's requests.
func (r *apiRig) row(t *testing.T, name string, want map[string]uint64, call func(t *testing.T)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		recorded := 0
		if r.recorder != nil {
			recorded = len(r.flushedSubjects(t))
		}
		before := bankCounts(r.bank)
		call(t)
		moved := countsSince(before, bankCounts(r.bank))
		if !maps.Equal(moved, want) {
			t.Errorf("the bank counted\n%swant\n%s", sortedCounts(moved), sortedCounts(want))
		}
		if r.recorder == nil {
			return
		}
		seen := map[string]uint64{}
		for _, subject := range r.flushedSubjects(t)[recorded:] {
			seen[JetStreamAPIFamily(subject)]++
		}
		answers, sent := map[string]uint64{}, map[string]uint64{}
		for key, n := range moved {
			fields := strings.Fields(key)
			switch fields[0] {
			case "A":
				sent[fields[1]] += n
			case "F":
				sent[fields[1]] -= n
			case "R":
				answers[fields[1]] += n
			}
		}
		for _, family := range slices.Sorted(maps.Keys(countsOf(seen, sent, answers))) {
			if answers[family] > seen[family] || seen[family] > sent[family] {
				t.Errorf("the server received %d %s requests from the client; its counts say %d answered and %d sent", seen[family], family, answers[family], sent[family])
			}
		}
	})
}

// jsapiEnvelope is the index'th dispatch envelope on topic.
func jsapiEnvelope(topic string, index int) contracts.Envelope {
	return contracts.Envelope{
		EventID:       fmt.Sprintf("jsapi-%d", index),
		Source:        "dispatch",
		SourceEventID: fmt.Sprint(index),
		Topic:         topic,
		DedupeKey:     fmt.Sprintf("jsapi-%d", index),
		IssuedAt:      contracts.NowMillis(),
	}
}

// The topics the rows store on: one the stream holds the rows' messages on, one it holds none on.
const (
	jsapiTopic      = "notifications.dispatch.issue.T-1.message.created"
	jsapiEmptyTopic = "notifications.dispatch.issue.T-2.message.created"
)

// Every JetStream API request a method of this package sends is counted where it is sent: each
// request of a legacy context from JetStreamOn or the client's own (Client.JS, Client.jetStreamOn),
// of a typed context from NewJetStreamOn, of wrapKeyValue's typed handle and of the legacy push
// context the SDK derives from it, as an SDK attempt and its answer by code, through the context's
// trace; each request a raw sender of this package makes, as a raw attempt of its fixed caller and
// its answer, at its own send; and each operation of the inventory's outcome once, apart from its
// requests. A stream publish, a key write or delete, a pull and each stored publish send no API
// request, and each stored publish counts its outcome as a publish. The server's requests from the
// client in each row are exactly the attempts the bank counted, by family.
func TestEveryLibraryMethodThatSendsAnAPIRequestIsCounted(t *testing.T) {
	t.Parallel()
	rig := newAPIRig(t, testnats.URL(t), true, true)
	ctx := testnats.Context(t)
	conn := rig.client.Connection()
	consumers := sessionConsumersOn(rig.client, 0, nil)

	rig.row(t, "JetStreamOn's legacy context", countsOf(sdkAnswered("STREAM.INFO", "none", 1), operation("stream_subjects", "api", "success", "none", 1)), func(t *testing.T) {
		js, err := JetStreamOn(conn, nats.MaxWait(untilGiveUp(t)))
		if err != nil {
			t.Fatalf("JetStreamOn: %v", err)
		}
		if _, err := js.StreamInfo(Stream); err != nil {
			t.Fatalf("read the stream: %v", err)
		}
	})
	rig.row(t, "the client's own legacy context (Client.JS)", countsOf(sdkAnswered("INFO", "none", 1), operation("kv", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := rig.client.JS().AccountInfo(); err != nil {
			t.Fatalf("read the account: %v", err)
		}
	})
	rig.row(t, "NewJetStreamOn's typed context", sdkAnswered("STREAM.INFO", "none", 1), func(t *testing.T) {
		js, err := NewJetStreamOn(conn)
		if err != nil {
			t.Fatalf("NewJetStreamOn: %v", err)
		}
		if _, err := js.Stream(ctx, Stream); err != nil {
			t.Fatalf("read the stream: %v", err)
		}
	})

	const (
		rowsStream  = "JSAPI_ROWS"
		rowsSubject = "jsapi.rows.a"
	)
	js := rig.client.JS()
	rowsConfig := nats.StreamConfig{Name: rowsStream, Subjects: []string{"jsapi.rows.>"}, Storage: nats.MemoryStorage}
	rig.row(t, "AddStream", countsOf(sdkAnswered("STREAM.CREATE", "none", 1), operation("stream_subjects", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := js.AddStream(&rowsConfig); err != nil {
			t.Fatalf("add the stream: %v", err)
		}
	})
	rig.row(t, "UpdateStream", countsOf(sdkAnswered("STREAM.UPDATE", "none", 1), operation("stream_subjects", "api", "success", "none", 1)), func(t *testing.T) {
		updated := rowsConfig
		updated.Description = "updated"
		if _, err := js.UpdateStream(&updated); err != nil {
			t.Fatalf("update the stream: %v", err)
		}
	})
	rig.row(t, "StreamInfo of a stream the account does not hold", countsOf(sdkAnswered("STREAM.INFO", "10059", 1), operation("stream_subjects", "api", "coded_error", "10059", 1)), func(t *testing.T) {
		if _, err := js.StreamInfo("JSAPI_NONE"); !errors.Is(err, nats.ErrStreamNotFound) {
			t.Fatalf("read a stream the account does not hold: %v, want %v", err, nats.ErrStreamNotFound)
		}
	})
	rig.row(t, "a stream publish sends no API request", map[string]uint64{}, func(t *testing.T) {
		if _, err := js.Publish(rowsSubject, []byte("1")); err != nil {
			t.Fatalf("publish: %v", err)
		}
	})
	rig.row(t, "GetMsg", countsOf(sdkAnswered("STREAM.MSG.GET", "none", 1), operation("kv", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := js.GetMsg(rowsStream, 1); err != nil {
			t.Fatalf("get the message: %v", err)
		}
	})
	rig.row(t, "GetLastMsg", countsOf(sdkAnswered("STREAM.MSG.GET", "none", 1), operation("kv", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := js.GetLastMsg(rowsStream, rowsSubject); err != nil {
			t.Fatalf("get the last message: %v", err)
		}
	})
	rig.row(t, "PurgeStream", countsOf(sdkAnswered("STREAM.PURGE", "none", 1), operation("stream_subjects", "api", "success", "none", 1)), func(t *testing.T) {
		if err := js.PurgeStream(rowsStream); err != nil {
			t.Fatalf("purge the stream: %v", err)
		}
	})
	durable := nats.ConsumerConfig{Durable: "rows", AckPolicy: nats.AckExplicitPolicy}
	rig.row(t, "AddConsumer, a lookup and a create, is one operation", countsOf(sdkAnswered("CONSUMER.INFO", "10014", 1), sdkAnswered("CONSUMER.CREATE", "none", 1),
		operation("durable", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := js.AddConsumer(rowsStream, &durable); err != nil {
			t.Fatalf("add the consumer: %v", err)
		}
	})
	rig.row(t, "UpdateConsumer", countsOf(sdkAnswered("CONSUMER.CREATE", "none", 1), operation("durable", "api", "success", "none", 1)), func(t *testing.T) {
		updated := durable
		updated.Description = "updated"
		if _, err := js.UpdateConsumer(rowsStream, &updated); err != nil {
			t.Fatalf("update the consumer: %v", err)
		}
	})
	rig.row(t, "ConsumerInfo", countsOf(sdkAnswered("CONSUMER.INFO", "none", 1), operation("durable", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := js.ConsumerInfo(rowsStream, durable.Durable); err != nil {
			t.Fatalf("read the consumer: %v", err)
		}
	})
	rig.row(t, "DeleteConsumer", countsOf(sdkAnswered("CONSUMER.DELETE", "none", 1), operation("durable", "api", "success", "none", 1)), func(t *testing.T) {
		if err := js.DeleteConsumer(rowsStream, durable.Durable); err != nil {
			t.Fatalf("delete the consumer: %v", err)
		}
	})
	var sub *nats.Subscription
	rig.row(t, "Subscribe, a lookup and a create, is one operation", countsOf(sdkAnswered("CONSUMER.INFO", "10014", 1), sdkAnswered("CONSUMER.CREATE", "none", 1),
		operation("durable", "api", "success", "none", 1)), func(t *testing.T) {
		var err error
		if sub, err = js.Subscribe("jsapi.rows.b", func(*nats.Msg) {}, nats.Durable("sub"), nats.BindStream(rowsStream)); err != nil {
			t.Fatalf("subscribe: %v", err)
		}
	})
	rig.row(t, "the end of a subscription deletes the consumer the SDK made", sdkAnswered("CONSUMER.DELETE", "none", 1), func(t *testing.T) {
		if sub == nil {
			t.Fatal("no subscription to end")
		}
		if err := sub.Unsubscribe(); err != nil {
			t.Fatalf("unsubscribe: %v", err)
		}
	})
	const bucket = "rows"
	rig.row(t, "CreateKeyValue, the account's info and a create, is one operation", countsOf(sdkAnswered("INFO", "none", 1), sdkAnswered("STREAM.CREATE", "none", 1),
		operation("kv", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, History: 5}); err != nil {
			t.Fatalf("create the bucket: %v", err)
		}
	})
	rig.row(t, "KeyValue", countsOf(sdkAnswered("STREAM.INFO", "none", 1), operation("kv", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := js.KeyValue(bucket); err != nil {
			t.Fatalf("look the bucket up: %v", err)
		}
	})
	var kv KeyValue
	rig.row(t, "OpenKeyValue's legacy lookup and wrapKeyValue's typed open are one operation", countsOf(sdkAnswered("STREAM.INFO", "none", 2), operation("kv", "api", "success", "none", 1)), func(t *testing.T) {
		own, err := JetStreamOn(conn, nats.MaxWait(untilGiveUp(t)))
		if err != nil {
			t.Fatalf("JetStreamOn: %v", err)
		}
		if kv, err = OpenKeyValue(ctx, conn, own, bucket); err != nil {
			t.Fatalf("open the bucket: %v", err)
		}
	})
	rig.row(t, "a key write sends no API request", map[string]uint64{}, func(t *testing.T) {
		if _, err := kv.Put("a", []byte("1")); err != nil {
			t.Fatalf("put: %v", err)
		}
	})
	rig.row(t, "a key read through the legacy handle", sdkAnswered("DIRECT.GET", "none", 1), func(t *testing.T) {
		if _, err := kv.Get("a"); err != nil {
			t.Fatalf("get: %v", err)
		}
	})
	rig.row(t, "a key the bucket does not hold", sdkAnswered("DIRECT.GET", "404", 1), func(t *testing.T) {
		if _, err := kv.Get("b"); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("get a key the bucket does not hold: %v, want %v", err, nats.ErrKeyNotFound)
		}
	})
	rig.row(t, "a key delete sends no API request", map[string]uint64{}, func(t *testing.T) {
		if err := kv.Delete("a"); err != nil {
			t.Fatalf("delete: %v", err)
		}
	})
	rig.row(t, "Status through the legacy handle", sdkAnswered("STREAM.INFO", "none", 1), func(t *testing.T) {
		if _, err := kv.Status(); err != nil {
			t.Fatalf("status: %v", err)
		}
	})
	rig.row(t, "ReadStreamState through the typed context", sdkAnswered("STREAM.INFO", "none", 1), func(t *testing.T) {
		if _, err := kv.ReadStreamState(ctx); err != nil {
			t.Fatalf("read the stream's state: %v", err)
		}
	})
	rig.row(t, "ReadHistory's watch through the legacy push context the typed handle derives", countsOf(sdkAnswered("CONSUMER.CREATE", "none", 1), sdkAnswered("CONSUMER.DELETE", "none", 1)), func(t *testing.T) {
		if _, err := kv.ReadHistory(ctx, "a"); err != nil {
			t.Fatalf("read the history: %v", err)
		}
	})
	rig.row(t, "StoredKeys pages the bucket's subjects raw", countsOf(rawAnswered("STREAM.INFO", "kv", "none", 1), operation("kv", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := kv.StoredKeys(ctx, ">", 0); err != nil {
			t.Fatalf("list the keys: %v", err)
		}
	})

	rig.row(t, "a stored publish sends no API request and is a publish", operation("stored_publish", "publish", "success", "none", 1), func(t *testing.T) {
		if _, err := rig.client.PublishStoredAck(ctx, jsapiTopic, jsapiEnvelope(jsapiTopic, 1), "jsapi-1"); err != nil {
			t.Fatalf("store: %v", err)
		}
	})
	rig.row(t, "a window's publish sends no API request and is a publish", operation("async_publish", "publish", "success", "none", 1), func(t *testing.T) {
		if err := <-rig.client.WindowUntil(nil).PublishAsync(jsapiEnvelope(jsapiTopic, 2)); err != nil {
			t.Fatalf("publish through a window: %v", err)
		}
	})
	rig.row(t, "a forward sends no API request and is a publish", operation("stored_publish", "publish", "success", "none", 1), func(t *testing.T) {
		forward, err := rig.client.StartRequestStoredWithin(ctx, jsapiTopic, jsapiEnvelope(jsapiTopic, 3), "jsapi-3", Keep{})
		if err != nil {
			t.Fatalf("forward: %v", err)
		}
		if _, err := forward.Wait(); err != nil {
			t.Fatalf("the forward's acknowledgement: %v", err)
		}
	})
	rig.row(t, "FirstStoredSequence reads the stream's state raw", countsOf(rawAnswered("STREAM.INFO", "stream_state", "none", 1), operation("stream_state", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := rig.client.FirstStoredSequence(ctx); err != nil {
			t.Fatalf("read the stream's state: %v", err)
		}
	})
	rig.row(t, "NextStoredMessage of a subject the stream holds nothing on", countsOf(rawAnswered("STREAM.MSG.GET", "stored_read", "10037", 1), operation("stored_read", "api", "coded_error", "10037", 1)), func(t *testing.T) {
		if _, err := rig.client.NextStoredMessage(ctx, jsapiEmptyTopic, 1); !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatalf("read a subject the stream holds nothing on: %v, want %v", err, nats.ErrMsgNotFound)
		}
	})
	rig.row(t, "LastStoredSequence reads the stream's info and its newest message raw, one operation each", countsOf(rawAnswered("STREAM.INFO", "stored_read", "none", 1),
		rawAnswered("STREAM.MSG.GET", "stored_read", "none", 1), operation("stored_read", "api", "success", "none", 2)), func(t *testing.T) {
		if seq, err := rig.client.LastStoredSequence(ctx, jsapiTopic); err != nil || seq == 0 {
			t.Fatalf("read the newest sequence on the topic: %d, %v", seq, err)
		}
	})
	keptDurable := nats.ConsumerConfig{Durable: "jsapi-rows", AckPolicy: nats.AckExplicitPolicy, FilterSubject: jsapiTopic}
	if _, err := js.AddConsumer(Stream, &keptDurable); err != nil {
		t.Fatalf("add a durable to the stream: %v", err)
	}
	rig.row(t, "UpdateExistingConsumer is a confirmed raw create", countsOf(rawAnswered("CONSUMER.CREATE", "durable", "none", 1), operation("durable", "api", "success", "none", 1)), func(t *testing.T) {
		updated := keptDurable
		updated.Description = "updated"
		if _, err := rig.client.UpdateExistingConsumer(ctx, Stream, updated); err != nil {
			t.Fatalf("update the durable: %v", err)
		}
	})
	rig.row(t, "ListSessionConsumers pages the consumer list raw", countsOf(rawAnswered("CONSUMER.LIST", "session_consumers", "none", 1), operation("session_consumers", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := consumers.ListSessionConsumers(ctx); err != nil {
			t.Fatalf("list the session consumers: %v", err)
		}
	})
	rig.row(t, "ProbeConsumerCalls asks one page raw", countsOf(rawAnswered("CONSUMER.LIST", "session_consumers", "none", 1), operation("session_consumers", "api", "success", "none", 1)), func(t *testing.T) {
		if err := consumers.ProbeConsumerCalls(ctx); err != nil {
			t.Fatalf("probe the consumer calls: %v", err)
		}
	})
	rig.row(t, "Info of a session with no consumer", countsOf(rawAnswered("CONSUMER.INFO", "session_consumers", "10014", 1), operation("session_consumers", "api", "returned_error", "none", 1)), func(t *testing.T) {
		if _, err := consumers.Info(ctx, "jsapi-session"); !errors.Is(err, ErrSessionConsumerNotFound) {
			t.Fatalf("read a session's consumer the stream does not hold: %v, want %v", err, ErrSessionConsumerNotFound)
		}
	})
	rig.row(t, "ConsumerAdoptable reads the candidate raw", countsOf(rawAnswered("CONSUMER.INFO", "durable", "10014", 1), operation("durable", "api", "coded_error", "10014", 1)), func(t *testing.T) {
		if err := rig.client.ConsumerAdoptable(ctx, "jsapi-candidate", jetstream.ConsumerConfig{Durable: "jsapi-candidate"}); !errors.Is(err, jetstream.ErrConsumerNotFound) {
			t.Fatalf("judge a candidate the stream does not hold: %v, want %v", err, jetstream.ErrConsumerNotFound)
		}
	})
	var adopted *jetstream.ConsumerInfo
	rig.row(t, "Client.ConsumerInfo reads an adopted durable raw", countsOf(rawAnswered("CONSUMER.INFO", "durable", "none", 1), operation("durable", "api", "success", "none", 1)), func(t *testing.T) {
		var err error
		if adopted, err = rig.client.ConsumerInfo(ctx, keptDurable.Durable); err != nil {
			t.Fatalf("read the durable: %v", err)
		}
	})
	rig.row(t, "Client.UpdateConsumer corrects it with a raw create", countsOf(rawAnswered("CONSUMER.CREATE", "durable", "none", 1), operation("durable", "api", "success", "none", 1)), func(t *testing.T) {
		if adopted == nil {
			t.Fatal("no durable read to correct")
		}
		corrected := adopted.Config
		corrected.Description = "corrected"
		if err := rig.client.UpdateConsumer(ctx, corrected); err != nil {
			t.Fatalf("correct the durable: %v", err)
		}
	})
	selectionConn := testnats.Connect(t, testnats.URL(t))
	if _, err := consumernames.CreateSessionBucket(ctx, selectionConn, ConnRequester{Conn: selectionConn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
	selection := rig.client.SelectionStore()
	rig.row(t, "a selection record's write is a publish of kv and no API request", operation("kv", "publish", "success", "none", 1), func(t *testing.T) {
		if _, err := selection.Write(ctx, "jsapi-session", consumernames.Record{Start: 1}, 0); err != nil {
			t.Fatalf("write the selection record: %v", err)
		}
	})
	rig.row(t, "a selection record's read is a raw read of kv", countsOf(rawAnswered("STREAM.MSG.GET", "kv", "none", 1), operation("kv", "api", "success", "none", 1)), func(t *testing.T) {
		if record, _, err := selection.Read(ctx, "jsapi-session"); err != nil || record.Start != 1 {
			t.Fatalf("read the selection record: %+v, %v", record, err)
		}
	})
	rig.row(t, "a selection key never written is a coded raw read of kv", countsOf(rawAnswered("STREAM.MSG.GET", "kv", "10037", 1), operation("kv", "api", "coded_error", "10037", 1)), func(t *testing.T) {
		if _, _, err := selection.Read(ctx, "jsapi-none"); !errors.Is(err, consumernames.ErrNoRecord) {
			t.Fatalf("read a key never written: %v, want %v", err, consumernames.ErrNoRecord)
		}
	})
	rig.row(t, "MakeCensusConsumer creates the census durable raw", countsOf(rawAnswered("CONSUMER.CREATE", "census", "none", 1), operation("census", "api", "success", "none", 1)), func(t *testing.T) {
		if err := consumers.MakeCensusConsumer(ctx, CensusMinPinnedTTL); err != nil {
			t.Fatalf("make the census durable: %v", err)
		}
	})
	rig.row(t, "CensusInfo reads it raw", countsOf(rawAnswered("CONSUMER.INFO", "census", "none", 1), operation("census", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := consumers.CensusInfo(ctx); err != nil {
			t.Fatalf("read the census durable: %v", err)
		}
	})
	rig.row(t, "ConsumerGone of a name the stream does not hold", countsOf(rawAnswered("CONSUMER.INFO", "census", "10014", 1), operation("census", "api", "success", "none", 1)), func(t *testing.T) {
		if gone, err := consumers.ConsumerGone(ctx, "jsapi-none"); err != nil || !gone {
			t.Fatalf("read whether a name the stream does not hold is gone: %v, %v", gone, err)
		}
	})
	rig.row(t, "ListConsumers pages the consumer list raw", countsOf(rawAnswered("CONSUMER.LIST", "census", "none", 1), operation("census", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := consumers.ListConsumers(ctx); err != nil {
			t.Fatalf("list the consumers: %v", err)
		}
	})
	rig.row(t, "a start's migration lists the consumer names a raw page at a time", countsOf(rawAnswered("CONSUMER.NAMES", "stream_subjects", "none", 1), operation("stream_subjects", "api", "success", "none", 1)), func(t *testing.T) {
		if names, err := listConsumerNames(ctx, consumerNamesOn(rig.client, rig.client.Connection())); err != nil || len(names) == 0 {
			t.Fatalf("list the stream's consumer names: %v, %v", names, err)
		}
	})
	var pull *CensusPull
	rig.row(t, "OpenCensus reads the census durable through a typed context", sdkAnswered("CONSUMER.INFO", "none", 1), func(t *testing.T) {
		var err error
		if pull, err = consumers.OpenCensus(ctx); err != nil {
			t.Fatalf("open the census: %v", err)
		}
	})
	rig.row(t, "a census fetch, a pull, sends no API request", map[string]uint64{}, func(t *testing.T) {
		if pull == nil {
			t.Fatal("no census pull to fetch with")
		}
		if _, err := pull.Fetch(ctx); err != nil {
			t.Fatalf("fetch: %v", err)
		}
	})
	_, last, err := rig.client.StreamIDAndLastSequence(ctx)
	if err != nil {
		t.Fatalf("read the stream's last sequence: %v", err)
	}
	rig.row(t, "StoredSubjects makes and deletes its consumer through a typed context; its pulls send no API request", countsOf(sdkAnswered("CONSUMER.CREATE", "none", 1), sdkAnswered("CONSUMER.DELETE", "none", 1)), func(t *testing.T) {
		read := 0
		if err := consumers.StoredSubjects(ctx, 1, last, func(uint64, string) { read++ }); err != nil || read == 0 {
			t.Fatalf("read the stored subjects: %d read, %v", read, err)
		}
	})
}

// The SDK's requests and this package's raw requests count apart, each from its own source, and
// neither from an operation's return. Both SDK contexts count origin sdk with no caller; a raw
// sender counts origin raw with its fixed caller; a compound method's requests are each the SDK's,
// beside its one operation; concurrent calls each count. A send nats.go refuses after the trace
// heard it is an SDK attempt and never a refusal; a raw send over the server's max payload is a
// proved refusal of its attempt; a request refused before it is sent counts its operation alone. A
// request no answer reaches, at a timeout, a no-responders answer or a denial, stays an attempt with
// no answer and no refusal. A caller's own trace still hears what it heard. And every call returns
// what the same call returns on a client that counts nothing.
func TestSDKAndRawRequestsHaveDistinctAccountingSources(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	rig := newAPIRig(t, uri, true, true)
	ctx := testnats.Context(t)
	conn := rig.client.Connection()
	twin := rig.twin(t)

	rig.row(t, "one family from the legacy context, the typed context and a raw sender", countsOf(sdkAnswered("STREAM.INFO", "none", 2), rawAnswered("STREAM.INFO", "stream_state", "none", 1),
		operation("stream_subjects", "api", "success", "none", 1), operation("stream_state", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := rig.client.JS().StreamInfo(Stream); err != nil {
			t.Fatalf("read the stream through the legacy context: %v", err)
		}
		typed, err := NewJetStreamOn(conn)
		if err != nil {
			t.Fatalf("NewJetStreamOn: %v", err)
		}
		if _, err := typed.Stream(ctx, Stream); err != nil {
			t.Fatalf("read the stream through the typed context: %v", err)
		}
		if _, err := rig.client.FirstStoredSequence(ctx); err != nil {
			t.Fatalf("read the stream's state raw: %v", err)
		}
	})
	rig.row(t, "a compound method's requests are the SDK's, beside its one operation", countsOf(sdkAnswered("CONSUMER.INFO", "10014", 1), sdkAnswered("CONSUMER.CREATE", "none", 1),
		operation("durable", "api", "success", "none", 1)), func(t *testing.T) {
		if _, err := rig.client.JS().AddConsumer(Stream, &nats.ConsumerConfig{Durable: "compound", AckPolicy: nats.AckExplicitPolicy, FilterSubject: jsapiTopic}); err != nil {
			t.Fatalf("add the durable: %v", err)
		}
	})
	const callers = 8
	rig.row(t, "concurrent calls each count", countsOf(sdkAnswered("STREAM.INFO", "none", 2*callers), rawAnswered("STREAM.INFO", "stream_state", "none", callers),
		operation("stream_subjects", "api", "success", "none", callers), operation("stream_state", "api", "success", "none", callers)), func(t *testing.T) {
		typed, err := NewJetStreamOn(conn)
		if err != nil {
			t.Fatalf("NewJetStreamOn: %v", err)
		}
		errs := make(chan error, 3*callers)
		var calls sync.WaitGroup
		for range callers {
			calls.Go(func() {
				_, err := rig.client.JS().StreamInfo(Stream)
				errs <- err
			})
			calls.Go(func() {
				_, err := typed.Stream(ctx, Stream)
				errs <- err
			})
			calls.Go(func() {
				_, err := rig.client.FirstStoredSequence(ctx)
				errs <- err
			})
		}
		calls.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("a concurrent read: %v", err)
			}
		}
	})
	rig.row(t, "a caller's own trace still hears its request beside the observer", countsOf(sdkAnswered("STREAM.INFO", "none", 1), operation("stream_subjects", "api", "success", "none", 1)), func(t *testing.T) {
		var sent, received []string
		js, err := JetStreamOn(conn, nats.MaxWait(untilGiveUp(t)), nats.ClientTrace{
			RequestSent:      func(subject string, _ []byte) { sent = append(sent, subject) },
			ResponseReceived: func(subject string, _ []byte, _ nats.Header) { received = append(received, subject) },
		})
		if err != nil {
			t.Fatalf("JetStreamOn: %v", err)
		}
		if _, err := js.StreamInfo(Stream); err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		if want := []string{streamInfoSubject}; !slices.Equal(sent, want) || !slices.Equal(received, want) {
			t.Fatalf("the caller's own trace heard %q sent and %q received, want %q each", sent, received, want)
		}
	})
	rig.row(t, "StreamInfoTime's own trace still reads the time the server wrote", countsOf(sdkAnswered("STREAM.INFO", "none", 1), operation("stream_subjects", "api", "success", "none", 1)), func(t *testing.T) {
		at, err := rig.client.StreamInfoTime(Stream)
		if err != nil || at.IsZero() {
			t.Fatalf("read the stream's time: %v, %v; want the time the server wrote", at, err)
		}
	})

	big := strings.Repeat("x", int(conn.MaxPayload())+1)
	sameAsTwin := func(t *testing.T, what string, counted, uncounted error) {
		t.Helper()
		if counted == nil || uncounted == nil || counted.Error() != uncounted.Error() {
			t.Fatalf("%s returned %v counting and %v on a client that counts nothing; want one error, the same", what, counted, uncounted)
		}
	}
	rig.row(t, "a legacy request nats.go refuses before it sends is its operation alone", operation("stream_subjects", "api", "returned_error", "none", 1), func(t *testing.T) {
		_, err := rig.client.JS().StreamInfo("")
		_, uncounted := twin.JS().StreamInfo("")
		if !errors.Is(err, nats.ErrStreamNameRequired) {
			t.Fatalf("read a stream with no name: %v, want %v", err, nats.ErrStreamNameRequired)
		}
		sameAsTwin(t, "a read of a stream with no name", err, uncounted)
	})
	rig.row(t, "a raw request refused before its send is its operation alone", operation("durable", "api", "returned_error", "none", 1), func(t *testing.T) {
		_, err := rig.client.UpdateExistingConsumer(ctx, Stream, nats.ConsumerConfig{})
		_, uncounted := twin.UpdateExistingConsumer(ctx, Stream, nats.ConsumerConfig{})
		if !errors.Is(err, nats.ErrConsumerNameRequired) {
			t.Fatalf("update a consumer with no name: %v, want %v", err, nats.ErrConsumerNameRequired)
		}
		sameAsTwin(t, "an update of a consumer with no name", err, uncounted)
	})
	gated := newAPIRig(t, uri, false, false)
	gated.client.GateOnMarker(nil)
	gatedConsumers := sessionConsumersOn(gated.client, 0, nil)
	gated.row(t, "a consumer call the marker gate refuses unsent is its operation alone", operation("session_consumers", "api", "returned_error", "none", 1), func(t *testing.T) {
		if _, err := gatedConsumers.Info(ctx, "jsapi-gated"); !errors.Is(err, ErrMarkerUnread) {
			t.Fatalf("read a consumer while the marker gate is shut: %v, want %v", err, ErrMarkerUnread)
		}
	})
	rig.row(t, "a legacy request over the max payload is an attempt and no refusal", countsOf(sdkUnanswered("STREAM.CREATE", 1), operation("stream_subjects", "api", "returned_error", "none", 1)), func(t *testing.T) {
		_, err := rig.client.JS().AddStream(&nats.StreamConfig{Name: "JSAPI_BIG", Subjects: []string{"jsapi.big"}, Description: big})
		_, uncounted := twin.JS().AddStream(&nats.StreamConfig{Name: "JSAPI_BIG", Subjects: []string{"jsapi.big"}, Description: big})
		if !errors.Is(err, nats.ErrMaxPayload) {
			t.Fatalf("add a stream over the max payload: %v, want %v", err, nats.ErrMaxPayload)
		}
		sameAsTwin(t, "an add of a stream over the max payload", err, uncounted)
	})
	rig.row(t, "a typed request over the max payload is an attempt and no refusal", sdkUnanswered("STREAM.CREATE", 1), func(t *testing.T) {
		typed, err := NewJetStreamOn(conn)
		if err != nil {
			t.Fatalf("NewJetStreamOn: %v", err)
		}
		plain, err := jetstream.New(twin.Connection())
		if err != nil {
			t.Fatalf("the twin's typed context: %v", err)
		}
		config := jetstream.StreamConfig{Name: "JSAPI_BIG", Subjects: []string{"jsapi.big"}, Description: big}
		_, err = typed.CreateStream(ctx, config)
		_, uncounted := plain.CreateStream(ctx, config)
		if !errors.Is(err, nats.ErrMaxPayload) {
			t.Fatalf("create a stream over the max payload: %v, want %v", err, nats.ErrMaxPayload)
		}
		sameAsTwin(t, "a create of a stream over the max payload", err, uncounted)
	})
	rig.row(t, "a raw request over the max payload is an attempt and its proved refusal", countsOf(rawRefused("CONSUMER.CREATE", "durable", "max_payload", 1), operation("durable", "api", "returned_error", "none", 1)), func(t *testing.T) {
		config := nats.ConsumerConfig{Durable: "jsapi-big", AckPolicy: nats.AckExplicitPolicy, Description: big}
		_, err := rig.client.UpdateExistingConsumer(ctx, Stream, config)
		_, uncounted := twin.UpdateExistingConsumer(ctx, Stream, config)
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("update a consumer over the max payload: %v, want %v", err, ErrTooLarge)
		}
		sameAsTwin(t, "an update of a consumer over the max payload", err, uncounted)
	})

	// The relay drops every read of the stream's info, so no answer comes to either request below,
	// on either client, and each ends at its own bound.
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	relayed := newAPIRig(t, relay.URL(), false, false)
	relayedTwin := relayed.twin(t)
	relay.Arm(4)
	shortly := func(t *testing.T) context.Context {
		bound, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		t.Cleanup(cancel)
		return bound
	}
	relayed.row(t, "a raw request no answer reaches stays an attempt", countsOf(rawUnanswered("STREAM.INFO", "stream_state", 1), operation("stream_state", "api", "returned_error", "none", 1)), func(t *testing.T) {
		_, err := relayed.client.FirstStoredSequence(shortly(t))
		_, uncounted := relayedTwin.FirstStoredSequence(shortly(t))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("read the stream's state unanswered: %v, want %v", err, context.DeadlineExceeded)
		}
		sameAsTwin(t, "an unanswered read of the stream's state", err, uncounted)
	})
	relayed.row(t, "an SDK request no answer reaches stays an attempt", countsOf(sdkUnanswered("STREAM.INFO", 1), operation("stream_subjects", "api", "returned_error", "none", 1)), func(t *testing.T) {
		_, err := relayed.client.JS().StreamInfo(Stream, nats.Context(shortly(t)))
		_, uncounted := relayedTwin.JS().StreamInfo(Stream, nats.Context(shortly(t)))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("read the stream unanswered: %v, want %v", err, context.DeadlineExceeded)
		}
		sameAsTwin(t, "an unanswered read of the stream", err, uncounted)
	})

	// A server with no JetStream: no responder takes an API request.
	_, plainURI := testnats.StartConfig(t, "", nil, true)
	unserved := newAPIRig(t, plainURI, false, false)
	unservedTwin := unserved.twin(t)
	unserved.row(t, "a raw request no responder takes stays an attempt", countsOf(rawUnanswered("STREAM.INFO", "stream_state", 1), operation("stream_state", "api", "returned_error", "none", 1)), func(t *testing.T) {
		_, err := unserved.client.FirstStoredSequence(ctx)
		_, uncounted := unservedTwin.FirstStoredSequence(ctx)
		if !errors.Is(err, nats.ErrNoResponders) {
			t.Fatalf("read the stream's state with no responder: %v, want %v", err, nats.ErrNoResponders)
		}
		sameAsTwin(t, "a read of the stream's state with no responder", err, uncounted)
	})
	unserved.row(t, "an SDK request no responder takes stays an attempt", countsOf(sdkUnanswered("STREAM.INFO", 1), operation("stream_subjects", "api", "returned_error", "none", 1)), func(t *testing.T) {
		_, err := unserved.client.JS().StreamInfo(Stream)
		_, uncounted := unservedTwin.JS().StreamInfo(Stream)
		sameAsTwin(t, "a read of the stream with no responder", err, uncounted)
	})

	// A user whose grant denies the read of the stream's info.
	seed, public := testnats.User(t)
	deniedURI := testnats.StartNkeyDenied(t, public, streamInfoSubject)
	denied := newAPIRig(t, deniedURI, false, false, WithEnvironment(testnats.SeedOnly(seed)))
	deniedTwin := denied.twin(t, WithEnvironment(testnats.SeedOnly(seed)))
	denied.row(t, "a raw request the grant denies stays an attempt", countsOf(rawUnanswered("STREAM.INFO", "stream_state", 1), operation("stream_state", "api", "returned_error", "none", 1)), func(t *testing.T) {
		_, err := denied.client.FirstStoredSequence(ctx)
		_, uncounted := deniedTwin.FirstStoredSequence(ctx)
		if !errors.Is(err, ErrPublishDenied) {
			t.Fatalf("read the stream's state the grant denies: %v, want %v", err, ErrPublishDenied)
		}
		sameAsTwin(t, "a denied read of the stream's state", err, uncounted)
	})
	denied.row(t, "an SDK request the grant denies stays an attempt", countsOf(sdkUnanswered("STREAM.INFO", 1), operation("stream_subjects", "api", "returned_error", "none", 1)), func(t *testing.T) {
		_, err := denied.client.JS().StreamInfo(Stream)
		_, uncounted := deniedTwin.JS().StreamInfo(Stream)
		if !errors.Is(err, ErrPublishDenied) {
			t.Fatalf("read the stream the grant denies: %v, want %v", err, ErrPublishDenied)
		}
		sameAsTwin(t, "a denied read of the stream", err, uncounted)
	})
}
