package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type standInBacklog struct {
	last     int64
	behind   int
	waiting  uint64
	mu       sync.Mutex
	reads    int
	throughs []int64
	caught   atomic.Bool
}

func (b *standInBacklog) StreamPoint(context.Context) (intake.StreamPoint, error) {
	return intake.StreamPoint{Seq: uint64(b.last)}, nil
}

func (b *standInBacklog) GitHubCaughtUp(_ context.Context, through int64, _ *intake.GitHubCatchUpProbe) (intake.GitHubCatchUp, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reads++
	b.throughs = append(b.throughs, through)
	if b.behind >= 0 && b.reads > b.behind {
		b.caught.Store(true)
		return intake.GitHubCatchUp{CaughtUp: true}, nil
	}
	return intake.GitHubCatchUp{Waiting: b.waiting}, nil
}

func startAfterBacklog(t *testing.T, backlog githubBacklog, caught func() bool, bound time.Duration) (*syncBuffer, bool) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	holdingUnknown(captureInTesting)(t, pool)
	seedSecondIssue(t, pool)
	updated := time.Date(2026, 12, 19, 20, 2, 56, 0, time.UTC)
	closed := currentAnswer
	closed.state = "closed"
	var early atomic.Bool
	api := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		if !caught() {
			early.Store(true)
		}
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/86":
			w.Write([]byte(closed.json(86, "CAPTURE-1", updated)))
		case "/repos/acme/widgets/pulls/87":
			w.Write([]byte(currentAnswer.json(87, "CAPTURE-2", updated)))
		default:
			http.NotFound(w, r)
		}
	}})
	logs := &syncBuffer{}
	w := readRuntime(pool, api.URL, slog.New(slog.NewJSONHandler(logs, nil)))
	w.githubBacklog, w.catchUpBound, w.catchUpEvery = backlog, bound, 5*time.Millisecond
	w.readIssuesAtStart(context.Background())
	if row := row86(t, pool); row == nil || row.State != record.PullRequestClosed {
		t.Fatalf("the start left #86 at %+v, want closed", row)
	}
	return logs, early.Load()
}

func TestTheStartReadWaitsForTheGitHubBacklog(t *testing.T) {
	t.Parallel()
	backlog := &standInBacklog{last: 94_392, behind: 3, waiting: 3}
	logs, early := startAfterBacklog(t, backlog, backlog.caught.Load, time.Minute)
	if early {
		t.Fatal("the start read asked GitHub for a pull request while the GitHub consumer was behind the stream")
	}
	backlog.mu.Lock()
	reads, throughs := backlog.reads, backlog.throughs
	backlog.mu.Unlock()
	if reads != 4 {
		t.Fatalf("the start read read the GitHub consumer %d times, want 4: three behind, the fourth caught up", reads)
	}
	for _, through := range throughs {
		if through != 94_392 {
			t.Fatalf("the start read read the GitHub consumer against %v, want the stream's last sequence 94392 each time", throughs)
		}
	}
	assertBacklogLines(t, logs, true)
}

func TestTheStartReadReadsAfterItsBoundAndSaysSo(t *testing.T) {
	t.Parallel()
	backlog := &standInBacklog{last: 94_392, behind: -1, waiting: 94_392}
	logs, _ := startAfterBacklog(t, backlog, func() bool { return true }, 50*time.Millisecond)
	warned := loggedMessages(t, logs.String(), "start read: the GitHub backlog was not caught up; reading anyway")
	if len(warned) != 1 || warned[0]["pending"] != float64(94_392) || warned[0]["through"] != float64(94_392) {
		t.Fatalf("the start read logged %v, want one warning that it reads anyway, with 94392 pending against 94392", warned)
	}
	assertBacklogLines(t, logs, false)
}

func TestTheStartReadBoundsAnUnansweredPollAfterTheQuietProbeFails(t *testing.T) {
	t.Parallel()
	backlog := &quietFailedProbe{}
	logs, _ := startAfterBacklog(t, backlog, func() bool { return true }, 100*time.Millisecond)
	if backlog.probes != 1 || backlog.polls == 0 || !backlog.bounded {
		t.Fatalf("startup made %d probes and %d later polls, bounded=%t, want one failed probe followed by a poll that receives the startup deadline",
			backlog.probes, backlog.polls, backlog.bounded)
	}
	assertBacklogLines(t, logs, false)
}

type quietFailedProbe struct {
	probe   *intake.GitHubCatchUpProbe
	probes  int
	polls   int
	bounded bool
}

func (*quietFailedProbe) StreamPoint(context.Context) (intake.StreamPoint, error) {
	return intake.StreamPoint{Seq: 1}, nil
}

func (b *quietFailedProbe) GitHubCaughtUp(ctx context.Context, _ int64, probe *intake.GitHubCatchUpProbe) (intake.GitHubCatchUp, error) {
	if probe != nil && probe != b.probe {
		b.probe = probe
		b.probes++
		return intake.GitHubCatchUp{Probed: true}, errors.New("the leader did not confirm the cut")
	}
	b.polls++
	select {
	case <-ctx.Done():
		b.bounded = errors.Is(ctx.Err(), context.DeadlineExceeded)
		return intake.GitHubCatchUp{}, ctx.Err()
	case <-time.After(2 * time.Second):
		return intake.GitHubCatchUp{}, errors.New("the metadata request did not receive the startup deadline")
	}
}

func TestTheStartReadReadsAtOnceWhereTheStreamCannotBeRead(t *testing.T) {
	t.Parallel()
	logs, _ := startAfterBacklog(t, unreadableStream{}, func() bool { return true }, time.Minute)
	if warned := loggedMessages(t, logs.String(), "start read: the notification stream's last sequence could not be read, so the start reads without waiting for the GitHub backlog"); len(warned) != 1 {
		t.Fatalf("the start read logged %v, want one warning that it reads without waiting", warned)
	}
	assertBacklogLines(t, logs, false)
}

type unreadableStream struct{}

func (unreadableStream) StreamPoint(context.Context) (intake.StreamPoint, error) {
	return intake.StreamPoint{}, errors.New("nats: timeout")
}

func (unreadableStream) GitHubCaughtUp(context.Context, int64, *intake.GitHubCatchUpProbe) (intake.GitHubCatchUp, error) {
	return intake.GitHubCatchUp{}, errors.New("GitHubCaughtUp is read after StreamPoint answered")
}

func assertBacklogLines(t *testing.T, logs *syncBuffer, caughtUp bool) {
	t.Helper()
	summaries := loggedMessages(t, logs.String(), "boot_read_summary")
	if len(summaries) != 1 || summaries[0]["backlog_caught_up"] != caughtUp {
		t.Fatalf("the start read logged the summaries %v, want one with backlog_caught_up %t", summaries, caughtUp)
	}
}
