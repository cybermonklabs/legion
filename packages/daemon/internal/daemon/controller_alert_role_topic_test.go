package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A controller notice of each alert kind goes to the daemon's alert route and is never published
// to the controller's role topic, notifications.role.legion-legion-controller, nor to any other
// listener topic. The control is a wake queued beside it and run in the same drain by the same
// executor: it is published to the role topic, so a publish of the alert there would be seen too.
func TestAnAlertIsNeverPublishedToTheControllersRoleTopic(t *testing.T) {
	t.Parallel()
	for _, notice := range alertKinds {
		t.Run(string(notice.Kind), func(t *testing.T) {
			t.Parallel()
			if class, _ := record.ControllerNoticeClass(notice.Kind); class != record.ClassAlert {
				t.Fatalf("%s is class %q, want an alert", notice.Kind, class)
			}
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, time.Now)
			topic := &pubsubStandin{}
			runner.alerts = alertRouteTo(t, &logged, topic)
			now := time.Now()
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-208", notice, now))
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION",
				record.ControllerNotice{Kind: record.TickNotice, Reason: "the admission tick"}, now))

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}

			if attempted := listener.attemptedTopics(); !slices.Equal(attempted, []string{controllerRoleTopic}) {
				t.Fatalf("publishes asked for on %v, want one, the wake's, on %s: an alert reaches no listener topic", attempted, controllerRoleTopic)
			}
			var kinds []string
			for _, published := range listener.publishes() {
				if published.Payload == nil {
					t.Fatalf("published %+v with no payload", published)
				}
				var payload struct {
					Kind  string `json:"kind"`
					Class string `json:"class"`
				}
				if err := json.Unmarshal([]byte(*published.Payload), &payload); err != nil {
					t.Fatalf("decode the published payload %q: %v", *published.Payload, err)
				}
				if payload.Class == string(record.ClassAlert) {
					t.Errorf("published the alert %s to %s, want it on the alert route alone", payload.Kind, published.Topic)
				}
				kinds = append(kinds, payload.Kind)
			}
			if !slices.Equal(kinds, []string{string(record.TickNotice)}) {
				t.Fatalf("published the kinds %v to the controller, want the wake %s alone", kinds, record.TickNotice)
			}
			if _, messages := topic.state(); len(messages) != 1 || messages[0]["summary"] == "" {
				t.Fatalf("the alert topic took %v, want the alert once", messages)
			}
			if rows := outboxRows(t, runner.pool); rows != 1 {
				t.Fatalf("%d outbox rows before the controller takes its wake, want the wake alone", rows)
			}
			published := listener.publishes()[0]
			takePublishedNotice(t, runner, outboxPublish{topic: published.Topic, key: published.DedupeKey}, time.Now())
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatalf("finish the wake after its take: %v", err)
			}
			if rows := outboxRows(t, runner.pool); rows != 0 {
				t.Fatalf("%d outbox rows after the controller take, want both rows finished", rows)
			}
		})
	}
}
