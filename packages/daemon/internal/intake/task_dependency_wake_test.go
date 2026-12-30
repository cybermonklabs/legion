package intake

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

var dependencyWakeReload = IssueHint{Issue: "TT-1", Event: 7001, Kind: "workflow.task.dependency_changed", Reload: true}

func dependencyWakeExample(t *testing.T) []byte {
	t.Helper()
	example, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-events", "task-dependency-wake.json"))
	if err != nil {
		t.Fatalf("read the shared example of a task dependency wake: %v", err)
	}
	return example
}

func withDependencyWakeEvent(t *testing.T, wake, event []byte) []byte {
	t.Helper()
	payload, err := json.Marshal(string(event))
	if err != nil {
		t.Fatalf("encode the event of a wake: %v", err)
	}
	return withFields(t, wake, map[string]json.RawMessage{"payload": payload})
}

func receiveDependencyWake(t *testing.T, wake []byte) (offered []IssueHint, recoveries int) {
	t.Helper()
	var envelope envoyEnvelope
	if err := json.Unmarshal(wake, &envelope); err != nil {
		t.Fatalf("decode the envelope of a wake: %v", err)
	}
	spec := consumerSpec(&lockedBuffer{})
	spec.Project = "TT"
	spec.DispatchGap = func() { recoveries++ }
	spec.HandoffIssue = func(_ context.Context, hint IssueHint, _ func(error)) bool {
		offered = append(offered, hint)
		return true
	}
	consumers := Consumers{spec: spec}
	delivery := newDelivery(t, dispatchConsumerName(spec.Project), envelope.Topic, wake, 1, spec.Clock.Now())
	if !consumers.handoffIssue(t.Context(), delivery, &delivery.metadata, consumerRun{spec: spec, remade: &remadeFailures{}}, &consumerProgress{}) {
		t.Fatalf("the issue receiver passed over the wake on %s", envelope.Topic)
	}
	return offered, recoveries
}

func TestTheTaskDependencyWakeThatDispatchSendsReloadsItsIssue(t *testing.T) {
	t.Parallel()
	offered, recoveries := receiveDependencyWake(t, dependencyWakeExample(t))
	if !slices.Equal(offered, []IssueHint{dependencyWakeReload}) || recoveries != 0 {
		t.Fatalf("the shared example offered %+v and asked for %d reads of the issue list, want %+v and none",
			offered, recoveries, dependencyWakeReload)
	}
}

func TestATaskDependencyWakeOfAnOlderDispatchWithoutASeqReloadsItsIssue(t *testing.T) {
	t.Parallel()
	wake := withDependencyWakeEvent(t, dependencyWakeExample(t),
		[]byte(`{"id":7001,"issue_key":"TT-1","project":"TT","type":"workflow.task.dependency_changed"}`))
	offered, recoveries := receiveDependencyWake(t, wake)
	if !slices.Equal(offered, []IssueHint{dependencyWakeReload}) || recoveries != 0 {
		t.Fatalf("a wake without a seq offered %+v and asked for %d reads of the issue list, want %+v and none",
			offered, recoveries, dependencyWakeReload)
	}
}

func TestATaskDependencyWakeWithAnotherSeqIsRefused(t *testing.T) {
	t.Parallel()
	example := dependencyWakeExample(t)
	var envelope envoyEnvelope
	if err := json.Unmarshal(example, &envelope); err != nil {
		t.Fatalf("decode the shared example of a task dependency wake: %v", err)
	}
	event := withFields(t, []byte(envelope.Payload), map[string]json.RawMessage{"seq": json.RawMessage("2")})
	offered, recoveries := receiveDependencyWake(t, withDependencyWakeEvent(t, example, event))
	if len(offered) != 0 || recoveries != 1 {
		t.Fatalf("a wake with seq 2 offered %+v and asked for %d reads of the issue list, want no offer and one read", offered, recoveries)
	}
}
