package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	secondReadLine     = "outbox conflict confirm:"
	secondReadAnswered = "outbox conflict confirm: GitHub answered; the workflow decides on the answer"
	secondReadSkipped  = "outbox conflict confirm finished without a read"
	secondReadReleased = "workflow: a second read did not confirm the conflict"
)

func secondReadRunner(w *workflowRuntime) *outbox {
	return &outbox{pool: w.pool, records: record.NewStore(), handlers: w.handlers, dispatchProject: w.dispatchProject, log: w.log,
		readPullRequest: w.readPullRequest, applyMergeability: w.applyMergeability, mergeStateWait: w.mergeStateWait,
		followHead:             w.followHead,
		readMergeabilityAnswer: w.readMergeabilityAnswer, applyMergeabilityAnswer: w.applyMergeabilityAnswer,
		queueMergeStateFollow: w.queueMergeStateFollow, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
}

func runSecondReads(t *testing.T, runner *outbox, now time.Time) int {
	t.Helper()
	ctx := context.Background()
	runner.now = func() time.Time { return now }
	rows, err := runner.listDue(ctx, "CAPTURE-1", []record.OutboxKind{record.OutboxKindConflictConfirm}, now)
	if err != nil {
		t.Fatalf("list the due second reads: %v", err)
	}
	for _, row := range rows {
		if err := runner.runRow(ctx, row); err != nil {
			t.Fatalf("run the second read %d: %v", row.ID, err)
		}
	}
	return len(rows)
}

func secondReadRow(t *testing.T, pool *store.Pool) (due time.Time, attempts int, found bool) {
	t.Helper()
	err := pool.QueryRow(context.Background(), `select next_at, attempts from outbox where issue = 'CAPTURE-1' and kind = $1`,
		string(record.OutboxKindConflictConfirm)).Scan(&due, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, 0, false
	}
	if err != nil {
		t.Fatalf("read the second read's row: %v", err)
	}
	return due, attempts, true
}

type readRig struct {
	pool       *store.Pool
	w          *workflowRuntime
	runner     *outbox
	logs       *syncBuffer
	reads      atomic.Int32
	requests   pathReads
	refuseREST atomic.Bool
}

type pullAnswer struct {
	status int
	header http.Header
	body   string
}

func newReadRig(t *testing.T, seed func(*testing.T, *store.Pool), answer func(read int32) pullAnswer) *readRig {
	t.Helper()
	rig := &readRig{pool: isolatedOutboxPool(t), logs: &syncBuffer{}}
	seed(t, rig.pool)
	api := githubtest.Server(t, githubtest.Spec{Record: func(r *http.Request) { rig.requests.add(r.URL.Path) }, Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/86":
			read := rig.reads.Add(1)
			got := refusedPull
			if !rig.refuseREST.CompareAndSwap(true, false) {
				got = answer(read)
			}
			for name, values := range got.header {
				w.Header()[name] = values
			}
			if got.status != 0 {
				w.WriteHeader(got.status)
			}
			_, _ = io.WriteString(w, got.body)
		case "/graphql":
			asked := readBatchRequest(t, r)
			if !slices.Equal(asked, []int{86}) {
				http.Error(w, `{"message":"a query of pull requests other than 86 alone"}`, http.StatusBadRequest)
				return
			}
			status, body := graphQLAnswerOf(t, answer(rig.reads.Add(1)), asked)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		case "/repos/acme/widgets/pulls/86/reviews":
			_, _ = io.WriteString(w, `[]`)
		default:
			http.NotFound(w, r)
		}
	}})
	rig.w = readRuntime(rig.pool, api, slog.New(slog.NewJSONHandler(rig.logs, nil)))
	rig.w.mergeStateRetry = readRigWait
	rig.runner = secondReadRunner(rig.w)
	return rig
}

const readRigWait = 10 * time.Millisecond

func captureInTesting(t *testing.T, pool *store.Pool) {
	t.Helper()
	seedCapture(t, pool, phase.Testing, "testing")
}

func captureInImplementing(t *testing.T, pool *store.Pool) {
	t.Helper()
	seedCapture(t, pool, phase.Implementing, "in_progress")
}

