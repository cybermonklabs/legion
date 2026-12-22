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

// standInBacklog is a GitHub backlog the start read waits on (githubBacklog): the stream's last
// sequence is last, and the consumer reads caught up from the read after behind reads, with waiting
// messages before that; behind < 0 never catches up. throughs is each sequence it was read against.
type standInBacklog struct {
	last     int64
	behind   int
	waiting  uint64
	mu       sync.Mutex
	reads    int
	throughs []int64
	caught   atomic.Bool
}

func (b *standInBacklog) DispatchTarget(context.Context) (int64, error) { return b.last, nil }

func (b *standInBacklog) GitHubCaughtUp(_ context.Context, through int64) (intake.GitHubCatchUp, error) {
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

// startAfterBacklog runs the start read once over CAPTURE-1's #86, which GitHub answers closed
// while the record holds it open, and CAPTURE-2's #87, which GitHub answers as recorded, with
// backlog as the GitHub backlog the read waits on for at most bound. It answers the start's log and
// whether GitHub was asked for a pull request while caught said the backlog was not caught up.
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

// A queued event gets a chance to settle the record before the start reads GitHub.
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

// The bound lets an owed read proceed even if the consumer cannot catch up.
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

// A stream whose last sequence cannot be read is waited on no more: the start reads at once, says
// why, and its lines say backlog_caught_up false.
func TestTheStartReadReadsAtOnceWhereTheStreamCannotBeRead(t *testing.T) {
	t.Parallel()
	logs, _ := startAfterBacklog(t, unreadableStream{}, func() bool { return true }, time.Minute)
	if warned := loggedMessages(t, logs.String(), "start read: the notification stream's last sequence could not be read, so the start reads without waiting for the GitHub backlog"); len(warned) != 1 {
		t.Fatalf("the start read logged %v, want one warning that it reads without waiting", warned)
	}
	assertBacklogLines(t, logs, false)
}

// unreadableStream is a GitHub backlog whose stream's last sequence cannot be read.
type unreadableStream struct{}

func (unreadableStream) DispatchTarget(context.Context) (int64, error) {
	return 0, errors.New("nats: timeout")
}

func (unreadableStream) GitHubCaughtUp(context.Context, int64) (intake.GitHubCatchUp, error) {
	return intake.GitHubCatchUp{}, errors.New("GitHubCaughtUp is read after DispatchTarget answered")
}

// The summary distinguishes a read after the backlog from one that could not wait.
func assertBacklogLines(t *testing.T, logs *syncBuffer, caughtUp bool) {
	t.Helper()
	summaries := loggedMessages(t, logs.String(), "boot_read_summary")
	if len(summaries) != 1 || summaries[0]["backlog_caught_up"] != caughtUp {
		t.Fatalf("the start read logged the summaries %v, want one with backlog_caught_up %t", summaries, caughtUp)
	}
}
