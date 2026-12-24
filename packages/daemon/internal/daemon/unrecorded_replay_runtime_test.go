package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *replayRig) linkRead(read, branch, head string, point intake.StreamPoint) error {
	if _, err := r.pool.Exec(context.Background(), `insert into pull_request_links (issue, repo, number) values ('CAPTURE-1', 'acme/widgets', 86)
		on conflict do nothing`); err != nil {
		return err
	}
	fact := intake.PullRequestLinkReadDone{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86, State: record.PullRequestOpen, HeadSHA: head,
		HeadRepo: "acme/widgets", BaseRepo: "acme/widgets", Branch: branch, Base: "main", URL: "https://github.com/acme/widgets/pull/86",
		StreamAt: point}
	_, err := intake.ApplyFact(context.Background(), r.w.pool, "outbox", "link-read:CAPTURE-1:86:"+read, fact, r.w.handlers...)
	return err
}

func (r *replayRig) recorded86() bool {
	r.t.Helper()
	var found bool
	if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from pull_requests where lower(repo) = 'acme/widgets' and number = 86)`).Scan(&found); err != nil {
		r.t.Fatalf("read whether #86 is recorded: %v", err)
	}
	return found
}

func heldReadsRig(t *testing.T, fails *atomic.Bool) *replayRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
	forgetCapturePullRequest(t, pool)
	api := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/repos/acme/widgets/collaborators/a-writer/permission" {
			if fails.Load() {
				http.Error(w, "GitHub is unwell", http.StatusBadGateway)
				return
			}
			_, _ = w.Write([]byte(`{"permission":"write","user":{"login":"a-writer"}}`))
			return
		}
		http.NotFound(w, req)
	}}).URL
	r := &replayRig{t: t, pool: pool}
	r.w = keptFactsRuntime(pool, api)
	return r
}

func queuedLinkReads(t *testing.T, pool *store.Pool) []int {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select (payload->>'number')::int from outbox where issue = 'CAPTURE-1' and kind = $1 order by 1`,
		record.OutboxKindPullRequestLinkRead)
	if err != nil {
		t.Fatalf("read CAPTURE-1's queued link reads: %v", err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatal(err)
	}
	return numbers
}

