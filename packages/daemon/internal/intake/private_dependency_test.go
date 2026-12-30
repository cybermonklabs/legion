package intake

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestBothDaemonIntakeModesReceiveTheirPrivateDependencyWake(t *testing.T) {
	t.Parallel()
	for _, scoped := range []bool{false, true} {
		name := "default"
		if scoped {
			name = "scoped"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			js := testnats.JetStream(t)
			stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
			spec := consumerSpec(&lockedBuffer{})
			spec.Scoped = scoped
			spec.HandlerLimit, _ = HandlerLimitFor(spec.AckWait)
			hints := make(chan IssueHint, 2)
			spec.HandoffIssue = func(_ context.Context, hint IssueHint, done func(error)) bool {
				hints <- hint
				done(nil)
				return true
			}
			consumers := openIntake(t, js, migratedPool(t), spec)
			defer consumers.Close()
			if err := consumers.StartDispatch(ctx); err != nil {
				t.Fatal(err)
			}
			wake, err := json.Marshal(report.NewTaskDependencyWake(71, "CAPTURE-3", "CAPTURE"))
			if err != nil {
				t.Fatal(err)
			}
			const subject = "private.CAPTURE.notifications.dispatch.issue.CAPTURE.CAPTURE-3.workflow.task.dependency_changed"
			body, err := json.Marshal(map[string]any{
				"event_id": "dispatch-71", "source": "dispatch", "source_event_id": "71", "trace_id": "dispatch-71",
				"topic": subject, "dedupe_key": "dispatch-71:dependency:CAPTURE-3", "issued_at": 1,
				"payload_summary": "CAPTURE-3 task dependency changed", "payload": string(wake),
			})
			if err != nil {
				t.Fatal(err)
			}
			stored := publish(t, js, subject, body)
			hint := testwait.Receive(t, "the authorized private dependency wake", hints)
			if hint.Issue != "CAPTURE-3" || hint.Event != 71 || hint.Revision != 0 || !hint.Reload {
				t.Fatalf("private dependency handoff = %+v", hint)
			}
			durable := dispatchConsumerName(spec.Project)
			if scoped {
				durable = consumernames.DaemonConsumerName(spec.Project, consumernames.DaemonPrivateDispatch)
			}
			assertAcknowledgedThrough(t, stream, durable, stored)
			if !consumers.wantsDelivery(subject) {
				t.Fatal("own-project private dependency wake was excluded after handoff")
			}
		})
	}
}

func TestBothDaemonIntakeModesReceiveTheWakesOnTheirPrivateSubject(t *testing.T) {
	t.Parallel()
	const private = "private.CAPTURE." + legionWakeSubject
	for _, scoped := range []bool{false, true} {
		name := "default"
		if scoped {
			name = "scoped"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			js := testnats.JetStream(t)
			stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
			spec := consumerSpec(&lockedBuffer{})
			spec.Scoped = scoped
			durable, privateDurable := wakeConsumerName(spec.Project), wakeConsumerName(spec.Project)
			if scoped {
				privateDurable = consumernames.DaemonConsumerName(spec.Project, consumernames.DaemonPrivateWake)
			}
			if _, err := stream.CreateConsumer(testwait.Context(t), jetstream.ConsumerConfig{
				Durable: durable, FilterSubject: legionWakeSubject, AckPolicy: jetstream.AckExplicitPolicy, AckWait: spec.AckWait,
			}); err != nil {
				t.Fatalf("create the wake consumer as an earlier daemon does: %v", err)
			}
			sessions := make(chan string, 4)
			consumers := openIntake(t, js, migratedPool(t), spec)
			defer consumers.Close()
			stop := runConsumers(t, consumers, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
				wake, _ := fact.(ListenerWake)
				sessions <- wake.Session
				return Result{}, nil
			}))
			defer stop()

			publish(t, js, "private.OTHER."+legionWakeSubject, nativeWakeEnvelope(t, "ses_of_another_project"))
			first := publish(t, js, private, nativeWakeEnvelope(t, "ses_private"))
			assertAcknowledgedThrough(t, stream, privateDurable, first)
			second := publish(t, js, legionWakeSubject, nativeWakeEnvelope(t, "ses_shared"))
			assertAcknowledgedThrough(t, stream, durable, second)
			stop()
			var got []string
			for len(sessions) > 0 {
				got = append(got, <-sessions)
			}
			if !slices.Equal(got, []string{"ses_private", "ses_shared"}) {
				t.Fatalf("the daemon applied the wakes of %q, want its own project's two in the order they were stored", got)
			}
		})
	}
}
