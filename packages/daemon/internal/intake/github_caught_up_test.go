package intake_test

import (
	"io"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheGitHubConsumerIsCaughtUpOnceItAcknowledgedWhatTheStreamHeld(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := testpg.ClonePool(t, "legion_intake_nul_test")
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	consumers, err := intake.OpenConsumers(ctx, js, store.NewPool(pool), intake.ConsumerSpec{
		Project: nulProject, Repositories: []ghrepo.Repository{ghrepo.MustParse(nulRepo)},
		AckWait: time.Hour, NakDelay: time.Second, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the caught-up consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the caught-up consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	publish := func(subject string) {
		t.Helper()
		if _, err := js.Publish(ctx, subject, []byte(`{}`)); err != nil {
			t.Fatalf("publish %s: %v", subject, err)
		}
	}
	lastSequence := func() (int64, error) {
		point, err := consumers.StreamPoint(ctx)
		return int64(point.Seq), err
	}
	github := func(n int) string { return drainSubjectPrefix + ".pr." + strconv.Itoa(n) + ".synchronize" }
	for n := 1; n <= 3; n++ {
		publish(github(n))
	}
	atStart, err := lastSequence()
	if err != nil || atStart != 3 {
		t.Fatalf("UNKNOWN: the stream's last sequence at the start is %d (%v), want 3: the case's premise", atStart, err)
	}
	caughtUp := func(through int64, want bool, when string) {
		t.Helper()
		read, err := consumers.GitHubCaughtUp(ctx, through, new(intake.GitHubCatchUpProbe))
		if err != nil {
			t.Fatalf("GitHubCaughtUp(%d) %s: %v", through, when, err)
		}
		if read.Waiting != 0 && read.Probed {
			t.Fatalf("GitHubCaughtUp(%d) %s ran a store probe with %d waiting", through, when, read.Waiting)
		}
		if read.CaughtUp != want {
			t.Fatalf("GitHubCaughtUp(%d) %s = %+v, want caught up %t", through, when, read, want)
		}
	}
	caughtUp(atStart, false, "with three messages of the start waiting")
	consumer, err := stream.Consumer(ctx, "legion-go-"+nulProject+"-github")
	if err != nil {
		t.Fatalf("read the GitHub consumer: %v", err)
	}
	batch, err := consumer.Fetch(3, jetstream.FetchMaxWait(10*time.Second))
	if err != nil {
		t.Fatalf("fetch three messages: %v", err)
	}
	var held []jetstream.Msg
	for message := range batch.Messages() {
		held = append(held, message)
	}
	if len(held) != 3 {
		t.Fatalf("UNKNOWN: the GitHub consumer delivered %d messages, want the three of the start: the case's premise", len(held))
	}
	caughtUp(atStart, false, "with the three delivered and in their handlers")
	for _, message := range held[:2] {
		if err := message.DoubleAck(ctx); err != nil {
			t.Fatalf("acknowledge a message: %v", err)
		}
	}
	caughtUp(atStart, false, "with two of the three acknowledged")
	publish(github(4))
	if err := held[2].DoubleAck(ctx); err != nil {
		t.Fatalf("acknowledge the third message: %v", err)
	}
	caughtUp(atStart, true, "with the three acknowledged and a fourth published since waiting")

	publish("notifications.dispatch.issue." + nulProject + "." + nulIssue + ".issue.updated")
	later, err := lastSequence()
	if err != nil || later != 5 {
		t.Fatalf("UNKNOWN: the stream's last sequence is %d (%v), want 5: the case's premise", later, err)
	}
	caughtUp(later, false, "with the fourth waiting")
	batch, err = consumer.Fetch(1, jetstream.FetchMaxWait(10*time.Second))
	if err != nil {
		t.Fatalf("fetch the fourth message: %v", err)
	}
	for message := range batch.Messages() {
		if err := message.DoubleAck(ctx); err != nil {
			t.Fatalf("acknowledge the fourth message: %v", err)
		}
	}
	caughtUp(later, true, "with every GitHub message acknowledged and a Dispatch event last")

	publish(github(6))
	batch, err = consumer.Fetch(1, jetstream.FetchMaxWait(10*time.Second))
	if err != nil {
		t.Fatalf("fetch the sixth message: %v", err)
	}
	naked := 0
	for message := range batch.Messages() {
		if err := message.NakWithDelay(time.Hour); err != nil {
			t.Fatalf("nak the sixth message: %v", err)
		}
		naked++
	}
	if naked != 1 {
		t.Fatalf("UNKNOWN: the GitHub consumer delivered %d messages, want the sixth: the case's premise", naked)
	}
	caughtUp(later, false, "with a later unacknowledged delivery and the ack floor short of the cut")
	latest, err := lastSequence()
	if err != nil || latest != 6 {
		t.Fatalf("UNKNOWN: the stream's last sequence is %d (%v), want 6: the case's premise", latest, err)
	}
	caughtUp(latest, false, "with the GitHub message at the position naked for a retry")
}