func (rig *readRig) firstRead(t *testing.T, at time.Time) {
	t.Helper()
	applyFact(t, rig.pool, "github", "first-read", intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main",
		HeadSHA: "code", Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, ReadAt: at}, rig.w.handlers...)
	if _, pr := capturePhase(t, rig.pool); pr.ConflictRead == nil || pr.ConflictRead.Head != "code" {
		t.Fatalf("the first read left the record holding first read %+v, want one of head code", pr.ConflictRead)
	}
}

func (rig *readRig) lines(t *testing.T, msg string) []map[string]any {
	t.Helper()
	return loggedMessages(t, rig.logs.String(), msg)
}

const answeredBase = "main-tip"

var (
	unknownPull     = pullAnswer{body: `{"number":86,"state":"open","base":{"ref":"main","sha":"` + answeredBase + `"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":null,"mergeable_state":"unknown"}`}
	conflictingPull = pullAnswer{body: `{"number":86,"state":"open","base":{"ref":"main","sha":"` + answeredBase + `"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":false,"mergeable_state":"dirty"}`}
	cleanPull       = pullAnswer{body: `{"number":86,"state":"open","base":{"ref":"main","sha":"` + answeredBase + `"},"head":{"ref":"legion/CAPTURE-1","sha":"code"},"mergeable":true,"mergeable_state":"clean"}`}
	unavailablePull = pullAnswer{status: http.StatusBadGateway, body: `{"message":"Server Error"}`}
	refusedPull     = pullAnswer{status: http.StatusForbidden, header: http.Header{"X-Ratelimit-Remaining": {"0"}},
		body: `{"message":"API rate limit exceeded for installation ID 171972716.","documentation_url":"https://docs.github.com/rest/using-the-rest-api/rate-limits-for-the-rest-api"}`}
)

