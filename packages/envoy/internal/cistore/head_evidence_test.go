package cistore

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func evidenceHead(h head) contracts.CIHead {
	return contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
}

func TestHeadEvidenceBatchSizeRefusalWritesNothing(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		name := "new record"
		if held {
			name = "record holding statuses"
		}
		t.Run(name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			writer := dispatchWriter(t, conn)
			h := statusHead
			if held {
				putRecord(t, s, h, func(st *State) {
					st.Checks = nil
					st.Suites = nil
					st.Statuses = map[string]Status{"ci/held": {Context: "ci/held", State: "success"}}
				})
			}
			var before []byte
			var revision uint64
			if held {
				entry, err := s.watcher.KV().GetFromLeader(t.Context(), h.key())
				if err != nil {
					t.Fatal(err)
				}
				before, revision = bytes.Clone(entry.Value()), entry.Revision()
			}
			tooBig := h.status("ci/large", "failure", "2026-12-01T00:05:00Z")
			tooBig.Description = strings.Repeat("x", maxRecordBytes)
			changed, err := writer.RecordHeadStatuses(t.Context(), evidenceHead(h),
				[]contracts.StatusObservation{h.status("ci/small", "success", "2026-12-01T00:05:00Z"), tooBig})
			if changed || !errors.Is(err, bus.ErrTooLarge) {
				t.Fatalf("oversized group = changed %v, %v; want no change and size refusal", changed, err)
			}
			entry, err := s.watcher.KV().GetFromLeader(t.Context(), h.key())
			if !held {
				if !errors.Is(err, nats.ErrKeyNotFound) {
					t.Fatalf("refused group created a record: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if entry.Revision() != revision || !bytes.Equal(before, entry.Value()) {
				t.Fatal("size refusal rewrote the record, dropped statuses or marked it overflowed")
			}
		})
	}
}

