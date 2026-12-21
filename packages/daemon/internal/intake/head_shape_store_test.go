package intake_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestInvalidWebhookHeadsDoNotReachTheOwnPullRequest(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := drainPool(t, testpg.Clone(t, "legion_head_shape_test"))
	seedDrainProject(t, pool)
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	_, _, _, handlers := daemonHandlers(drainProject, drainRunning, log)
	consumers, err := intake.OpenConsumers(ctx, js, testpg.Counted(pool), intake.ConsumerSpec{
		Project: drainProject, Repositories: []ghrepo.Repository{ghrepo.MustParse(drainRepo)},
		AckWait: testwait.Remaining(t), Logger: log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "pull request head test"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "pull request head test"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer consumers.Close()
	github, err := stream.Consumer(ctx, "legion-go-"+drainProject+"-github")
	if err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run, handlers...) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run intake: %v", err)
		}
	}()

	issue := drainChild(0)
	branch := "legion/" + issue
	at := time.Now().UTC().Truncate(time.Second)
	priorHead := strings.Repeat("a", 40)
	deliver := func(t *testing.T, event drainEvent) {
		t.Helper()
		ack, err := js.Publish(ctx, event.subject, event.data)
		if err != nil {
			t.Fatal(err)
		}
		if !testwait.Holds(testwait.Remaining(t), 10*time.Millisecond, func() bool {
			info, err := github.Info(ctx)
			return err == nil && info.AckFloor.Stream >= ack.Sequence
		}) {
			t.Fatalf("GitHub intake did not acknowledge %s at stream sequence %d", event.id, ack.Sequence)
		}
	}
	storedHead := func(t *testing.T, number int) *string {
		t.Helper()
		var head *string
		if err := pool.QueryRow(ctx, `select (select head_sha from pull_requests where repo=$1 and number=$2 and issue=$3)`, drainRepo, number, issue).Scan(&head); err != nil {
			t.Fatal(err)
		}
		return head
	}
	deliver(t, drainPullRequestEvent("prior", 100, "opened", branch, priorHead, at))
	if got := storedHead(t, 100); got == nil || *got != priorHead {
		t.Fatalf("the valid opening stored head %v, want %s", got, priorHead)
	}

	for _, tc := range []struct{ label, head string }{
		{"empty", ""}, {"malformed", strings.Repeat("g", 40)},
	} {
		for i, action := range []string{"opened", "reopened", "synchronize"} {
			t.Run(action+"/"+tc.label, func(t *testing.T) {
				number := 100
				if action == "opened" {
					// An opened delivery of an existing number is ignored even with a valid head.
					number = 101 + i
				}
				event := drainPullRequestEvent(action+"-"+tc.label, number, action, branch, tc.head, at.Add(time.Minute))
				deliver(t, event)
				if got := storedHead(t, number); action == "opened" {
					if got != nil {
						t.Errorf("invalid opened head created %s#%d at %q", drainRepo, number, *got)
					}
				} else if got == nil {
					t.Errorf("invalid %s removed %s#%d", action, drainRepo, number)
				} else if *got != priorHead {
					t.Errorf("invalid %s replaced %s#%d head with %q, want %q", action, drainRepo, number, *got, priorHead)
				}
				if got := storedHead(t, 100); got == nil || *got != priorHead {
					t.Errorf("invalid %s did not keep the prior own head %q", action, priorHead)
				}
				var applied bool
				if err := pool.QueryRow(ctx, `select exists(select 1 from processed_events where source='github' and event_id=$1)`, event.id).Scan(&applied); err != nil {
					t.Fatal(err)
				}
				if applied {
					t.Errorf("invalid %s head %q reached workflow application", action, tc.head)
				}
			})
		}
	}
	for i, action := range []string{"reopened", "synchronize"} {
		head := strings.Repeat(string(rune('b'+i)), 40)
		deliver(t, drainPullRequestEvent("valid-"+action, 100, action, branch, head, at.Add(time.Duration(i+2)*time.Minute)))
		if got := storedHead(t, 100); got == nil {
			t.Errorf("valid %s left no stored own pull request", action)
		} else if *got != head {
			t.Errorf("valid %s stored head %q, want %q", action, *got, head)
		}
	}
}
