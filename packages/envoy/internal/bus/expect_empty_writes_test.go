package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	writerStreamInfo = "STREAM.INFO"
	writerMessageGet = "STREAM.MSG.GET"
)

const writerNoMessage = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`

type writerGuardFixture struct {
	stream, subject string

	mu      sync.Mutex
	answers map[string][]string
	asked   []string
}

func (f *writerGuardFixture) RequestWithContext(_ context.Context, subject string, data []byte) (*nats.Msg, error) {
	var request struct {
		SubjectsFilter string `json:"subjects_filter"`
		LastBySubject  string `json:"last_by_subj"`
	}
	if err := json.Unmarshal(data, &request); err != nil {
		return nil, fmt.Errorf("decode the guard's request to %s: %w", subject, err)
	}
	var kind string
	switch {
	case subject == "$JS.API."+writerStreamInfo+"."+f.stream && request.SubjectsFilter == f.subject:
		kind = writerStreamInfo
	case subject == "$JS.API."+writerMessageGet+"."+f.stream && request.LastBySubject == f.subject:
		kind = writerMessageGet
	default:
		return nil, fmt.Errorf("the fixture answers stream %s's filtered info and last message of %s, not %s %s", f.stream, f.subject, subject, data)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, kind)
	answers := f.answers[kind]
	if len(answers) == 0 {
		return nil, fmt.Errorf("the fixture holds no answer to %s", subject)
	}
	if len(answers) > 1 {
		f.answers[kind] = answers[1:]
	}
	return &nats.Msg{Subject: subject, Data: []byte(answers[0])}, nil
}

func (f *writerGuardFixture) askedFor(kind string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	asked := 0
	for _, each := range f.asked {
		if each == kind {
			asked++
		}
	}
	return asked
}

func writerLeaderInfo(t *testing.T, stream, subject string, listed bool) string {
	t.Helper()
	state := map[string]any{
		"messages": 4, "bytes": 812, "first_seq": 3, "first_ts": "2026-12-24T00:00:00Z",
		"last_seq": 6, "last_ts": "2026-12-24T00:00:05Z", "num_subjects": 4, "consumer_count": 0,
	}
	total := 0
	if listed {
		state["subjects"] = map[string]uint64{subject: 1}
		total = 1
	}
	peer := func(name string) map[string]any {
		return map[string]any{"name": name, "current": true, "active": 1_000_000, "lag": 0}
	}
	answer, err := json.Marshal(map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_info_response",
		"total":   total,
		"offset":  0,
		"limit":   100_000,
		"config":  map[string]any{"name": stream, "num_replicas": 3, "storage": "file"},
		"created": "2026-12-24T00:00:00Z",
		"state":   state,
		"cluster": map[string]any{
			"name":         "hub",
			"leader":       "hub-1",
			"leader_since": "2026-12-24T00:00:01Z",
			"replicas":     []map[string]any{peer("hub-0"), peer("hub-2")},
		},
		"ts": "2026-12-24T00:00:06Z",
	})
	if err != nil {
		t.Fatalf("encode the leader's filtered stream info: %v", err)
	}
	return string(answer)
}

func writerMarkerAt(t *testing.T, subject string, seq uint64) string {
	t.Helper()
	answer, err := json.Marshal(map[string]any{
		"type": "io.nats.jetstream.api.v1.stream_msg_get_response",
		"message": map[string]any{
			"subject": subject,
			"seq":     seq,
			"hdrs":    []byte("NATS/1.0\r\nKV-Operation: DEL\r\n\r\n"),
			"time":    "2026-12-24T00:00:04Z",
		},
	})
	if err != nil {
		t.Fatalf("encode the delete marker's answer: %v", err)
	}
	return string(answer)
}

func writerSeries(t *testing.T, registry *metrics.Registry, stream, writer string) (int64, bool) {
	t.Helper()
	const name = "envoy_unreadable_subject_total"
	series := fmt.Sprintf("%s{stream=%q,writer=%q} ", name, stream, writer)
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		if value, ok := strings.CutPrefix(line, series); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return count, true
		}
	}
	return 0, false
}

func writerClient(t *testing.T, registry *metrics.Registry, fixture *writerGuardFixture) *Client {
	t.Helper()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithReplicas(1), WithUnreadableSubjects(RegisterUnreadableSubjects(registry), "listener"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	client.subjectGuard.Requests = fixture
	return client
}

func writerStoredOn(t *testing.T, client *Client, subject string) uint64 {
	t.Helper()
	info, err := client.JS().StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: subject}, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	return info.State.Subjects[subject]
}

func writerStoreReadsNothingOn(t *testing.T, client *Client, subject string) {
	t.Helper()
	ctx := testwait.Context(t)
	stored, err := client.JS().GetLastMsg(Stream, subject, nats.Context(ctx))
	if err != nil {
		t.Fatalf("read the message stored on %s: %v", subject, err)
	}
	if err := client.JS().DeleteMsg(Stream, stored.Sequence, nats.Context(ctx)); err != nil {
		t.Fatalf("delete message %d on %s: %v", stored.Sequence, subject, err)
	}
}

func TestExpectEmptyWritesUseTheGuard(t *testing.T) {
	t.Parallel()
	t.Run("A1", func(t *testing.T) {
		t.Parallel()
		const role, previous = "guarded-takeover", "ses_guarded_taken"
		attempt := NewTakeoverAttempt(role, previous, id.New())
		subject := attempt.Subject()
		fixture := &writerGuardFixture{stream: Stream, subject: subject, answers: map[string][]string{
			writerStreamInfo: {writerLeaderInfo(t, Stream, subject, true)},
			writerMessageGet: {writerNoMessage},
		}}
		registry := metrics.New()
		client := writerClient(t, registry, fixture)
		if count, exported := writerSeries(t, registry, Stream, "takeover_record"); !exported || count != 0 {
			t.Fatalf("before any write the series of the takeover record's writer reads %d, exported %t; want it exported at 0", count, exported)
		}
		record := TakeoverRecord{Role: role, Previous: previous, ClaimedAt: 1}

		if err := client.WriteTakeoverRecord(testwait.Context(t), attempt, record); err != nil {
			t.Fatalf("the first send on a fresh attempt id answered %v, want the record stored", err)
		}
		if info, get := fixture.askedFor(writerStreamInfo), fixture.askedFor(writerMessageGet); info != 0 || get != 0 {
			t.Fatalf("the first send on a fresh attempt id made %d filtered stream info reads and %d last-message gets, want none", info, get)
		}
		if stored := writerStoredOn(t, client, subject); stored != 1 {
			t.Fatalf("the stream holds %d messages on %s after the first send, want its record", stored, subject)
		}
		writerStoreReadsNothingOn(t, client, subject)

		err := client.WriteTakeoverRecord(testwait.Context(t), attempt, record)
		if !errors.Is(err, ErrUnreadableSubject) {
			t.Fatalf("the resend on the attempt over a subject the leader lists and cannot read answered %v, want ErrUnreadableSubject", err)
		}
		if info, get := fixture.askedFor(writerStreamInfo), fixture.askedFor(writerMessageGet); info == 0 || get == 0 {
			t.Fatalf("the resend made %d filtered stream info reads and %d last-message gets, want both reads", info, get)
		}
		if stored := writerStoredOn(t, client, subject); stored != 0 {
			t.Fatalf("the stream holds %d messages on %s after the resend, want none: the resend was sent over an unreadable subject", stored, subject)
		}
		if count, _ := writerSeries(t, registry, Stream, "takeover_record"); count != 1 {
			t.Fatalf("the series of the takeover record's writer reads %d, want 1", count)
		}
	})
	t.Run("A2", func(t *testing.T) {
		t.Parallel()
		const role, previous, successor = "guarded-handover", "ses_guarded_replaced", "ses_guarded_successor"
		subject := HandoverSubject(role, previous, successor)
		fixture := &writerGuardFixture{stream: Stream, subject: subject, answers: map[string][]string{
			writerStreamInfo: {writerLeaderInfo(t, Stream, subject, true)},
			writerMessageGet: {writerNoMessage},
		}}
		registry := metrics.New()
		client := writerClient(t, registry, fixture)
		if count, exported := writerSeries(t, registry, Stream, "handover_record"); !exported || count != 0 {
			t.Fatalf("before any write the series of the handover record's writer reads %d, exported %t; want it exported at 0", count, exported)
		}

		err := client.WriteHandoverRecord(testwait.Context(t), subject, TakeoverRecord{Role: role, Previous: previous, ClaimedAt: 1})
		if !errors.Is(err, ErrUnreadableSubject) {
			t.Fatalf("the handover record over a subject the leader lists and cannot read answered %v, want ErrUnreadableSubject", err)
		}
		if stored := writerStoredOn(t, client, subject); stored != 0 {
			t.Fatalf("the stream holds %d messages on %s, want none: the write was sent over an unreadable subject", stored, subject)
		}
		if count, _ := writerSeries(t, registry, Stream, "handover_record"); count != 1 {
			t.Fatalf("the series of the handover record's writer reads %d, want 1", count)
		}
	})
	t.Run("A3", func(t *testing.T) {
		t.Parallel()
		subject := KeptRoleCursorSubject("guarded-kept-role")
		fixture := &writerGuardFixture{stream: Stream, subject: subject, answers: map[string][]string{
			writerStreamInfo: {writerLeaderInfo(t, Stream, subject, true)},
			writerMessageGet: {writerNoMessage},
		}}
		registry := metrics.New()
		client := writerClient(t, registry, fixture)
		if count, exported := writerSeries(t, registry, Stream, "kept_role_cursor"); !exported || count != 0 {
			t.Fatalf("before any write the series of the kept-role cursor's writer reads %d, exported %t; want it exported at 0", count, exported)
		}
		claim, err := json.Marshal(KeptRoleCursor{Claiming: 1})
		if err != nil {
			t.Fatalf("encode the cursor's claim: %v", err)
		}

		_, err = client.PublishCursorAt(testwait.Context(t), subject, claim, 0)
		if !errors.Is(err, ErrUnreadableSubject) || errors.Is(err, ErrCursorMoved) {
			t.Fatalf("the cursor's write at 0 over a subject the leader lists and cannot read answered %v, want ErrUnreadableSubject and not the cursor lost to another listener", err)
		}
		if stored := writerStoredOn(t, client, subject); stored != 0 {
			t.Fatalf("the stream holds %d messages on %s, want none: the write was sent over an unreadable subject", stored, subject)
		}
		if count, _ := writerSeries(t, registry, Stream, "kept_role_cursor"); count != 1 {
			t.Fatalf("the series of the kept-role cursor's writer reads %d, want 1", count)
		}
	})
	t.Run("private_projects", func(t *testing.T) {
		t.Parallel()
		const stream, unreadable, readable = "KV_" + PrivateProjectsBucket, "XX", "YY"
		subject := "$KV." + PrivateProjectsBucket + "." + unreadable
		fixture := &writerGuardFixture{stream: stream, subject: subject, answers: map[string][]string{
			writerStreamInfo: {writerLeaderInfo(t, stream, subject, true)},
			writerMessageGet: {writerNoMessage},
		}}
		kv, err := writerClient(t, metrics.New(), fixture).JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: PrivateProjectsBucket, History: 1})
		if err != nil {
			t.Fatalf("create the private-projects bucket: %v", err)
		}
		first, err := kv.Put(readable, []byte("1 committed"))
		if err != nil {
			t.Fatalf("put %s: %v", readable, err)
		}

		// The server holds nothing on the unreadable key's subject, so it accepts a write at revision 0,
		// as a leader that cannot open the record's block does.
		writer, err := ConnectPrivateProjects([]string{testnats.URL(t)})
		if err != nil {
			t.Fatalf("connect the private-projects writer: %v", err)
		}
		t.Cleanup(writer.Close)
		writer.client.subjectGuard.Requests = fixture
		synced, err := writer.Sync(testwait.Context(t), func(context.Context, map[string]int64) (map[string]ProjectPrivacy, error) {
			return map[string]ProjectPrivacy{
				unreadable: {Explained: true, Newest: 5, NewestState: switchCommitted},
				readable:   {Explained: true, Newest: 2, NewestState: switchCommitted},
			}, nil
		})
		if !errors.Is(err, ErrUnreadableSubject) || IsCASConflict(err) {
			t.Fatalf("a Sync over a key the leader lists and cannot read answered %v, want ErrUnreadableSubject and no conflict", err)
		}
		if info, get := fixture.askedFor(writerStreamInfo), fixture.askedFor(writerMessageGet); info == 0 || get == 0 {
			t.Fatalf("the Sync made %d filtered stream info reads and %d last-message gets of the key, want both reads", info, get)
		}
		if synced.Unreadable != 1 {
			t.Fatalf("the Sync counts %d unreadable keys, want 1", synced.Unreadable)
		}
		if entry, err := kv.Get(unreadable); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("the bucket holds %v under %s (%v), want nothing: the write was sent over an unreadable key", entry, unreadable, err)
		}
		entry, err := kv.Get(readable)
		if err != nil {
			t.Fatalf("read %s: %v", readable, err)
		}
		if string(entry.Value()) != "2 committed" || entry.Revision() <= first || !slices.Equal(synced.Put, []string{readable}) {
			t.Fatalf("%s reads %q at revision %d, and the Sync says that it put %q; want its update over revision %d beside the refused key", readable, entry.Value(), entry.Revision(), synced.Put, first)
		}
		if _, err := kv.Get(PrivateProjectsSyncedKey); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("the read of the completion marker answered %v, want none while a private project has no key that a listener can read", err)
		}
	})
	const sendMessage = "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a"
	sendAttempt := DirectSendAttempt{Session: "ses_guarded_send", Message: sendMessage, Attempt: 1}
	sendPublication := DirectSendPublication{StreamID: "guardedstream", Sequence: 7, EventID: "evt_guarded_send",
		Epoch: "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"}
	for _, row := range []struct {
		name, subject string
		write         func(ctx context.Context, client *Client) error
	}{
		{"A17_origin", "envoy.private.direct_send.origin.ses_guarded_send." + sendMessage + ".1", func(ctx context.Context, client *Client) error {
			return client.RecordDirectSendOrigin(ctx, sendAttempt, sendPublication)
		}},
		{"A17_handled", "envoy.private.direct_send.handled.ses_guarded_send." + sendMessage + ".1.guardedstream.7.evt_guarded_send", func(ctx context.Context, client *Client) error {
			return client.RecordDirectSendHandling(ctx, sendAttempt, sendPublication, "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8", "ABCDEFGHIJKLMNOPQRSTUVWXYZ", time.Unix(1_767_225_600, 0))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fixture := &writerGuardFixture{stream: Stream, subject: row.subject, answers: map[string][]string{
				writerStreamInfo: {writerLeaderInfo(t, Stream, row.subject, true)},
				writerMessageGet: {writerNoMessage},
			}}
			registry := metrics.New()
			client := writerClient(t, registry, fixture)
			if count, exported := writerSeries(t, registry, Stream, "direct_send_receipt"); !exported || count != 0 {
				t.Fatalf("before any write the series of the direct Send receipt's writer reads %d, exported %t; want it exported at 0", count, exported)
			}

			err := row.write(testwait.Context(t), client)
			if !errors.Is(err, ErrUnreadableSubject) {
				t.Fatalf("the record over a subject the leader lists and cannot read answered %v, want ErrUnreadableSubject", err)
			}
			if stored := writerStoredOn(t, client, row.subject); stored != 0 {
				t.Fatalf("the stream holds %d messages on %s, want none: the write was sent over an unreadable subject", stored, row.subject)
			}
			if count, _ := writerSeries(t, registry, Stream, "direct_send_receipt"); count != 1 {
				t.Fatalf("the series of the direct Send receipt's writer reads %d, want 1", count)
			}
		})
	}
}
