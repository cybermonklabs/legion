package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (r *ownerStepsRig) holds(key string, reason record.HoldReason) {
	r.t.Helper()
	if got := r.d.state().Issues[key]; string(got.Phase) != string(phase.Held) || got.HoldReason != string(reason) {
		r.t.Fatalf("%s stands in %s held for %q, want held for %q", key, got.Phase, got.HoldReason, reason)
	}
}

func issueFactsOf(events []loggedEvent) []intake.DispatchIssue {
	var issues []intake.DispatchIssue
	for _, event := range events {
		if issue, ok := event.fact.(intake.DispatchIssue); ok {
			issues = append(issues, issue)
		}
	}
	return issues
}

func loggedEventsAfter(t *testing.T, client *dispatch.HTTPClient, key string, after int64) []loggedEvent {
	t.Helper()
	raw, err := client.EventsAfter(context.Background(), key, after)
	if err != nil {
		t.Fatalf("read the events of %s after %d: %v", key, after, err)
	}
	project := claim.ProjectOfKey(key)
	entries, err := decodeEventLog(project, key, raw)
	if err != nil {
		t.Fatalf("decode the events of %s after %d: %v", key, after, err)
	}
	events := make([]loggedEvent, len(entries))
	for i, entry := range entries {
		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw[i], &head); err != nil {
			t.Fatalf("read the type of the event %d of %s: %v", entry.seq, key, err)
		}
		events[i] = loggedEvent{seq: entry.seq, kind: head.Type}
		if entry.issue != nil {
			events[i].fact = *entry.issue
			continue
		}
		fact, _, err := intake.DecodeDispatchEvent(project, key, raw[i])
		if err != nil {
			t.Fatalf("decode the event %d of %s (%s) as the consumer does: %v", entry.seq, key, head.Type, err)
		}
		events[i].fact = fact
	}
	return events
}

type loggedEvent struct {
	seq  int64
	kind string
	fact intake.Fact
}
