package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func requireRefused(t *testing.T, err error, code nats.ErrorCode, atZero bool) {
	t.Helper()
	var refusal *nats.APIError
	if !errors.As(err, &refusal) || refusal.ErrorCode != code || WrongLastSequenceAtZero(err) != atZero {
		t.Fatalf("the stream answered the guarded write %v; want error %d, naming sequence 0: %t", err, code, atZero)
	}
}

func requireWriteUnknown(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrWriteUnknown) || errors.Is(err, ErrSubjectExists) || errors.Is(err, ErrUnreadableSubject) || errors.Is(err, ErrNoLeaderAnswer) || IsCASConflict(err) {
		t.Fatalf("answered %v, want ErrWriteUnknown alone: neither success, nor the subject held, nor another writer's win", err)
	}
}

func guardedAPI(requests Requester, prefix, stream string) (JetStreamAPI, *metrics.Registry) {
	registry := metrics.New()
	api := JetStreamAPI{Requests: requests, Prefix: prefix, Unreadable: RegisterUnreadableSubjects(registry)}
	api.RegisterUnreadableSeries(stream, guardWriter)
	return api, registry
}

func lonelyStream(t *testing.T, config nats.StreamConfig) (*testnats.Server, string, nats.JetStreamContext) {
	t.Helper()
	server, url := testnats.Start(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.AddStream(&config); err != nil {
		t.Fatalf("create stream %s: %v", config.Name, err)
	}
	return server, url, js
}

func lonelyGuardBucket(t *testing.T, bucket string) (*testnats.Server, string, nats.JetStreamContext, nats.KeyValue) {
	t.Helper()
	server, url := testnats.Start(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := js.CreateKeyValue(guardBucket(bucket, 1))
	if err != nil {
		t.Fatalf("create %s: %v", bucket, err)
	}
	return server, url, js, kv
}

func reconnected(t *testing.T, url string) nats.JetStreamContext {
	t.Helper()
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

func requireHeld(t *testing.T, js nats.JetStreamContext, stream, subject, value string, seq uint64) {
	t.Helper()
	held, err := js.GetLastMsg(stream, subject)
	if err != nil || string(held.Data) != value || held.Sequence != seq {
		t.Fatalf("%s holds %v (read error %v), want %q at %d", subject, held, err, value, seq)
	}
}

func requireEmpty(t *testing.T, js nats.JetStreamContext, stream, subject string) {
	t.Helper()
	info, err := js.StreamInfo(stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	if held := info.State.Subjects[subject]; held != 0 {
		t.Fatalf("%s holds %d messages on %s, want none", stream, held, subject)
	}
}

func guardSent(prefix, stream string, kinds ...string) []string {
	sent := make([]string, len(kinds))
	for i, kind := range kinds {
		sent[i] = prefix + "." + kind + "." + stream
	}
	return sent
}

func replicatedGuardStream(t *testing.T, stream, subject string) (*testnats.Cluster, nats.JetStreamContext, *hookedRequests) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	cluster.CreateStream(t, nats.StreamConfig{Name: stream, Subjects: []string{subject}, Replicas: 3, Storage: nats.FileStorage})
	cluster.AwaitStream(t, stream, subject)
	cluster.MoveStreamLeader(t, stream, 0)
	conn, js := memberJetStream(t, cluster, 0)
	return cluster, js, &hookedRequests{conn: conn}
}

func refusedBehindAnInFlightWrite(t *testing.T, cluster *testnats.Cluster, js nats.JetStreamContext, subject string, wrote *[]uint64) (func(context.Context, uint64) (*nats.PubAck, error), *uint64) {
	var landed uint64
	return func(ctx context.Context, expected uint64) (*nats.PubAck, error) {
		resume := cluster.FreezeRoutes(t)
		defer resume()
		inFlight, err := js.PublishAsync(subject, []byte("v1"))
		if err != nil {
			t.Fatalf("send the write that stays in flight: %v", err)
		}
		ack, err := publishAt(js, subject, "v2", wrote)(ctx, expected)
		requireRefused(t, err, nats.JSErrCodeStreamWrongLastSequenceConstant, false)
		resume()
		landed = testwait.Until(t, "the in-flight write to land once the followers hear the leader again", func() (uint64, bool) {
			select {
			case ack := <-inFlight.Ok():
				return ack.Sequence, true
			case err := <-inFlight.Err():
				t.Fatalf("the in-flight write did not land: %v", err)
			default:
			}
			return 0, false
		})
		return ack, err
	}, &landed
}

func TestExpectEmptyGuardReadsAgainAfterAWrongLastSequence(t *testing.T) {
	t.Parallel()

	t.Run("a: a value stored before the write whose block cannot be opened at the re-read", func(t *testing.T) {
		t.Parallel()
		skipAsRoot(t)
		const bucket = "envoy_guard_refused_unreadable"
		stream, subject := "KV_"+bucket, "$KV."+bucket+".k1"
		server, url, js, kv := lonelyGuardBucket(t, bucket)
		requests := &prefixedRequests{conn: testnats.Connect(t, url)}
		api, registry := guardedAPI(requests, guardPrefix, stream)
		var wrote []uint64
		var stored uint64
		var block string
		_, err := CreateIfAbsent(testwait.Context(t), api, stream, subject, guardWriter, func(ctx context.Context, expected uint64) (*nats.PubAck, error) {
			stored = put(t, kv, "k1")
			rollPastFirstBlock(t, kv)
			ack, err := publishAt(js, subject, "v2", &wrote)(ctx, expected)
			requireRefused(t, err, nats.JSErrCodeStreamWrongLastSequence, false)
			block = firstBlock(t, server, stream)
			server.Stop(t)
			makeUnopenable(t, block)
			server.Start(t)
			requests.reconnect(t, url)
			return ack, err
		})
		var unreadable *UnreadableSubjectError
		if !errors.Is(err, ErrUnreadableSubject) || !errors.As(err, &unreadable) || unreadable.Stream != stream || unreadable.Subject != subject {
			t.Fatalf("answered %v, want ErrUnreadableSubject naming %s and %s", err, stream, subject)
		}
		if !slices.Equal(wrote, []uint64{0}) {
			t.Fatalf("wrote at expected sequences %v, want [0] and no write after the refusal", wrote)
		}
		if got := unreadableCount(t, registry, stream, guardWriter); got != 1 {
			t.Fatalf("envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want 1", stream, guardWriter, got)
		}
		if want := guardSent(guardPrefix, stream, "STREAM.INFO", "STREAM.INFO", "STREAM.MSG.GET", "STREAM.INFO", "STREAM.MSG.GET"); !slices.Equal(requests.sent(), want) {
			t.Fatalf("the guard sent %v, want %v", requests.sent(), want)
		}
		restorePermissions(t, block)
		requireHeld(t, reconnected(t, url), stream, subject, "v1", stored)
	})

	t.Run("b: a readable value at the re-read", func(t *testing.T) {
		t.Parallel()
		const bucket = "envoy_guard_refused_held"
		stream, subject := "KV_"+bucket, "$KV."+bucket+".k1"
		_, url, js, kv := lonelyGuardBucket(t, bucket)
		requests := &hookedRequests{conn: testnats.Connect(t, url)}
		api, registry := guardedAPI(requests, "", stream)
		var wrote []uint64
		var stored uint64
		_, err := CreateIfAbsent(testwait.Context(t), api, stream, subject, guardWriter, func(ctx context.Context, expected uint64) (*nats.PubAck, error) {
			stored = put(t, kv, "k1")
			ack, err := publishAt(js, subject, "v2", &wrote)(ctx, expected)
			requireRefused(t, err, nats.JSErrCodeStreamWrongLastSequence, false)
			return ack, err
		})
		if !errors.Is(err, ErrSubjectExists) || IsCASConflict(err) {
			t.Fatalf("answered %v, want ErrSubjectExists", err)
		}
		if !slices.Equal(wrote, []uint64{0}) {
			t.Fatalf("wrote at expected sequences %v, want [0] and no write after the refusal", wrote)
		}
		if got := unreadableCount(t, registry, stream, guardWriter); got != 0 {
			t.Fatalf("envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want 0", stream, guardWriter, got)
		}
		requests.requireSent(t, stream, "STREAM.INFO", "STREAM.INFO", "STREAM.MSG.GET")
		requireHeld(t, js, stream, subject, "v1", stored)
	})

	t.Run("c: a value deleted before the re-read", func(t *testing.T) {
		t.Parallel()
		const stream, subject = "GUARD_REFUSED_GONE", "guard.refused.gone.k1"
		_, url, js := lonelyStream(t, nats.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: nats.FileStorage})
		requests := &hookedRequests{conn: testnats.Connect(t, url)}
		api, registry := guardedAPI(requests, "", stream)
		var wrote []uint64
		_, err := CreateIfAbsent(testwait.Context(t), api, stream, subject, guardWriter, func(ctx context.Context, expected uint64) (*nats.PubAck, error) {
			stored, err := js.Publish(subject, []byte("v1"))
			if err != nil {
				t.Fatalf("store v1: %v", err)
			}
			ack, err := publishAt(js, subject, "v2", &wrote)(ctx, expected)
			requireRefused(t, err, nats.JSErrCodeStreamWrongLastSequence, false)
			if err := js.DeleteMsg(stream, stored.Sequence); err != nil {
				t.Fatalf("delete v1 with STREAM.MSG.DELETE: %v", err)
			}
			return ack, err
		})
		requireWriteUnknown(t, err)
		if !slices.Equal(wrote, []uint64{0}) {
			t.Fatalf("wrote at expected sequences %v, want [0] and no write after the refusal", wrote)
		}
		if got := unreadableCount(t, registry, stream, guardWriter); got != 0 {
			t.Fatalf("envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want 0", stream, guardWriter, got)
		}
		requests.requireSent(t, stream, "STREAM.INFO", "STREAM.INFO")
		requireEmpty(t, js, stream, subject)
	})

	t.Run("d: a 10164 behind a write in flight that lands before the re-read", func(t *testing.T) {
		t.Parallel()
		const stream, subject = "GUARD_REFUSED_IN_FLIGHT", "guard.refused.flight.k1"
		cluster, js, requests := replicatedGuardStream(t, stream, subject)
		api, registry := guardedAPI(requests, "", stream)
		var wrote []uint64
		write, landed := refusedBehindAnInFlightWrite(t, cluster, js, subject, &wrote)
		_, err := CreateIfAbsent(testwait.Context(t), api, stream, subject, guardWriter, write)
		if !errors.Is(err, ErrSubjectExists) || IsCASConflict(err) {
			t.Fatalf("answered %v, want ErrSubjectExists", err)
		}
		if !slices.Equal(wrote, []uint64{0}) {
			t.Fatalf("wrote at expected sequences %v, want [0] and no write after the refusal", wrote)
		}
		if got := unreadableCount(t, registry, stream, guardWriter); got != 0 {
			t.Fatalf("envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want 0", stream, guardWriter, got)
		}
		requests.requireSent(t, stream, "STREAM.INFO", "STREAM.INFO", "STREAM.MSG.GET")
		requireHeld(t, js, stream, subject, "v1", *landed)
	})

	t.Run("e: a 10164 behind a write in flight that is deleted before the re-read", func(t *testing.T) {
		t.Parallel()
		const stream, subject = "GUARD_REFUSED_IN_FLIGHT_GONE", "guard.refused.flightgone.k1"
		cluster, js, requests := replicatedGuardStream(t, stream, subject)
		api, registry := guardedAPI(requests, "", stream)
		var wrote []uint64
		write, landed := refusedBehindAnInFlightWrite(t, cluster, js, subject, &wrote)
		_, err := CreateIfAbsent(testwait.Context(t), api, stream, subject, guardWriter, func(ctx context.Context, expected uint64) (*nats.PubAck, error) {
			ack, err := write(ctx, expected)
			if err := js.DeleteMsg(stream, *landed); err != nil {
				t.Fatalf("delete the landed write with STREAM.MSG.DELETE: %v", err)
			}
			return ack, err
		})
		requireWriteUnknown(t, err)
		if !slices.Equal(wrote, []uint64{0}) {
			t.Fatalf("wrote at expected sequences %v, want [0] and no write after the refusal", wrote)
		}
		if got := unreadableCount(t, registry, stream, guardWriter); got != 0 {
			t.Fatalf("envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want 0", stream, guardWriter, got)
		}
		requests.requireSent(t, stream, "STREAM.INFO", "STREAM.INFO")
		requireEmpty(t, js, stream, subject)
	})

	t.Run("f: a delete marker whose TTL ends between the reads and the write", func(t *testing.T) {
		t.Parallel()
		const stream, subject = "GUARD_REFUSED_EXPIRED", "guard.refused.expired.k1"
		_, url, js := lonelyStream(t, nats.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: nats.FileStorage, AllowMsgTTL: true})
		marker := nats.NewMsg(subject)
		marker.Header.Set(kvOperationHeader, kvDeleteMarker)
		marker.Header.Set(nats.MsgTTLHdr, "10s")
		placed, err := js.PublishMsg(marker)
		if err != nil {
			t.Fatalf("store a delete marker with a TTL: %v", err)
		}
		requests := &hookedRequests{conn: testnats.Connect(t, url)}
		api, registry := guardedAPI(requests, "", stream)
		var wrote []uint64
		_, err = CreateIfAbsent(testwait.Context(t), api, stream, subject, guardWriter, func(ctx context.Context, expected uint64) (*nats.PubAck, error) {
			testwait.Until(t, "the delete marker's TTL to remove it", func() (string, bool) {
				info, err := js.StreamInfo(stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
				if err != nil {
					return err.Error(), false
				}
				return fmt.Sprintf("%d messages on %s", info.State.Subjects[subject], subject), info.State.Subjects[subject] == 0
			})
			ack, err := publishAt(js, subject, "v2", &wrote)(ctx, expected)
			requireRefused(t, err, nats.JSErrCodeStreamWrongLastSequence, true)
			return ack, err
		})
		var unreadable *UnreadableSubjectError
		if !errors.Is(err, ErrUnreadableSubject) || !errors.As(err, &unreadable) || unreadable.Stream != stream || unreadable.Subject != subject || IsCASConflict(err) {
			t.Fatalf("answered %v, want ErrUnreadableSubject naming %s and %s", err, stream, subject)
		}
		if !slices.Equal(wrote, []uint64{placed.Sequence}) {
			t.Fatalf("wrote at expected sequences %v, want [%d], the marker's", wrote, placed.Sequence)
		}
		if got := unreadableCount(t, registry, stream, guardWriter); got != 0 {
			t.Fatalf("envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want 0: the re-read found the key absent", stream, guardWriter, got)
		}
		requests.requireSent(t, stream, "STREAM.INFO", "STREAM.MSG.GET", "STREAM.INFO")
		requireEmpty(t, js, stream, subject)
	})

	t.Run("g: a delete marker whose block cannot be opened between the reads and the write", func(t *testing.T) {
		t.Parallel()
		skipAsRoot(t)
		const bucket = "envoy_guard_refused_lost_marker"
		stream, subject := "KV_"+bucket, "$KV."+bucket+".k1"
		server, url, js, kv := lonelyGuardBucket(t, bucket)
		put(t, kv, "k1")
		if err := kv.Delete("k1"); err != nil {
			t.Fatalf("delete k1: %v", err)
		}
		marker := lastSequence(t, js, stream, subject)
		rollPastFirstBlock(t, kv)
		block := firstBlock(t, server, stream)
		requests := &prefixedRequests{conn: testnats.Connect(t, url)}
		api, registry := guardedAPI(requests, guardPrefix, stream)
		var wrote []uint64
		_, err := CreateIfAbsent(testwait.Context(t), api, stream, subject, guardWriter, func(ctx context.Context, expected uint64) (*nats.PubAck, error) {
			server.Stop(t)
			makeUnopenable(t, block)
			server.Start(t)
			requests.reconnect(t, url)
			ack, err := publishAt(reconnected(t, url), subject, "v2", &wrote)(ctx, expected)
			requireRefused(t, err, nats.JSErrCodeStreamWrongLastSequence, true)
			return ack, err
		})
		var unreadable *UnreadableSubjectError
		if !errors.Is(err, ErrUnreadableSubject) || !errors.As(err, &unreadable) || unreadable.Stream != stream || unreadable.Subject != subject || IsCASConflict(err) {
			t.Fatalf("answered %v, want ErrUnreadableSubject naming %s and %s", err, stream, subject)
		}
		if !slices.Equal(wrote, []uint64{marker}) {
			t.Fatalf("wrote at expected sequences %v, want [%d], the marker's", wrote, marker)
		}
		if got := unreadableCount(t, registry, stream, guardWriter); got != 1 {
			t.Fatalf("envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want 1: the re-read found the block unreadable", stream, guardWriter, got)
		}
		if want := guardSent(guardPrefix, stream, "STREAM.INFO", "STREAM.MSG.GET", "STREAM.INFO", "STREAM.MSG.GET", "STREAM.INFO", "STREAM.MSG.GET"); !slices.Equal(requests.sent(), want) {
			t.Fatalf("the guard sent %v, want %v", requests.sent(), want)
		}
		restorePermissions(t, block)
		if got := lastSequence(t, reconnected(t, url), stream, subject); got != marker {
			t.Fatalf("k1's last sequence is %d, want %d, its marker's", got, marker)
		}
	})
}

func TestExpectEmptyGuardKeepingItsReadReadsAgainAfterAWrongLastSequence(t *testing.T) {
	t.Parallel()
	const stream, subject = "GUARD_KEPT", "guard.kept.k1"
	const (
		info = "$JS.API.STREAM.INFO." + stream
		get  = "$JS.API.STREAM.MSG.GET." + stream

		noMessage = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	)
	listed := InfoOf(stream, `"total":1,"state":{"messages":1,"subjects":{"guard.kept.k1":1}},"cluster":{"leader":"n1"}`)
	notListed := InfoOf(stream, `"total":0,"state":{"messages":0},"cluster":{"leader":"n1"}`)
	value, err := json.Marshal(map[string]any{"message": map[string]any{"subject": subject, "seq": 7, "data": []byte("v1")}})
	if err != nil {
		t.Fatalf("encode a message answer: %v", err)
	}
	for _, row := range []struct {
		name       string
		refusal    error
		answers    []string
		sent       []string
		answer     error
		unreadable int64
	}{
		{"a 10071 above 0 meets a value",
			&nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 7"},
			[]string{notListed, listed, string(value)}, []string{info, info, get}, ErrSubjectExists, 0},
		{"a 10164 meets an absent subject",
			&jetstream.APIError{Code: 400, ErrorCode: jetstream.JSErrCodeStreamWrongLastSequenceConstant, Description: "wrong last sequence"},
			[]string{notListed, notListed}, []string{info, info}, ErrWriteUnknown, 0},
		{"a 10071 at 0 meets an absent subject",
			&nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 0"},
			[]string{notListed, notListed}, []string{info, info}, ErrUnreadableSubject, 0},
		{"a 10071 at 0 meets an unreadable subject",
			&nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 0"},
			[]string{notListed, listed, noMessage, listed, noMessage}, []string{info, info, get, info, get}, ErrUnreadableSubject, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			requests := &scriptedRequests{answers: row.answers}
			api, registry := guardedAPI(requests, "", stream)
			writes := 0
			_, err := CreateIfAbsentKeepingRead(testwait.Context(t), api, stream, subject, guardWriter, func(context.Context) (struct{}, error) {
				writes++
				return struct{}{}, row.refusal
			})
			if !errors.Is(err, row.answer) || IsCASConflict(err) {
				t.Fatalf("answered %v, want %v and no conflict", err, row.answer)
			}
			if writes != 1 {
				t.Fatalf("wrote %d times, want once and no write after the refusal", writes)
			}
			if !slices.Equal(requests.sent, row.sent) {
				t.Fatalf("the guard sent %v, want %v", requests.sent, row.sent)
			}
			if got := unreadableCount(t, registry, stream, guardWriter); got != row.unreadable {
				t.Fatalf("envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want %d", stream, guardWriter, got, row.unreadable)
			}
		})
	}
}

func TestExpectEmptyGuardKeepingItsReadWritesNothingOverAMarker(t *testing.T) {
	t.Parallel()
	const bucket = "envoy_guard_kept_marker"
	stream := "KV_" + bucket
	js, kv, api := lonelyBucket(t, bucket)
	for name, remove := range map[string]func(key string) error{
		"deleted": func(key string) error { return kv.Delete(key) },
		"purged":  func(key string) error { return kv.Purge(key) },
	} {
		t.Run(name, func(t *testing.T) {
			subject := "$KV." + bucket + "." + name
			put(t, kv, name)
			if err := remove(name); err != nil {
				t.Fatalf("remove %s: %v", name, err)
			}
			marker := lastSequence(t, js, stream, subject)
			var wrote []uint64
			write := publishAt(js, subject, "created", &wrote)
			_, err := CreateIfAbsentKeepingRead(testwait.Context(t), api, stream, subject, guardWriter, func(ctx context.Context) (*nats.PubAck, error) {
				return write(ctx, 0)
			})
			if !errors.Is(err, ErrChangedSinceRead) || errors.Is(err, ErrSubjectExists) || errors.Is(err, ErrUnreadableSubject) || IsCASConflict(err) {
				t.Fatalf("answered %v, want ErrChangedSinceRead alone: the key was removed after the writer read it", err)
			}
			if len(wrote) > 0 {
				t.Fatalf("wrote at expected sequences %v, want no write over the marker", wrote)
			}
			if got := lastSequence(t, js, stream, subject); got != marker {
				t.Fatalf("the key's last sequence is %d, want %d, its marker's", got, marker)
			}
		})
	}
}

func TestExpectEmptyGuardKeepsItsAttemptDispositionWhenAReadFails(t *testing.T) {
	t.Parallel()
	const stream, subject = "GUARD_FAILED_READ", "guard.failed.read"
	const failed = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"guard read unavailable"}}`
	absent := InfoOf(stream, `"total":0,"state":{"messages":0},"cluster":{"leader":"n1"}`)
	listed := InfoOf(stream, `"total":1,"state":{"messages":1,"subjects":{"guard.failed.read":1}},"cluster":{"leader":"n1"}`)
	for _, row := range []struct {
		name    string
		answers []string
		refusal error
		writes  int
	}{
		{name: "initial INFO", answers: []string{failed}},
		{name: "initial GET", answers: []string{listed, failed}},
		{
			name: "10164 then INFO", answers: []string{absent, failed}, writes: 1,
			refusal: &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequenceConstant, Description: "wrong last sequence"},
		},
		{
			name: "10071 above zero then GET", answers: []string{absent, listed, failed}, writes: 1,
			refusal: &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 7"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requests := &scriptedRequests{answers: row.answers}
			writes := 0
			_, err := CreateIfAbsentKeepingRead(t.Context(), JetStreamAPI{Requests: requests}, stream, subject, guardWriter, func(context.Context) (uint64, error) {
				writes++
				return 0, row.refusal
			})
			var notApplied *GuardedWriteNotAppliedError
			var cause *jetstream.APIError
			if !errors.As(err, &notApplied) || !errors.As(err, &cause) || cause.Code != 503 ||
				cause.Description != "guard read unavailable" || IsCASConflict(err) {
				t.Errorf("failed guard answered %v, want the read's unavailable cause with a not-applied attempt and no CAS conflict", err)
			}
			if writes != row.writes || len(requests.sent) != len(row.answers) {
				t.Errorf("the guard sent %d writes and %d reads, want %d and %d", writes, len(requests.sent), row.writes, len(row.answers))
			}
		})
	}

	t.Run("an unanswered write may still apply", func(t *testing.T) {
		requests := &scriptedRequests{answers: []string{absent}}
		unanswered := errors.New("the write's acknowledgement was lost")
		_, err := CreateIfAbsentKeepingRead(t.Context(), JetStreamAPI{Requests: requests}, stream, subject, guardWriter, func(context.Context) (uint64, error) {
			return 0, unanswered
		})
		var notApplied *GuardedWriteNotAppliedError
		if !errors.Is(err, unanswered) || errors.As(err, &notApplied) {
			t.Errorf("an unanswered write answered %v, want its original uncertainty without a not-applied disposition", err)
		}
	})
}
