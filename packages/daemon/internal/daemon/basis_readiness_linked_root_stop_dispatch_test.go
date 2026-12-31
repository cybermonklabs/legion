package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRemovingAParentsLegionLabelStopsARootedChild(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 2)
	r.boot()
	labelled := map[string]any{"labels": []string{"legion"}}
	parent := r.create(asSession, "Pavement repair initiative", labelled)
	r.admit(parent.Key)
	child := r.create(asSession, "Pothole report triage", labelled)
	r.admit(child.Key)
	linked := r.patch(child.Key, asPerson, map[string]any{"parent": parent.Key})
	linkedRootStopDispatchEventHandled(t, r.cfg.NatsURLs[0], r.cfg.Project, child.Key,
		r.newestEvent(child.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == linked.LastSeq }))
	before := r.record(child.Key)
	state, _ := settled(t, r.d, "read the rooted child's slot", func(api.State) bool { return true })
	if before.Tree != child.Key || linked.Parent == nil || *linked.Parent != parent.Key || before.StoppedBy != "" || !record.InWorkflow(before) ||
		state.Issues[child.Key].Slot == nil || !slices.Contains(state.Admission.Active, child.Key) {
		t.Fatalf("the linked child must still run as its own admitted tree: record %+v, state %+v", before, state.Issues[child.Key])
	}
	removed := r.patch(parent.Key, asPerson, map[string]any{"labels": []string{"waves"}})
	linkedRootStopDispatchEventHandled(t, r.cfg.NatsURLs[0], r.cfg.Project, parent.Key,
		r.newestEvent(parent.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == removed.LastSeq }))
	after := r.record(child.Key)
	if after.Tree != child.Key || after.StoppedBy != parent.Key || record.InWorkflow(after) {
		t.Fatalf("the parent's label removal did not stop the separately rooted child: before %+v, after %+v", before, after)
	}
	settled(t, r.d, "free the separately rooted child's slot", func(s api.State) bool {
		return s.Issues[child.Key].Slot == nil && !slices.Contains(s.Admission.Active, child.Key)
	})
}

func linkedRootStopDispatchEventHandled(t *testing.T, natsURL, project, issue string, event scratchEvent) {
	t.Helper()
	js, err := jetstream.New(testnats.Connect(t, natsURL))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	ctx := testwait.Context(t)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	subject := dispatchSubject(project+"."+issue, event.Type)
	var sequence uint64
	testwait.Eventually(t, fmt.Sprintf("Dispatch event %s on %s", event.factID(), subject), func() bool {
		message, err := stream.GetLastMsgForSubject(ctx, subject)
		var envelope struct {
			EventID string `json:"event_id"`
		}
		if err != nil || json.Unmarshal(message.Data, &envelope) != nil || envelope.EventID != event.factID() {
			return false
		}
		sequence = message.Sequence
		return true
	})
	dispatchHandled(t, js, project, sequence)
}