//nolint:paralleltest // hooks of #86 would reach every other test's #86.
func TestRuntimeABootLeavesOutAPullRequestAKeptReviewHoldsBack(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		readFails, everyRead bool
	}{
		{name: "kept-every-attempt"},
		{name: "every-read-held", readFails: true, everyRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fails atomic.Bool
			fails.Store(tc.readFails)
			r := heldReadsRig(t, &fails)
			pool := r.pool
			if err := keepAt(r.w, 5, keptReviewOf(601, "approved", 0)); err != nil {
				t.Fatalf("keep the review of #86: %v", err)
			}
			if tc.everyRead {
				review := keptReviewOf(701, "approved", 0)
				review.Number = 87
				if err := keepAt(r.w, 6, review); err != nil {
					t.Fatalf("keep the review of #87: %v", err)
				}
			}
			if _, err := pool.Exec(context.Background(), `insert into pull_request_links (issue, repo, number) values ('CAPTURE-1', 'acme/widgets', 86),
				('CAPTURE-1', 'acme/widgets', 87)`); err != nil {
				t.Fatalf("link #86 and #87 from CAPTURE-1: %v", err)
			}
			next := int64(602)
			var planting atomic.Bool
			planting.Store(!tc.readFails)
			var applied *intake.DaemonBooted
			observe := func(_ context.Context, _, _ string, fact intake.Fact) {
				if booted, ok := fact.(intake.DaemonBooted); ok {
					applied = &booted
				}
			}
			restore := intake.UseTestHooksFor(86, intake.TestHooks{AfterKeptReviewsResolved: func(_ context.Context, _, _ string, fact intake.Fact, _ int) {
				booted, ok := fact.(intake.DaemonBooted)
				if !ok || !planting.Load() || !slices.ContainsFunc(booted.Links.Reads, func(read intake.PullRequestLinkReadDone) bool { return read.Number == 86 }) {
					return
				}
				if err := keepAt(r.w, uint64(next-590), keptReviewOf(next, "approved", int(next-600))); err != nil {
					t.Errorf("keep review %d of #86 after the boot's reads: %v", next, err)
				}
				next++
			}, Applied: observe})
			defer restore()
			restoreProcess := intake.UseTestHooks(intake.TestHooks{Applied: observe})
			defer restoreProcess()
			boot := intake.DaemonBooted{Boot: 1, Links: &intake.BootLinks{
				Issues: map[string]intake.IssueLinks{"CAPTURE-1": {Links: []intake.PullRequestLink{{Repo: "acme/widgets", Number: 86}, {Repo: "acme/widgets", Number: 87}}}},
				Reads:  []intake.PullRequestLinkReadDone{bootLinkRead(86, "legion/CAPTURE-1"), bootLinkRead(87, "contrib/widgets-87")},
			}}
			if err := r.w.applyBoot(context.Background(), boot); err != nil {
				t.Fatalf("the boot fact: %v; want it applied with the held-back pull requests left out", err)
			}
			wantReads, wantQueued := []int{87}, []int{86}
			if tc.everyRead {
				wantReads, wantQueued = nil, []int{86, 87}
			}
			if applied == nil {
				t.Fatal("the boot fact applied with no Applied hook seeing it")
			}
			var gotReads []int
			for _, read := range applied.Links.Reads {
				gotReads = append(gotReads, read.Number)
			}
			if !slices.Equal(gotReads, wantReads) || fmt.Sprint(applied.Links.Issues) != fmt.Sprint(boot.Links.Issues) {
				t.Fatalf("the boot applied with reads %v and issues %v, want reads %v and the issues as read, %v", gotReads, applied.Links.Issues, wantReads,
					boot.Links.Issues)
			}
			var recorded87 bool
			if err := pool.QueryRow(context.Background(), `select exists (select 1 from pull_requests where repo = 'acme/widgets' and number = 87)`).Scan(&recorded87); err != nil {
				t.Fatal(err)
			}
			if recorded87 == tc.everyRead {
				t.Fatalf("#87 recorded by the boot: %v, want %v", recorded87, !tc.everyRead)
			}
			if tc.everyRead && keptOf(t, pool, 87) != 1 {
				t.Fatalf("kept facts of #87 after the boot = %d, want its review still kept", keptOf(t, pool, 87))
			}
			if r.recorded86() {
				t.Fatal("#86 is recorded by the boot, want it left out while a review kept for it is not read")
			}
			if kept, want := keptOf(t, pool, 86), 1+int(next-602); kept != want {
				t.Fatalf("kept facts of #86 after the boot = %d, want %d: every review stays kept", kept, want)
			}
			if got := queuedLinkReads(t, pool); !slices.Equal(got, wantQueued) {
				t.Fatalf("CAPTURE-1's queued link reads = %v, want %v", got, wantQueued)
			}
			fails.Store(false)
			planting.Store(false)
			if err := r.linkRead("queued", "legion/CAPTURE-1", captureHead, intake.StreamPoint{Created: keptStream, Seq: 30}); err != nil {
				t.Fatalf("the queued link read of #86: %v", err)
			}
			if !r.recorded86() || keptOf(t, pool, 86) != 0 {
				t.Fatalf("after the queued read #86 recorded %v with %d kept facts, want it recorded with none", r.recorded86(), keptOf(t, pool, 86))
			}
			// The boot already ended this round. All the queued reviews must still be stored.
			facts := storedReviewFacts(t, pool, "acme/widgets", 86)
			if len(facts) != int(next-601) {
				t.Fatalf("stored reviews of #86 after the queued read = %+v, want %d approvals", facts, next-601)
			}
			for id := int64(601); id < next; id++ {
				if !slices.ContainsFunc(facts, func(f record.ReviewFact) bool {
					return f.ReviewID == id && f.Author == "a-writer" && f.State == "approved" &&
						f.Head == captureHead && f.CanWrite && !f.Dismissed
				}) {
					t.Errorf("stored reviews of #86 after the queued read = %+v, want approval %d", facts, id)
				}
			}
			if state, id := reviewerDecisionOf(t, pool, "CAPTURE-1"); state != "" || id != 0 {
				t.Fatalf("CAPTURE-1's ended round has decision %s/%d after the queued read, want none", state, id)
			}
			if tc.everyRead {
				if _, err := intake.ApplyFact(context.Background(), r.w.pool, "outbox", "link-read:CAPTURE-1:87:queued", bootLinkRead(87, "contrib/widgets-87"), r.w.handlers...); err != nil {
					t.Fatalf("the queued link read of #87: %v", err)
				}
				if err := pool.QueryRow(context.Background(), `select exists (select 1 from pull_requests where repo = 'acme/widgets' and number = 87)`).Scan(&recorded87); err != nil {
					t.Fatal(err)
				}
				if !recorded87 || keptOf(t, pool, 87) != 0 {
					t.Fatalf("after the queued read #87 recorded %v with %d kept facts, want it recorded with none", recorded87, keptOf(t, pool, 87))
				}
				if facts := storedReviewFacts(t, pool, "acme/widgets", 87); len(facts) != 1 || facts[0].ReviewID != 701 ||
					facts[0].Author != "a-writer" || facts[0].State != "approved" || facts[0].Head != captureHead ||
					!facts[0].CanWrite || facts[0].Dismissed {
					t.Errorf("stored reviews of #87 = %+v, want approval 701 from the queued read", facts)
				}
			}
		})
	}
}

