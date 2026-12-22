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
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The daemon's start read waits for the GitHub consumer to apply every message the notification
// stream held at the start (the daemon's awaitGitHubBacklog): GitHubCaughtUp, read against the
// stream's last sequence then (GitHubTarget), says so once the consumer's ack floor reaches it, or
// once nothing on its filter subjects waits for it. Three GitHub messages wait at the start. The
// consumer is behind while they wait, while it holds them delivered and not acknowledged - in their
// handlers - with nothing else waiting, and while two of them are acknowledged; it is caught up once
// the third is, though a fourth published since waits. Against a later position past which the
// stream holds only a Dispatch event, which the GitHub consumer does not take, it is caught up once
// it has acknowledged the fourth, though its ack floor never reaches that position, and stays
// caught up while a sixth GitHub message, published after that position, is delivered and naked
// for a retry: that message holds the ack floor below the position, but nothing at or before it
// waits. Against the position after the sixth, the same naked message is one the start read waits
// for, so the consumer is behind.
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
		ReadDispatchLog:          dispatchtest.NoStoredEventLogReader(t, "the caught-up consumers"),
		RepairGitHub:             githubtest.NoCoverageRepair(t, "the caught-up consumers"),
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
	github := func(n int) string { return drainSubjectPrefix + ".pr." + strconv.Itoa(n) + ".synchronize" }
	for n := 1; n <= 3; n++ {
		publish(github(n))
	}
	atStart, err := consumers.GitHubTarget(ctx)
	if err != nil || atStart.Through != 3 {
		t.Fatalf("UNKNOWN: the stream's last sequence at the start is %d (%v), want 3: the case's premise", atStart.Through, err)
	}
	caughtUp := func(target intake.GitHubCatchUpTarget, want bool, when string) {
		t.Helper()
		read, err := consumers.GitHubCaughtUp(ctx, target)
		if err != nil {
			t.Fatalf("GitHubCaughtUp(%d) %s: %v", target.Through, when, err)
		}
		if read.CaughtUp != want {
			t.Fatalf("GitHubCaughtUp(%d) %s = %+v, want caught up %t", target.Through, when, read, want)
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
	later, err := consumers.GitHubTarget(ctx)
	if err != nil || later.Through != 5 {
		t.Fatalf("UNKNOWN: the stream's last sequence is %d (%v), want 5: the case's premise", later.Through, err)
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
	caughtUp(later, true, "with a GitHub message after the position naked for a retry")
	latest, err := consumers.GitHubTarget(ctx)
	if err != nil || latest.Through != 6 {
		t.Fatalf("UNKNOWN: the stream's last sequence is %d (%v), want 6: the case's premise", latest.Through, err)
	}
	caughtUp(latest, false, "with the GitHub message at the position naked for a retry")
}
