package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	writerStreamInfo = "STREAM.INFO"
	writerMessageGet = "STREAM.MSG.GET"
)

const writerNoMessage = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`

func withSubjectGuardRequests(requests jetStreamRequests) ConnectOption {
	return clientOption(func(o *connectOpts) { o.subjectGuardRequests = requests })
}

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
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithReplicas(1), WithUnreadableSubjects(RegisterUnreadableSubjects(registry)), withSubjectGuardRequests(fixture))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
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

func TestExpectEmptyWritesUseTheGuard(t *testing.T) {
	t.Parallel()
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
}
