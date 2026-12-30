package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestACloseWhoseCommentIDIsPastInt4RunsOnceAndStaysQueued(t *testing.T) {
	t.Parallel()
	const comment = "Merged in #3."
	const overflowingID int64 = 8034703645
	for _, tc := range []struct {
		name    string
		earlier bool
		asks    []string
	}{
		{
			name: "the first send writes the comment",
			asks: []string{"GET /repos/acme/widgets/pulls/1", "POST /repos/acme/widgets/issues/1/comments"},
		},
		{
			name:    "the comment of a send a day earlier is found by its marker",
			earlier: true,
			asks:    []string{"GET /repos/acme/widgets/pulls/1", "GET /repos/acme/widgets/issues/1/comments"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b"})
			t0 := time.Now().UTC().Truncate(time.Second)
			clock := clocktest.New(t0)
			closing := &closingGitHub{now: clock.Now, idBase: map[string]int64{"1": overflowingID - 1},
				closeFault: &closingFault{status: http.StatusBadGateway}}
			rig.pullRequestsOnGitHub(t, closing, rig.branch(t, "a"), rig.branch(t, "b"))
			var logs bytes.Buffer
			rig.runner.log = slog.New(slog.NewJSONHandler(&logs, nil))
			rig.runner.now = clock.Now
			rig.runner.coreNow = clock.Now
			if _, err := rig.pool.Exec(ctx, `delete from outbox`); err != nil {
				t.Fatalf("empty the outbox of the rig's setup: %v", err)
			}
			key := record.CloseCommentKey("acme/widgets", 1, comment)
			marked := comment + ghbranch.CommentMarker(key[:16])
			if tc.earlier {
				day := t0.Add(-24 * time.Hour)
				closing.comments = map[string][]closingComment{"1": {{id: overflowingID, body: marked, updated: day, visible: day}}}
				if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := rig.records.AdmitCloseComment(ctx, tx, record.NewCloseComment(taskBranchIssue.Key, "acme/widgets", 1, comment), day)
					return err
				}); err != nil {
					t.Fatalf("admit the close comment of the earlier send: %v", err)
				}
			}
			for _, number := range []int{1, 2} {
				enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, taskBranchIssue.Key,
					record.TaskPullRequestsClose{Generation: taskBranchIssue.Generation, Numbers: []int{number}, Comment: comment}, t0))
			}
			var overflowing int64
			if err := rig.pool.QueryRow(ctx, `select id from outbox where payload->'numbers' = '[1]'`).Scan(&overflowing); err != nil {
				t.Fatalf("read the id of #1's close row: %v", err)
			}
			before := len(closing.requests())

			end := runOutboxUntil(t, rig.runner, rig.pool, clock, t0.Add(time.Hour))

			asked := asksAbout(closing.requests()[before:], 1)
			t.Logf("in the hour #1's close row asked GitHub %d times: %q", len(asked), asked)
			if !slices.Equal(asked, tc.asks) {
				t.Errorf("in the hour #1's close row asked GitHub %q, want one attempt's %q", asked, tc.asks)
			}
			attempts, nextAt, lastError := closeRowState(t, rig.pool, overflowing)
			if decade := end.AddDate(10, 0, 0); attempts != 1 || !nextAt.After(decade) {
				t.Errorf("#1's close row has %d attempts and is due at %s, want 1 attempt and no run before %s", attempts, nextAt, decade)
			}
			if !strings.Contains(lastError, "greater than maximum value for int4") {
				t.Errorf("#1's close row keeps the error %q, want PostgreSQL's int4 refusal of the comment id", lastError)
			}
			if lines := rowWarnings(t, logs.String(), overflowing); len(lines) != 1 || lines[0]["level"] != "ERROR" ||
				lines[0]["comment_id"] != float64(overflowingID) || lines[0]["pullRequest"] != float64(1) || lines[0]["marker"] != key[:16] {
				t.Errorf("the log has %d warning or error lines of #1's close row, want one error that names comment %d on #1 and its marker %s: %v",
					len(lines), overflowingID, key[:16], lines)
			}
			if got := closing.bodies(1); !slices.Equal(got, []string{marked}) {
				t.Errorf("the comments on #1 = %q, want the one %q", got, marked)
			}
			if states := rig.pullRequestStates(); states[1] != "open" || states[2] != "closed" {
				t.Errorf("the pull requests stand %v, want #1 open, since its close never recorded its comment, and #2 closed after its 502", states)
			}
			var queued int
			if err := rig.pool.QueryRow(ctx, `select count(*) from outbox`).Scan(&queued); err != nil || queued != 1 {
				t.Errorf("the outbox holds %d rows (%v), want #1's alone: #2's ended", queued, err)
			}
			attempted := unpostedCloseComment(t, rig.pool, key)

			restarted := &outbox{log: slog.New(slog.NewJSONHandler(&logs, nil)), pool: rig.pool, dispatchProject: "LEGION", records: rig.records,
				tokens: roleTokens{}, project: "legion", githubAPI: rig.runner.githubAPI, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
				coreNow: clock.Now, now: clock.Now}
			before = len(closing.requests())

			runOutboxUntil(t, restarted, rig.pool, clock, end.Add(time.Hour))

			if asked := closing.requests()[before:]; len(asked) != 0 {
				t.Errorf("the restarted daemon asked GitHub %q in its first hour, want nothing", asked)
			}
			if again, nextAgain, errorAgain := closeRowState(t, rig.pool, overflowing); again != attempts || !nextAgain.Equal(nextAt) || errorAgain != lastError {
				t.Errorf("after the restart #1's close row has %d attempts, due %s, error %q; want it as it was", again, nextAgain, errorAgain)
			}
			if lines := rowWarnings(t, logs.String(), overflowing); len(lines) != 1 {
				t.Errorf("after the restart the log has %d warning or error lines of #1's close row, want still the one", len(lines))
			}
			if again := unpostedCloseComment(t, rig.pool, key); !again.Equal(attempted) {
				t.Errorf("after the restart #1's close comment was attempted at %s, want %s", again, attempted)
			}
		})
	}
}

