package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	guardStreamInfo = "STREAM.INFO"
	guardMessageGet = "STREAM.MSG.GET"
)

const guardNoMessage = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`

type guardFixture struct {
	stream, subject string

	mu      sync.Mutex
	answers map[string][]string
	asked   []string
}

func (f *guardFixture) RequestWithContext(_ context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	var request struct {
		SubjectsFilter string `json:"subjects_filter"`
		LastBySubject  string `json:"last_by_subj"`
	}
	if err := json.Unmarshal(data, &request); err != nil {
		return nil, fmt.Errorf("decode the guard's request to %s: %w", subject, err)
	}
	var kind string
	switch {
	case subject == "$JS.API."+guardStreamInfo+"."+f.stream && request.SubjectsFilter == f.subject:
		kind = guardStreamInfo
	case subject == "$JS.API."+guardMessageGet+"."+f.stream && request.LastBySubject == f.subject:
		kind = guardMessageGet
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
	return &natsgo.Msg{Subject: subject, Data: []byte(answers[0])}, nil
}

func unreadableOn(t *testing.T, stream, subject string) *guardFixture {
	t.Helper()
	return &guardFixture{stream: stream, subject: subject, answers: map[string][]string{
		guardStreamInfo: {guardLeaderInfo(t, stream, subject)},
		guardMessageGet: {guardNoMessage},
	}}
}

func guardLeaderInfo(t *testing.T, stream, subject string) string {
	t.Helper()
	peer := func(name string) map[string]any {
		return map[string]any{"name": name, "current": true, "active": 1_000_000, "lag": 0}
	}
	answer, err := json.Marshal(map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_info_response",
		"total":   1,
		"offset":  0,
		"limit":   100_000,
		"config":  map[string]any{"name": stream, "num_replicas": 3, "storage": "file"},
		"created": "2026-12-24T00:00:00Z",
		"state": map[string]any{
			"messages": 4, "bytes": 812, "first_seq": 3, "first_ts": "2026-12-24T00:00:00Z",
			"last_seq": 6, "last_ts": "2026-12-24T00:00:05Z", "num_subjects": 4, "consumer_count": 0,
			"subjects": map[string]uint64{subject: 1},
		},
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

func guardSeries(t *testing.T, registry *metrics.Registry, stream, writer string) (int64, bool) {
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

func guardedStore(t *testing.T, fixture *guardFixture) (*Store, *metrics.Registry) {
	t.Helper()
	registry := metrics.New()
	s := openStore(t, bustest.Connect(t, testnats.URL(t)), WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry)))
	s.guardRequests = fixture
	for _, writer := range []string{recordWriter, readRequestWriter, pendingJobsWriter} {
		if count, exported := guardSeries(t, registry, ciStream, writer); !exported || count != 0 {
			t.Fatalf("before any write the series of writer %s reads %d, exported %t; want it exported at 0", writer, count, exported)
		}
	}
	return s, registry
}

func TestExpectEmptyWritesUseTheGuard(t *testing.T) {
	t.Parallel()
	t.Run("A10", func(t *testing.T) {
		head := contracts.CIHead{Owner: "example-org", Repo: "example-repo", Number: "73", SHA: "5e1d000000000000000000000000000000000073"}
		key := Key(head.Owner, head.Repo, head.Number, head.SHA)
		s, registry := guardedStore(t, unreadableOn(t, ciStream, "$KV."+bus.CIStateBucket+"."+key))

		_, err := s.Record(testwait.Context(t), contracts.CIObservation{Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA,
			CheckName: "build", CheckRunID: 73, URL: "https://github.com/example-org/example-repo/runs/73", Status: "in_progress", ObservedAt: "2026-12-24T00:00:00Z"})
		if !errors.Is(err, bus.ErrUnreadableSubject) || bus.IsCASConflict(err) {
			t.Fatalf("a head's first record over a subject the leader lists and cannot read answered %v, want bus.ErrUnreadableSubject and no conflict", err)
		}
		if _, err := s.kv().GetWithin(testwait.Context(t), key); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("reading %s after the refused write answered %v, want no record: the write was sent over an unreadable subject", key, err)
		}
		if count, _ := guardSeries(t, registry, ciStream, recordWriter); count != 1 {
			t.Fatalf("the series of the record writer reads %d, want 1", count)
		}
	})
	t.Run("A11", func(t *testing.T) {
		head := contracts.CIHead{Owner: "example-org", Repo: "example-repo", Number: "74", SHA: "5e1d000000000000000000000000000000000074"}
		key := readKey(head.Owner, head.Repo, head.Number, head.SHA)
		s, registry := guardedStore(t, unreadableOn(t, ciStream, "$KV."+bus.CIStateBucket+"."+key))

		written, err := s.requestRead(testwait.Context(t), head)
		if written || !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Fatalf("a read request over a subject the leader lists and cannot read answered written %t, %v; want the store unavailable (bus.ErrUnreadableSubject), not a request already pending", written, err)
		}
		if _, err := s.kv().GetWithin(testwait.Context(t), key); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("reading %s after the refused write answered %v, want no request: the write was sent over an unreadable subject", key, err)
		}
		if count, _ := guardSeries(t, registry, ciStream, readRequestWriter); count != 1 {
			t.Fatalf("the series of the read request writer reads %d, want 1", count)
		}
	})
	t.Run("A18", func(t *testing.T) {
		job := contracts.JobAttempt{Owner: "example-org", Repo: "example-repo", SHA: "5e1d000000000000000000000000000000000075", JobID: 75, Attempt: 2}
		key := pendingJobsKey(job.Owner, job.Repo, job.SHA)
		s, registry := guardedStore(t, unreadableOn(t, ciStream, "$KV."+bus.CIStateBucket+"."+key))

		_, err := s.NoteJobAttempt(testwait.Context(t), job)
		if !errors.Is(err, bus.ErrUnreadableSubject) || bus.IsCASConflict(err) {
			t.Fatalf("a commit's first pending-jobs entry over a subject the leader lists and cannot read answered %v, want bus.ErrUnreadableSubject and no conflict", err)
		}
		if _, err := s.kv().GetWithin(testwait.Context(t), key); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("reading %s after the refused write answered %v, want no entry: the write was sent over an unreadable subject", key, err)
		}
		if count, _ := guardSeries(t, registry, ciStream, pendingJobsWriter); count != 1 {
			t.Fatalf("the series of the pending-jobs writer reads %d, want 1", count)
		}
	})
	t.Run("A18_reader", func(t *testing.T) {
		job := contracts.JobAttempt{Owner: "example-org", Repo: "example-repo", SHA: "5e1d000000000000000000000000000000000076", JobID: 76, Attempt: 2}
		unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.CIStateBucket)
		registry := metrics.New()
		s := openStore(t, bustest.Connect(t, unread.URL()), WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry)))
		if err := s.notePending(testwait.Context(t), job); err != nil {
			t.Fatalf("note the job: %v", err)
		}
		unread.Fail(bustest.LastRead, testnats.KVSubject(bus.CIStateBucket, pendingJobsKey(job.Owner, job.Repo, job.SHA)), -1)

		pending, err := s.readPending(testwait.Context(t), job.Owner, job.Repo, job.SHA)
		if !errors.Is(err, bus.ErrUnreadableSubject) || len(pending.Jobs) != 0 {
			t.Fatalf("reading the pending jobs of a subject the leader lists and cannot read answered %v, %v; want bus.ErrUnreadableSubject, not an absent entry, which has a head's first record made without its pending jobs", pending.Jobs, err)
		}
		if count, _ := guardSeries(t, registry, ciStream, pendingJobsWriter); count != 1 {
			t.Fatalf("the series of the pending-jobs writer reads %d, want 1", count)
		}
	})
}