type boundRig struct {
	consumers *intake.Consumers
	log       syncBuffer
	clock     *clocktest.Fake
}

func newBoundRig(t *testing.T, pool *store.Pool, maxAge time.Duration, now time.Time) *boundRig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	conn := testnats.Connect(t, testnats.URL(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}, MaxAge: maxAge})
	b := &boundRig{clock: clocktest.New(now)}
	b.consumers, err = intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")}, AckWait: 10 * time.Second, NakDelay: time.Second,
		Logger: slog.New(slog.NewTextHandler(&b.log, nil)), Clock: b.clock,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the bound test's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the bound test's consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	return b
}

func (b *boundRig) set(at time.Time) { b.clock.Set(at) }

func (b *boundRig) pass(t *testing.T, at time.Time) int64 {
	t.Helper()
	b.set(at)
	deleted, err := b.consumers.DeleteExpiredKeptFacts(context.Background())
	if err != nil {
		t.Fatalf("the deletion pass at %s: %v", at.Format(time.RFC3339), err)
	}
	return deleted
}

func (b *boundRig) deletedLine() string {
	var line string
	for _, l := range strings.Split(b.log.String(), "\n") {
		if strings.Contains(l, intake.KeptFactsDeletedLine) {
			line = l
		}
	}
	return line
}

func TestRuntimeAKeptReviewWhoseReadFailsUntilTheBoundIsDeletedAndCounted(t *testing.T) {
	t.Parallel()
	var fails atomic.Bool
	fails.Store(true)
	r := heldReadsRig(t, &fails)
	pool := r.pool
	kept := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	b := newBoundRig(t, pool, 72*time.Hour, kept)
	ctx := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 5}, kept)
	if _, err := intake.ApplyFact(ctx, r.w.pool, "github", "review-601", keptReviewOf(601, "approved", 0), r.w.handlers...); err != nil {
		t.Fatalf("keep the review: %v", err)
	}
	at := intake.StreamPoint{Created: keptStream, Seq: 11}
	for i, hours := range []int{1, 24, 71} {
		b.set(kept.Add(time.Duration(hours) * time.Hour))
		if err := r.linkRead(fmt.Sprintf("failing-%d", i), "legion/CAPTURE-1", captureHead, at); err == nil {
			t.Fatalf("the link read %d hours after the keep committed while the kept review's read failed, want its failure", hours)
		}
		if r.recorded86() || keptOf(t, pool, 86) != 1 {
			t.Fatalf("%d hours after the keep: #86 recorded %v, kept facts %d; want no row and the review still kept", hours, r.recorded86(), keptOf(t, pool, 86))
		}
	}
	if deleted := b.pass(t, kept.Add(72*time.Hour)); deleted != 1 {
		t.Fatalf("the pass at the bound deleted %d, want the kept review", deleted)
	}
	if line := b.deletedLine(); !strings.Contains(line, "deleted=1") {
		t.Fatalf("the pass's line = %q, want %q counting 1 deleted:\n%s", line, intake.KeptFactsDeletedLine, b.log.String())
	}
	fails.Store(false)
	if err := r.linkRead("after-the-bound", "legion/CAPTURE-1", captureHead, at); err != nil {
		t.Fatalf("the link read after the bound: %v", err)
	}
	if !r.recorded86() {
		t.Fatal("#86 is not recorded by the read after the bound")
	}
	if decision := reviewerDecision(t, pool); decision != "" {
		t.Fatalf("the round's decision = %q, want none: the review expired at its bound, counted", decision)
	}
}

