package bus

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestAPrivateEventsMessageIdentityAgreesWithItsPublicFormAndFastBatch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ topic, identity string }{
		{"private.BB.notifications.dispatch.issue.BB-1.issue.updated", "private.BB.notifications.dispatch.issue.BB-1.issue.updated"},
		{"private.BB.notifications.dispatch.issue.BB.BB-1.issue.updated", "notifications.dispatch.issue.BB.BB-1.issue.updated"},
		{"private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed", "notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"},
		{"private.BB.notifications.dispatch.project.BB.project.updated", "notifications.dispatch.project.BB.project.updated"},
		{"private.BB.notifications.dispatch.project.BB.project.access_changed", "notifications.dispatch.project.BB.project.access_changed"},
		{"private.BB.notifications.dispatch.document.BB.design-md.artifact.version", "notifications.dispatch.document.BB.design-md.artifact.version"},
		{"private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded", "notifications.dispatch.record.BB.BB-1.plan.recorded"},
		{"private.BB.notifications.dispatch.record.BB.BB-1.step.recorded", "notifications.dispatch.record.BB.BB-1.step.recorded"},
		{"private.AA.notifications.dispatch.issue.BB.BB-1.issue.updated", "private.AA.notifications.dispatch.issue.BB.BB-1.issue.updated"},
		{"private.AA.notifications.dispatch.project.BB.project.updated", "private.AA.notifications.dispatch.project.BB.project.updated"},
		{"private.AA.notifications.dispatch.document.BB.design-md.artifact.version", "private.AA.notifications.dispatch.document.BB.design-md.artifact.version"},
		{"private.AA.notifications.dispatch.record.BB.BB-1.plan.recorded", "private.AA.notifications.dispatch.record.BB.BB-1.plan.recorded"},
	} {
		item := contracts.Envelope{Source: "dispatch", EventID: "event-id-is-not-the-key", DedupeKey: "dispatch-17", Topic: row.topic, Payload: "{}"}
		want := "dispatch-17:" + row.identity
		if got := StoredMsgID(item); got != want {
			t.Errorf("single identity for %s = %q, want %q", row.topic, got, want)
		}
		if row.topic != row.identity {
			public := item
			public.Topic = row.identity
			if got := StoredMsgID(public); got != want {
				t.Errorf("public identity for %s = %q, want %q", public.Topic, got, want)
			}
		}
		message, err := batchMessage(item)
		if err != nil {
			t.Fatal(err)
		}
		if got := message.Header.Get(nats.MsgIdHdr); got != want || message.Subject != row.topic {
			t.Errorf("batch for %s = %s under %q, want same subject under %q", row.topic, message.Subject, got, want)
		}
	}
}
