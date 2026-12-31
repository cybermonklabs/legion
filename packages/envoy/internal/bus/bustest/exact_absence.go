package bustest

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// StreamInfoReplies forwards stream-info requests to the real server before applying a response fixture.
type StreamInfoReplies struct {
	mu       sync.Mutex
	requests []bool
	before   func(bool) error
	reply    func(bool, []byte) ([]byte, error)
	relay    *testnats.UnansweredRelay
}

func StartStreamInfoReplies(t testing.TB, target string) *StreamInfoReplies {
	t.Helper()
	conn := testnats.Connect(t, target)
	t.Cleanup(conn.Close)
	ctx := testnats.Context(t)
	fixture := &StreamInfoReplies{}
	subject := conn.NewInbox()
	sub, err := conn.Subscribe(subject, func(msg *natsgo.Msg) {
		var request struct {
			Detailed bool `json:"deleted_details"`
		}
		if len(msg.Data) != 0 {
			if err := json.Unmarshal(msg.Data, &request); err != nil {
				t.Errorf("decode stream-info request: %v", err)
				return
			}
		}
		fixture.mu.Lock()
		fixture.requests = append(fixture.requests, request.Detailed)
		before, rewrite := fixture.before, fixture.reply
		fixture.mu.Unlock()
		if before != nil {
			if err := before(request.Detailed); err != nil {
				t.Errorf("prepare stream-info reply: %v", err)
				return
			}
		}
		answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+bus.Stream, msg.Data)
		if err != nil {
			t.Errorf("read stream-info fixture: %v", err)
			return
		}
		data := answer.Data
		if rewrite != nil {
			data, err = rewrite(request.Detailed, data)
			if err != nil {
				t.Errorf("rewrite stream-info fixture: %v", err)
				return
			}
		}
		if err := msg.Respond(data); err != nil {
			t.Errorf("answer stream-info request: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("subscribe stream-info fixture: %v", err)
	}
	closed := make(chan struct{})
	sub.SetClosedHandler(func(string) { close(closed) })
	t.Cleanup(func() {
		if err := sub.Unsubscribe(); err != nil {
			t.Errorf("unsubscribe stream-info fixture: %v", err)
		}
		testwait.Receive(t, "stream-info fixture callback to finish", closed)
	})
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush stream-info fixture: %v", err)
	}
	fixture.relay = testnats.StartUnansweredRelayOn(t, target, "$JS.API.STREAM.INFO."+bus.Stream)
	fixture.relay.Misdirect(0, int(^uint(0)>>1), subject)
	return fixture
}

func (r *StreamInfoReplies) URL() string { return r.relay.URL() }

func (r *StreamInfoReplies) Hooks(before func(bool) error, reply func(bool, []byte) ([]byte, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.before, r.reply = before, reply
}

func (r *StreamInfoReplies) Detailed() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, detailed := range r.requests {
		if detailed {
			n++
		}
	}
	return n
}

// ExactAbsenceCase changes a real nine-sequence stream reply with hole 2 and target 4.
type ExactAbsenceCase struct {
	Name   string
	Absent bool
	// NewerStreamLacks says that a proof bound to the stream's epoch wraps bus.ErrNewerStreamLacksSequence.
	NewerStreamLacks bool
	// Cause, where set, is an error that the unresolved proof wraps.
	Cause        error
	PresenceOnly bool
	CIOnly       bool
	Change       func(map[string]any)
}

func (c ExactAbsenceCase) Rewrite(data []byte) ([]byte, error) {
	var response map[string]any
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, err
	}
	if response["state"] == nil || response["config"] == nil {
		return nil, fmt.Errorf("real stream-info fixture lacks state or config")
	}
	c.Change(response)
	return json.Marshal(response)
}

