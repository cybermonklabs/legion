package intake

import (
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// The copies are stored first, so a filter that takes one hands it over before the event. The
// subjects are literals, so a builder that respells a form fails here rather than moving with it.
func TestTheIntakeTakesNoPerSessionCopy(t *testing.T) {
	t.Parallel()
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	spec := consumerSpec(&lockedBuffer{})
	if _, err := OpenConsumers(t.Context(), js, testpg.ForProject(migratedPool(t)), spec); err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	for _, subject := range []string{
		"notifications.dispatch.agent.CAPTURE.ses_a",
		"notifications.dispatch.agent._.ses_b",
		"notifications.github._._.merge_state.ses_a.sjawhar.legion.42",
	} {
		publish(t, js, subject, []byte(`{}`))
	}
	// The GitHub intake consumer is gone (4e533335114); TestNoIntakeConsumerHearsAGitHubPullRequestNotification
	// holds that no consumer takes its pull request event.
	for _, intake := range []struct{ consumer, event string }{
		{dispatchConsumerName(spec.Project), "notifications.dispatch.issue.CAPTURE-3.issue.updated"},
	} {
		publish(t, js, intake.event, []byte(`{}`))
		consumer, err := stream.Consumer(t.Context(), intake.consumer)
		if err != nil {
			t.Fatalf("look up %s: %v", intake.consumer, err)
		}
		batch, err := consumer.Fetch(1, jetstream.FetchContext(testwait.Context(t)))
		if err != nil {
			t.Fatalf("fetch from %s: %v", intake.consumer, err)
		}
		var heard []string
		for msg := range batch.Messages() {
			heard = append(heard, msg.Subject())
		}
		if len(heard) != 1 || heard[0] != intake.event {
			t.Errorf("%s handed over %q first, want %s: its filters take a per-session copy", intake.consumer, heard, intake.event)
		}
		if info := consumerInfo(t, stream, intake.consumer); info.NumPending != 0 {
			t.Errorf("%s leaves %d messages pending past %s, want none: its filters take a per-session copy", intake.consumer, info.NumPending, intake.event)
		}
	}
}