func TestHeadEvidenceBatchKeepsTheRecordsWebhookMarkAndRepository(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	fake := standingFake()
	writer.store.clock = stampsOn(t, fake)
	h := statusHead
	const before = int64(1234)
	putRecord(t, s, h, func(st *State) {
		st.Webhook, st.WebhookAt, st.LastEventAt = true, 0, before
		st.RepositoryID, st.RepositoryNodeID = "held", "held-node"
		st.Statuses = map[string]Status{"ci/build": {Context: "ci/build", State: "success", CreatedAt: "2026-12-01T00:05:00Z"}}
	})
	changed, err := writer.RecordHeadStatuses(t.Context(), evidenceHead(h), []contracts.StatusObservation{
		h.status("ci/build", "failure", "2026-12-01T00:04:00Z"),
		h.status("ci/lint", "success", "2026-12-01T00:06:00Z"),
	})
	if !changed || err != nil {
		t.Fatalf("group = changed %v, %v", changed, err)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if !st.Webhook || st.WebhookAt != before || st.LastEventAt != fake.Now().UnixMilli() || st.RepositoryID != "held" || st.RepositoryNodeID != "held-node" {
		t.Fatalf("the read changed the record's marks or identity: webhook %v at %d, last event %d, repository %s/%s", st.Webhook, st.WebhookAt, st.LastEventAt, st.RepositoryID, st.RepositoryNodeID)
	}
	if st.Statuses["ci/build"].State != "success" || st.Statuses["ci/lint"].State != "success" {
		t.Fatalf("the read left statuses %+v, want the newer ci/build kept and ci/lint added", st.Statuses)
	}
}

func TestHeadEvidenceBatchRetryDoesNotKeepEarlierChangedResult(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	fake, steps, start := onBackoffFake(writer.store)
	h := statusHead
	putRecord(t, s, h, func(st *State) {
		st.Statuses = map[string]Status{"ci/build": {Context: "ci/build", State: "error", CreatedAt: "2026-12-01T00:04:00Z"}}
	})
	other := dispatchWriter(t, conn)
	attempts := 0
	var newerRevision uint64
	writer.store.casHook = func(string) {
		attempts++
		if attempts == 1 {
			if _, err := other.RecordStatus(t.Context(), h.status("ci/build", "success", "2026-12-01T00:06:00Z")); err != nil {
				t.Error(err)
			}
			newerRevision = getRecord(t, s, h.key()).revision
		}
	}
	var changed bool
	var err error
	drive(t, fake, steps, start, func() {
		changed, err = writer.RecordHeadStatuses(t.Context(), evidenceHead(h),
			[]contracts.StatusObservation{h.status("ci/build", "failure", "2026-12-01T00:05:00Z")})
	})
	if changed || err != nil || attempts != 1 {
		t.Fatalf("retried stale group = changed %v, %v, %d write attempts; want no change and only the conflicted attempt", changed, err, attempts)
	}
	stored := getRecord(t, s, h.key())
	if stored.revision != newerRevision || stored.state.Statuses["ci/build"].State != "success" {
		t.Fatal("retried read rewrote the newer status that landed between its attempts")
	}
}

func TestHeadEvidenceBatchInvalidStatusLeavesFittingPeers(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	h := statusHead
	changed, err := writer.RecordHeadStatuses(t.Context(), evidenceHead(h),
		[]contracts.StatusObservation{h.status("", "success", ""), h.status("ci/pending", "pending", ""), h.status("ci/valid", "failure", "2026-12-01T00:05:00Z")})
	if !changed || err == nil || errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("partly invalid group = changed %v, %v; want valid changes beside invalid-item refusal", changed, err)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if len(st.Statuses) != 1 || st.Statuses["ci/valid"].State != "failure" {
		t.Fatalf("invalid items displaced a fitting peer: statuses %+v", st.Statuses)
	}
}

func TestHeadEvidenceBatchEmptyGroupDoesNotReadStorage(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	openStore(t, conn)
	writer := dispatchWriter(t, conn)
	reads := 0
	writer.store.kv = func() bus.KeyValue {
		reads++
		return bus.KeyValue{}
	}
	if changed, err := writer.RecordHeadStatuses(t.Context(), evidenceHead(statusHead), nil); changed || err != nil || reads != 0 {
		t.Fatalf("empty group = changed %v, %v, %d storage calls; want none", changed, err, reads)
	}
}

func TestHeadEvidenceBatchCombinedSizeRefusalKeepsExistingStatuses(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	h := statusHead
	putRecord(t, s, h, func(st *State) {
		st.Checks = nil
		st.Suites = nil
		st.Statuses = map[string]Status{"ci/held": {Context: "ci/held", State: "success", Description: strings.Repeat("x", maxRecordBytes-3000)}}
		st.LastEventAt = time.Now().UnixMilli()
	})
	before := getRecord(t, s, h.key())
	statuses := []contracts.StatusObservation{h.status("ci/one", "success", "2026-12-01T00:05:00Z"), h.status("ci/two", "success", "2026-12-01T00:05:00Z")}
	for i := range statuses {
		statuses[i].Description = strings.Repeat("x", 1800)
	}
	for _, status := range statuses {
		candidate := before.state
		candidate.Statuses = map[string]Status{}
		for name, held := range before.state.Statuses {
			candidate.Statuses[name] = held
		}
		candidate.Statuses[status.Context] = Status{Context: status.Context, State: status.State, Description: status.Description, CreatedAt: status.CreatedAt}
		data, err := json.Marshal(candidate)
		if err != nil || len(data) >= maxRecordBytes {
			t.Fatalf("fixture's individual status does not fit: %d bytes, %v", len(data), err)
		}
	}
	if changed, err := writer.RecordHeadStatuses(t.Context(), evidenceHead(h), statuses); changed || !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("combined statuses = changed %v, %v; want size refusal without a write", changed, err)
	}
	after := getRecord(t, s, h.key())
	if after.revision != before.revision || after.state.Overflowed || len(after.state.Statuses) != 1 || after.state.Statuses["ci/held"] != before.state.Statuses["ci/held"] {
		t.Fatal("combined refusal changed the held status or overflow mark")
	}
}
