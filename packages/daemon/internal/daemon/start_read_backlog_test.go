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

	"github.com/sjawhar/envoy/githubtest"
	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
func startAfterBacklog(t *testing.T, backlog githubBacklog, caught func() bool, bound time.Duration) (*logtest.Buffer, bool) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Testing, "testing", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: "test-claim"})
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
	logs := &logtest.Buffer{}
	w := readRuntime(pool, api.URL, slog.New(slog.NewJSONHandler(logs, nil)))
	w.githubBacklog, w.catchUpBound, w.catchUpEvery = backlog, bound, 5*time.Millisecond
	w.readIssuesAtStart(context.Background())
	return logs, early.Load()
}

// The start read waits for the GitHub consumer to apply every message the stream held when the
// start began (awaitGitHubBacklog): a daemon down for hours leaves the events GitHub sent meanwhile
// waiting on the stream, and a read before they apply would log what they bring as recovered. So it
// reads the stream's last sequence once, asks GitHub nothing while the consumer is behind it, and
// reads only once the consumer has caught up; a recovery it then logs, here the close of #86 no
// event brought, says backlog_caught_up true, and so does its summary.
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

// A GitHub consumer that does not catch up holds the start read back no longer than its bound: the
// start then reads anyway, says so at warn with the messages still waiting, and each recovery it
// logs, and its summary, say backlog_caught_up false, so a reader takes none of them for a lost
// event.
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

// assertBacklogLines fails unless logs hold one recovered_by_boot_read line, of #86's state, and
// one boot_read_summary line, each saying backlog_caught_up caughtUp.
func assertBacklogLines(t *testing.T, logs *logtest.Buffer, caughtUp bool) {
	t.Helper()
	recovered := loggedMessages(t, logs.String(), "recovered_by_boot_read")
	if len(recovered) != 1 || recovered[0]["pullRequest"] != float64(86) || recovered[0]["backlog_caught_up"] != caughtUp {
		t.Fatalf("the start read logged the recoveries %v, want one, of #86, with backlog_caught_up %t", recovered, caughtUp)
	}
	summaries := loggedMessages(t, logs.String(), "boot_read_summary")
	if len(summaries) != 1 || summaries[0]["recovered"] != float64(1) || summaries[0]["backlog_caught_up"] != caughtUp {
		t.Fatalf("the start read logged the summaries %v, want one counting one recovery, with backlog_caught_up %t", summaries, caughtUp)
	}
}