// A second read confirms a conflict only for its own head and first read.
// Unknown and failed answers retry before releasing the first read.
func TestAConflictSecondReadRowReadsTheHeadAgain(t *testing.T) {
	t.Parallel()
	first := time.Now().UTC().Add(-3 * time.Minute).Truncate(time.Microsecond)

	t.Run("a first read queues it a minute on, and it reads once", func(t *testing.T) {
		rig := newReadRig(t, captureInImplementing, func(int32) pullAnswer { return conflictingPull })
		rig.firstRead(t, first)
		if due, _, found := secondReadRow(t, rig.pool); !found || !due.Equal(first.Add(time.Minute)) {
			t.Fatalf("the second read is due at %s (queued %t), want a minute after the first read, %s", due, found, first.Add(time.Minute))
		}
		if ran := runSecondReads(t, rig.runner, first.Add(30*time.Second)); ran != 0 {
			t.Fatalf("%d second reads ran half a minute after the first read, want none", ran)
		}
		if ran := runSecondReads(t, rig.runner, first.Add(time.Minute)); ran != 1 {
			t.Fatalf("%d second reads ran a minute after the first read, want one", ran)
		}
		want := map[string]int{"/repos/acme/widgets/pulls/86": 1}
		if got := rig.requests.counts(); !maps.Equal(got, want) {
			t.Fatalf("GitHub requests = %v, want only the second pull request read %v", got, want)
		}
		if _, _, found := secondReadRow(t, rig.pool); found {
			t.Fatalf("the second read's row is still queued, want it finished on GitHub's answer")
		}
		_, pr := capturePhase(t, rig.pool)
		if pr.ConflictingHead != "code" || pr.ConflictRead != nil {
			t.Fatalf("the record holds %q conflicting with first read %+v, want the conflict of code confirmed", pr.ConflictingHead, pr.ConflictRead)
		}
		if lines := rig.lines(t, secondReadLine); len(lines) != 1 || lines[0]["msg"] != secondReadAnswered || lines[0]["mergeable"] != string(record.MergeabilityConflicting) {
			t.Fatalf("the row logged %v, want one line of GitHub's CONFLICTING", lines)
		}
	})

	for _, tc := range []struct {
		name   string
		answer pullAnswer
		unread bool
	}{
		{name: "an unknown answer is read again, five attempts in all, and then the first read is released", answer: unknownPull},
		{name: "a failed read is read again, five attempts in all, and then the first read is released as unread", answer: unavailablePull, unread: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newReadRig(t, captureInTesting, func(int32) pullAnswer { return tc.answer })
			rig.firstRead(t, first)
			at := first.Add(time.Minute)
			for attempt := 1; attempt <= mergeStateLadderReads; attempt++ {
				if ran := runSecondReads(t, rig.runner, at); ran != 1 {
					t.Fatalf("attempt %d ran %d second reads, want one", attempt, ran)
				}
				if got := rig.reads.Load(); got != int32(attempt) {
					t.Fatalf("GitHub was read %d times after attempt %d, want one read an attempt", got, attempt)
				}
				due, attempts, found := secondReadRow(t, rig.pool)
				_, pr := capturePhase(t, rig.pool)
				if attempt < mergeStateLadderReads {
					if !found || attempts != attempt || !due.Equal(at.Add(rig.w.mergeStateWait())) || pr.ConflictRead == nil {
						t.Fatalf("after attempt %d the row is queued %t, due %s after %d attempts, and the first read is %+v; want it due the runtime's wait on, %s, the first read held",
							attempt, found, due, attempts, pr.ConflictRead, at.Add(rig.w.mergeStateWait()))
					}
					at = at.Add(time.Minute)
					continue
				}
				if found || pr.ConflictRead != nil || pr.ConflictingHead != "" {
					t.Fatalf("after the last attempt the row is queued %t, the first read is %+v, and %q is held conflicting; want the first read released without a confirmed conflict",
						found, pr.ConflictRead, pr.ConflictingHead)
				}
			}
			if lines := rig.lines(t, secondReadLine); len(lines) != mergeStateLadderReads {
				t.Fatalf("the row logged %d attempts, want %d", len(lines), mergeStateLadderReads)
			}
			released := rig.lines(t, secondReadReleased)
			if len(released) != 1 || released[0]["head"] != "code" || released[0]["unread"] != tc.unread {
				t.Fatalf("the workflow logged %v, want one release of the first read of code, unread %t", released, tc.unread)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		leave func(t *testing.T, rig *readRig)
		why   string
	}{
		{name: "a head the record has left is not read", why: "head moved", leave: func(t *testing.T, rig *readRig) {
			recordCapture(t, rig.pool, func(pr *record.PullRequest) { pr.HeadSHA = "moved" })
		}},
		{name: "a first read a mergeable read released is not read", why: "a later read confirmed or released", leave: func(t *testing.T, rig *readRig) {
			applyFact(t, rig.pool, "github", "mergeable-read", intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main",
				HeadSHA: "code", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: first.Add(30 * time.Second)}, rig.w.handlers...)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newReadRig(t, captureInTesting, func(int32) pullAnswer { return conflictingPull })
			rig.firstRead(t, first)
			tc.leave(t, rig)
			if ran := runSecondReads(t, rig.runner, first.Add(time.Minute)); ran != 1 {
				t.Fatalf("%d second reads ran, want one", ran)
			}
			if got := rig.reads.Load(); got != 0 {
				t.Fatalf("GitHub was read %d times, want none", got)
			}
			if _, _, found := secondReadRow(t, rig.pool); found {
				t.Fatalf("the second read's row is still queued, want it finished")
			}
			skipped := rig.lines(t, secondReadSkipped)
			if len(skipped) != 1 || !strings.Contains(fmt.Sprint(skipped[0]["why"]), tc.why) {
				t.Fatalf("the row logged %v, want one line naming %q", skipped, tc.why)
			}
			if lines := rig.lines(t, secondReadLine); len(lines) != 0 {
				t.Fatalf("the row logged reads %v, want none", lines)
			}
		})
	}
}

// A second read's row is the second read of its own first read alone (record.ConflictConfirm's
// FirstReadAt, dispatch://INFRA-4374 R2). Its first attempt reads GitHub's UNKNOWN and waits to
// read again; meanwhile a MERGEABLE read releases its first read, and a CONFLICTING read of the
// same head after that is a newer first read, with a row of its own. The released first read's
// row then reads nothing and leaves the newer first read standing. Its own second read confirms it.
func TestAConflictSecondReadOfAReleasedFirstReadLeavesTheNewerFirstReadStanding(t *testing.T) {
	t.Parallel()
	first := time.Now().UTC().Add(-3 * time.Minute).Truncate(time.Microsecond).Add(789 * time.Nanosecond)
	rig := newReadRig(t, captureInImplementing, func(read int32) pullAnswer {
		if read == 1 {
			return unknownPull
		}
		return conflictingPull
	})
	rig.firstRead(t, first)
	at := first.Add(time.Minute)
	if ran := runSecondReads(t, rig.runner, at); ran != 1 {
		t.Fatalf("%d second reads ran a minute after the first read, want one", ran)
	}
	if _, attempts, found := secondReadRow(t, rig.pool); !found || attempts != 1 {
		t.Fatalf("after GitHub answered unknown the row is queued %t after %d attempts, want it waiting to read again after one", found, attempts)
	}

	applyFact(t, rig.pool, "github", "mergeable-read", intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main",
		HeadSHA: "code", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: at.Add(time.Second)}, rig.w.handlers...)
	newer := at.Add(2 * time.Second)
	applyFact(t, rig.pool, "github", "newer-first-read", intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main",
		HeadSHA: "code", Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, ReadAt: newer}, rig.w.handlers...)
	if _, pr := capturePhase(t, rig.pool); pr.ConflictRead == nil || pr.ConflictRead.Head != "code" || !pr.ConflictRead.At.Equal(newer) {
		t.Fatalf("after the release and a new CONFLICTING read the first read is %+v, want the newer one of code, made at %s", pr.ConflictRead, newer)
	}
	if rows := outboxRowsOfKind(t, rig.pool, "CAPTURE-1", record.OutboxKindConflictConfirm); rows != 2 {
		t.Fatalf("the outbox holds %d second reads, want the released first read's and the newer one's", rows)
	}

	if ran := runSecondReads(t, rig.runner, at.Add(time.Minute)); ran != 1 {
		t.Fatalf("%d second reads ran, want the released first read's alone", ran)
	}
	if got := rig.reads.Load(); got != 1 {
		t.Fatalf("GitHub was read %d times, want only the released first read's first attempt", got)
	}
	skipped := rig.lines(t, secondReadSkipped)
	if len(skipped) != 1 || !strings.Contains(fmt.Sprint(skipped[0]["why"]), "the first read the record holds was made at") {
		t.Fatalf("the row logged %v, want one line naming the newer first read the record holds", skipped)
	}
	_, pr := capturePhase(t, rig.pool)
	if pr.ConflictRead == nil || pr.ConflictRead.Head != "code" || !pr.ConflictRead.At.Equal(newer) || pr.ConflictingHead != "" {
		t.Fatalf("after the released row the first read is %+v and %q is held conflicting; want the newer first read standing without a confirmed conflict",
			pr.ConflictRead, pr.ConflictingHead)
	}
	if due, attempts, found := secondReadRow(t, rig.pool); !found || attempts != 0 || due.Sub(newer.Add(time.Minute)).Abs() >= time.Microsecond {
		t.Fatalf("the outbox holds a second read queued %t, due %s after %d attempts; want the newer first read's alone, due a minute after it", found, due, attempts)
	}
	if rows := outboxRowsOfKind(t, rig.pool, "CAPTURE-1", record.OutboxKindConflictConfirm); rows != 1 {
		t.Fatalf("the outbox holds %d second reads, want the newer first read's alone", rows)
	}

	if ran := runSecondReads(t, rig.runner, newer.Add(time.Minute)); ran != 1 {
		t.Fatalf("%d second reads ran a minute after the newer first read, want its own", ran)
	}
	_, pr = capturePhase(t, rig.pool)
	if pr.ConflictingHead != "code" || pr.ConflictRead != nil {
		t.Fatalf("the record holds %q conflicting with first read %+v, want the conflict of code confirmed", pr.ConflictingHead, pr.ConflictRead)
	}
	if got := rig.reads.Load(); got != 2 {
		t.Fatalf("GitHub was read %d times, want one attempt for each first read", got)
	}
}

func recordCapture(t *testing.T, pool *store.Pool, change func(*record.PullRequest)) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		pr, err := records.PullRequestOnBranch(ctx, tx, "CAPTURE-1", claim.IssueBranch("CAPTURE-1"))
		if err != nil {
			return err
		}
		if pr == nil {
			return fmt.Errorf("the record holds no pull request for CAPTURE-1")
		}
		change(pr)
		return records.PutPullRequest(ctx, tx, *pr)
	}); err != nil {
		t.Fatalf("record CAPTURE-1's pull request: %v", err)
	}
}