func TestOnlyTheInt4RefusalOfACommentIDKeepsItsCloseQueued(t *testing.T) {
	t.Parallel()
	refusal := errors.New("failed to encode args[2]: unable to encode 8034703645 into binary format for int4 (OID 23): 8034703645 is greater than maximum value for int4")
	for _, tc := range []struct {
		name      string
		err       error
		commentID int64
		parks     bool
	}{
		{"the int4 refusal", fmt.Errorf("record the close comment k: %w", refusal), 8034703645, true},
		{"the int4 refusal's words beside an id that fits int4", fmt.Errorf("record the close comment k: %w", refusal), math.MaxInt32, false},
		{"a lost connection", fmt.Errorf("record the close comment k: %w", io.ErrUnexpectedEOF), 8034703645, false},
		{"no row holds its key", errors.New("record the close comment k: no row holds its key"), 8034703645, false},
	} {
		got := unrecorded(tc.err, ghrepo.MustParse("acme/widgets"), 1, tc.commentID, "0123456789abcdef")
		var comment *unrecordedCloseComment
		if parks := errors.As(fmt.Errorf("close the pull request #1: %w", got), &comment); parks != tc.parks || !errors.Is(got, tc.err) {
			t.Errorf("%s: parks the close %t and keeps the error %t, want %t and true", tc.name, parks, errors.Is(got, tc.err), tc.parks)
		}
	}
}

func runOutboxUntil(t *testing.T, runner *outbox, pool *store.Pool, clock *clocktest.Fake, end time.Time) time.Time {
	t.Helper()
	ctx := context.Background()
	for at := clock.Now(); !at.After(end); {
		clock.Set(at)
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the outbox at %s: %v", at, err)
		}
		var next *time.Time
		if err := pool.QueryRow(ctx, `select min(next_at) from outbox`).Scan(&next); err != nil {
			t.Fatalf("read when the outbox is due next: %v", err)
		}
		if next == nil || next.After(end) {
			break
		}
		at = at.Add(time.Second)
		if next.After(at) {
			at = next.UTC()
		}
	}
	clock.Set(end)
	return end
}

func asksAbout(requests []string, number int) []string {
	n := strconv.Itoa(number)
	var asked []string
	for _, request := range requests {
		if strings.HasSuffix(request, "/pulls/"+n) || strings.HasSuffix(request, "/issues/"+n+"/comments") {
			asked = append(asked, request)
		}
	}
	return asked
}

func closeRowState(t *testing.T, pool *store.Pool, id int64) (int, time.Time, string) {
	t.Helper()
	var attempts int
	var nextAt time.Time
	var lastError string
	if err := pool.QueryRow(context.Background(), `select attempts, next_at, last_error from outbox where id = $1`, id).
		Scan(&attempts, &nextAt, &lastError); err != nil {
		t.Fatalf("read outbox row %d: %v", id, err)
	}
	return attempts, nextAt.UTC(), lastError
}

func unpostedCloseComment(t *testing.T, pool *store.Pool, key string) time.Time {
	t.Helper()
	var attempted *time.Time
	var posted bool
	var commentID *int64
	if err := pool.QueryRow(context.Background(), `select attempted_at, posted_at is not null, comment_id from close_comments where key = $1`, key).
		Scan(&attempted, &posted, &commentID); err != nil {
		t.Fatalf("read the close comment %s: %v", key, err)
	}
	if attempted == nil || posted || commentID != nil {
		t.Fatalf("the close comment stands attempted at %v, posted %t, with comment id %v; want an attempt, no post and no id",
			attempted, posted, commentID)
	}
	return attempted.UTC()
}

func rowWarnings(t *testing.T, logs string, row int64) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for text := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		if text == "" {
			continue
		}
		var line map[string]any
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("decode the log line %q: %v", text, err)
		}
		if line["row"] == float64(row) && (line["level"] == "WARN" || line["level"] == "ERROR") {
			lines = append(lines, line)
		}
	}
	return lines
}