func ExactAbsenceCases() []ExactAbsenceCase {
	state := func(r map[string]any) map[string]any { return r["state"].(map[string]any) }
	deleted := func(r map[string]any) {
		s := state(r)
		s["messages"], s["num_deleted"], s["deleted"] = 7, 2, []uint64{2, 4}
	}
	prefix := func(r map[string]any) {
		s := state(r)
		s["first_seq"], s["messages"], s["num_deleted"], s["deleted"] = 5, 5, 0, []uint64{}
	}
	newer := func(r map[string]any) { r["created"] = "2200-01-01T00:00:00Z" }
	return []ExactAbsenceCase{
		{Name: "unreadable_target", Change: func(map[string]any) {}},
		{Name: "genuine_deletion", Absent: true, Change: deleted},
		{Name: "expired_prefix", Absent: true, Change: prefix},
		{Name: "valid_empty", Absent: true, Change: func(r map[string]any) {
			s := state(r)
			s["first_seq"], s["last_seq"], s["messages"], s["num_deleted"], s["deleted"] = 10, 9, 0, 0, []uint64{}
		}},
		{Name: "initial_empty_above_tail", Change: func(r map[string]any) {
			s := state(r)
			s["first_seq"], s["last_seq"], s["messages"], s["num_deleted"], s["deleted"] = 0, 0, 0, 0, []uint64{}
		}},
		{Name: "initial_first_one_above_tail", Change: func(r map[string]any) {
			s := state(r)
			s["first_seq"], s["last_seq"], s["messages"], s["num_deleted"], s["deleted"] = 1, 0, 0, 0, []uint64{}
		}},
		{Name: "owed_above_tail", Change: func(r map[string]any) {
			s := state(r)
			s["last_seq"], s["messages"] = 3, 2
		}},
		{Name: "lost_deleted_target", Change: func(r map[string]any) {
			deleted(r)
			state(r)["lost"] = map[string]any{"msgs": []uint64{4}, "bytes": 100}
		}},
		{Name: "lost_below_prefix", Change: func(r map[string]any) {
			prefix(r)
			state(r)["lost"] = map[string]any{"msgs": []uint64{4}, "bytes": 100}
		}},
		{Name: "lost_other_target", Absent: true, Change: func(r map[string]any) {
			deleted(r)
			state(r)["lost"] = map[string]any{"msgs": []uint64{3}, "bytes": 100}
		}},
		{Name: "replaced_identity", PresenceOnly: true, Change: func(r map[string]any) {
			deleted(r)
			r["config"].(map[string]any)["metadata"].(map[string]any)[bus.StreamIDMetadataKey] = "replacement-stream"
		}},
		{Name: "missing_identity", PresenceOnly: true, Change: func(r map[string]any) {
			deleted(r)
			delete(r["config"].(map[string]any), "metadata")
		}},
		{Name: "empty_identity", PresenceOnly: true, Change: func(r map[string]any) {
			deleted(r)
			r["config"].(map[string]any)["metadata"].(map[string]any)[bus.StreamIDMetadataKey] = ""
		}},
		{Name: "missing_epoch", CIOnly: true, Change: func(r map[string]any) { deleted(r); delete(r, "created") }},
		{Name: "older_epoch", CIOnly: true, Change: func(r map[string]any) {
			deleted(r)
			r["created"] = "2000-01-01T00:00:00Z"
		}},
		{Name: "newer_epoch_deleted_target", CIOnly: true, NewerStreamLacks: true, Change: func(r map[string]any) { deleted(r); newer(r) }},
		{Name: "newer_epoch_preferred_nonleader", CIOnly: true, Cause: bus.ErrNotFromLeader, Change: func(r map[string]any) {
			deleted(r)
			r["cluster"] = map[string]any{"leader": "other", "replicas": []any{map[string]any{"name": "other", "current": true}}}
			newer(r)
		}},
		{Name: "newer_epoch_empty_without_messages", CIOnly: true, Change: func(r map[string]any) {
			s := state(r)
			s["first_seq"], s["last_seq"], s["num_deleted"], s["deleted"] = 10, 9, 0, []uint64{}
			delete(s, "messages")
			newer(r)
		}},
		{Name: "newer_epoch_empty_without_first", CIOnly: true, Change: func(r map[string]any) {
			s := state(r)
			s["last_seq"], s["messages"], s["num_deleted"], s["deleted"] = 0, 0, 0, []uint64{}
			delete(s, "first_seq")
			newer(r)
		}},
		{Name: "newer_epoch_empty_without_last", CIOnly: true, Change: func(r map[string]any) {
			s := state(r)
			s["first_seq"], s["messages"], s["num_deleted"], s["deleted"] = 1, 0, 0, []uint64{}
			delete(s, "last_seq")
			newer(r)
		}},
		{Name: "receipt_above_final_tail", CIOnly: true, Change: func(r map[string]any) {
			deleted(r)
			state(r)["last_seq"], state(r)["messages"] = 5, 3
		}},
		{Name: "missing_cluster", Change: func(r map[string]any) { deleted(r); delete(r, "cluster") }},
		{Name: "leaderless", Change: func(r map[string]any) { deleted(r); r["cluster"] = map[string]any{"leader": ""} }},
		{Name: "preferred_nonleader", Change: func(r map[string]any) {
			deleted(r)
			r["cluster"] = map[string]any{"leader": "other", "replicas": []any{map[string]any{"name": "other", "current": true}}}
		}},
		{Name: "member_with_no_raft_node", Change: func(r map[string]any) {
			deleted(r)
			r["config"].(map[string]any)["num_replicas"] = 3
			r["cluster"] = map[string]any{"leader": "starting"}
		}},
		{Name: "wrong_response_type", Change: func(r map[string]any) { deleted(r); r["type"] = "io.nats.jetstream.api.v1.stream_msg_get_response" }},
		{Name: "api_error_with_state", Change: func(r map[string]any) {
			deleted(r)
			r["error"] = map[string]any{"code": 503, "err_code": 10008, "description": "storage unavailable"}
		}},
		{Name: "wrong_stream", Change: func(r map[string]any) { deleted(r); r["config"].(map[string]any)["name"] = "OTHER" }},
		{Name: "missing_config", Change: func(r map[string]any) { deleted(r); delete(r, "config") }},
		{Name: "missing_state", Change: func(r map[string]any) { delete(r, "state") }},
		{Name: "missing_messages", Change: func(r map[string]any) { deleted(r); delete(state(r), "messages") }},
		{Name: "missing_first", Change: func(r map[string]any) { deleted(r); delete(state(r), "first_seq") }},
		{Name: "missing_last", Change: func(r map[string]any) { deleted(r); delete(state(r), "last_seq") }},
		{Name: "missing_deleted_count", Change: func(r map[string]any) { deleted(r); delete(state(r), "num_deleted") }},
		{Name: "missing_deleted_list", Change: func(r map[string]any) { deleted(r); delete(state(r), "deleted") }},
		{Name: "truncated_deleted_list", Change: func(r map[string]any) { deleted(r); state(r)["deleted"] = []uint64{4} }},
		{Name: "duplicate_deleted", Change: func(r map[string]any) { deleted(r); state(r)["deleted"] = []uint64{4, 4} }},
		{Name: "unsorted_deleted", Change: func(r map[string]any) { deleted(r); state(r)["deleted"] = []uint64{4, 2} }},
		{Name: "deleted_outside_span", Change: func(r map[string]any) { deleted(r); state(r)["deleted"] = []uint64{0, 4} }},
		{Name: "inconsistent_deleted_count", Change: func(r map[string]any) { deleted(r); state(r)["messages"] = 8 }},
		{Name: "deleted_first_sequence", Change: func(r map[string]any) {
			s := state(r)
			s["first_seq"], s["last_seq"], s["messages"], s["num_deleted"], s["deleted"] = 4, 9, 5, 1, []uint64{4}
		}},
		{Name: "messages_exceed_span", Change: func(r map[string]any) { deleted(r); state(r)["messages"] = 10 }},
		{Name: "reversed_bounds", Change: func(r map[string]any) { deleted(r); state(r)["first_seq"] = 10 }},
		{Name: "span_overflow", Change: func(r map[string]any) {
			deleted(r)
			state(r)["first_seq"], state(r)["last_seq"] = 0, json.Number("18446744073709551615")
		}},
		{Name: "empty_bound_overflow", Change: func(r map[string]any) {
			s := state(r)
			s["first_seq"], s["last_seq"], s["messages"], s["num_deleted"], s["deleted"] = 0, json.Number("18446744073709551615"), 0, 0, []uint64{}
		}},
		{Name: "null_messages", Change: func(r map[string]any) { deleted(r); state(r)["messages"] = nil }},
		{Name: "null_deleted_count", Change: func(r map[string]any) { prefix(r); state(r)["num_deleted"] = nil }},
		{Name: "null_deleted_list", Change: func(r map[string]any) { prefix(r); state(r)["deleted"] = nil }},
		{Name: "null_lost", Change: func(r map[string]any) { deleted(r); state(r)["lost"] = nil }},
		{Name: "negative_deleted_count", Change: func(r map[string]any) { deleted(r); state(r)["num_deleted"] = -1 }},
		{Name: "fractional_messages", Change: func(r map[string]any) { deleted(r); state(r)["messages"] = 7.5 }},
		{Name: "invalid_lost_entries", Change: func(r map[string]any) {
			deleted(r)
			state(r)["lost"] = map[string]any{"msgs": []any{"4"}, "bytes": 100}
		}},
		{Name: "null_lost_entry", Change: func(r map[string]any) {
			deleted(r)
			state(r)["lost"] = map[string]any{"msgs": []any{nil}, "bytes": 100}
		}},
	}
}