//nolint:paralleltest // intake.UseTestHooks sets the process's hooks.
func TestRuntimeAFollowHeadSynchronizeWaitsBehindAKeptReview(t *testing.T) {
	var lockTrace replayIdentityTrace
	tracedStore, err := store.OpenGated(t.Context(), testDSN(t), pg.Gate{}, &lockTrace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tracedStore.Close)
	pool := tracedStore.Pool()
	pool.UseProject(testpg.Project)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	seedKeptRoundStart(t, pool, captureHeadUpdated)
	seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
	forgetCapturePullRequest(t, pool)
	var reads, writerReads atomic.Int64
	w := keptFactsRuntime(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads))
	order := &replayRig{t: t, pool: pool, w: w}
	w.handlers = append(w.handlers, replayApplies{order})
	if err := keepAt(w, 5, keptReviewOf(801, "approved", 0)); err != nil {
		t.Fatalf("keep the review: %v", err)
	}
	const recorderID = "link-read:CAPTURE-1:86:serialize"
	const followID = "head-read:86"
	held, release := make(chan struct{}), make(chan struct{})
	releaseRecorder := sync.OnceFunc(func() { close(release) })
	defer releaseRecorder()
	var once sync.Once
	restore := intake.UseTestHooks(intake.TestHooks{Transact: testpg.TransactUnserialized, AfterPullRequestKeys: func(_ context.Context, _, eventID string, _ intake.Fact) {
		if eventID == recorderID {
			once.Do(func() { close(held); <-release })
		}
	}})
	defer restore()
	recorded, followed := make(chan error, 1), make(chan error, 1)
	go func() {
		recorded <- order.linkRead("serialize", "legion/CAPTURE-1", captureHead, intake.StreamPoint{Created: keptStream, Seq: 11})
	}()
	select {
	case <-held:
	case err := <-recorded:
		t.Fatalf("the recorder ended before its hold: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the recorder never reached its hold")
	}
	wait := &replayIdentityWait{number: 86, githubEventID: followID}
	lockTrace.arm(wait)
	go func() {
		head := intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", Before: captureHead, Sender: "author",
			HeadSHA: replayMovedHead}
		_, err := intake.ApplyFact(t.Context(), pool, "github", followID, head, w.handlers...)
		followed <- err
	}()
	var queued bool
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
		select {
		case err := <-followed:
			followed <- err
			return true
		default:
			queued = wait.observed(t, pool)
			return queued
		}
	}) {
		t.Fatal("the followHead synchronize neither waited on #86's identity nor committed")
	}
	releaseRecorder()
	for name, done := range map[string]chan error{"the recorder": recorded, "the followHead synchronize": followed} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s did not end", name)
		}
	}
	if queued {
		wait.requireMarkBackend(t)
	}
	if want, got := []string{"link read", "review", "synchronize to " + replayMovedHead[:7]}, order.applies(); !slices.Equal(got, want) {
		t.Fatalf("the facts applied in order %q, want %q: the kept review before the followHead synchronize", got, want)
	}
	if _, pr := capturePhase(t, pool); pr == nil || pr.HeadSHA != replayMovedHead {
		t.Fatalf("#86 = %+v, want it at the followed head %s", pr, replayMovedHead)
	}
	if facts := storedReviewFacts(t, pool, "acme/widgets", 86); len(facts) != 1 || facts[0].ReviewID != 801 ||
		facts[0].Head != captureHead || facts[0].State != "approved" || facts[0].Dismissed {
		t.Fatalf("stored reviews of #86 after followHead = %+v, want approval 801 of the original head", facts)
	}
	if state, id := reviewerDecisionOf(t, pool, "CAPTURE-1"); state != "approved" || id != 801 {
		t.Fatalf("the round's decision = %s/%d, want approved/801", state, id)
	}
}
