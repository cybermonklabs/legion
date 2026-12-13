package intake

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Kept facts of a pull request no path records are deleted once they are older than the stream's
// MaxAge (72 hours in production, consumerRun.maxAge), by a pass that counts its deletes in one log
// line (KeptFactsDeletedLine): a close and a dequeue of #5 kept at one moment remain at 72 hours less
// one minute, and are gone after a pass at 72 hours, which logs that it deleted 2, while a fact of
// #6 kept an hour later remains.
//
// Controls: with no deletion pass the two facts remain after the bound; a pass that deletes with no
// line leaves no count; a pass that deletes whatever the age deletes them at 72 hours less one
// minute. Each fails the test at its own assertion.
func TestKeptFactsOfAPullRequestNoPathRecordsAreDeletedAndCounted(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	spec, err := normalizedSpec(consumerSpec(logs))
	if err != nil {
		t.Fatal(err)
	}
	kept := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	now := kept
	spec.Now = func() time.Time { return now }
	consumers := &Consumers{spec: spec, pool: pool, maxAge: 72 * time.Hour}
	stream := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	keep := func(seq uint64, at time.Time, eventID string, fact Fact) {
		t.Helper()
		ctx := WithStreamPositionForTests(context.Background(), spec.Project, StreamPoint{Created: stream, Seq: seq}, at)
		if _, err := ApplyFact(ctx, pool, "github", eventID, fact); err != nil {
			t.Fatalf("keep %s: %v", eventID, err)
		}
	}
	keep(10, kept, "closed-5", PullRequestClosed{Repo: "sjawhar/legion", Number: 5, HeadSHA: "head", UpdatedAt: kept})
	keep(11, kept, "dequeued-5", PullRequestDequeued{Repo: "sjawhar/legion", Number: 5, HeadSHA: "head"})
	keep(12, kept.Add(time.Hour), "closed-6", PullRequestClosed{Repo: "sjawhar/legion", Number: 6, HeadSHA: "head", UpdatedAt: kept})
	count := func(number int) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(context.Background(), `select count(*) from kept_pull_request_facts where number = $1`, number).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := count(5); got != 2 {
		t.Fatalf("kept facts of #5 = %d, want the close and the dequeue", got)
	}

	now = kept.Add(72*time.Hour - time.Minute)
	if deleted, err := consumers.DeleteExpiredKeptFacts(context.Background()); err != nil || deleted != 0 {
		t.Fatalf("the pass at 72 hours less one minute deleted %d, %v; want none", deleted, err)
	}
	if got := count(5); got != 2 {
		t.Fatalf("kept facts of #5 at 72 hours less one minute = %d, want both", got)
	}

	now = kept.Add(72 * time.Hour)
	if deleted, err := consumers.DeleteExpiredKeptFacts(context.Background()); err != nil || deleted != 2 {
		t.Fatalf("the pass at 72 hours deleted %d, %v; want 2", deleted, err)
	}
	if got := count(5); got != 0 {
		t.Fatalf("kept facts of #5 after the pass at 72 hours = %d, want none", got)
	}
	if got := count(6); got != 1 {
		t.Fatalf("kept facts of #6, kept an hour later, = %d, want it kept", got)
	}
	var line string
	for _, l := range strings.Split(logs.String(), "\n") {
		if strings.Contains(l, KeptFactsDeletedLine) {
			line = l
		}
	}
	if !strings.Contains(line, "deleted=2") {
		t.Fatalf("the pass's line = %q, want %q counting 2 deleted:\n%s", line, KeptFactsDeletedLine, logs)
	}
}

// A stream position read back from the store, whose creation time PostgreSQL keeps to the
// microsecond, orders against JetStream's own, in nanoseconds, by its sequence: the same stream's
// sequence 2 is after its sequence 1 whichever side was read back. A stream made again, at a later
// creation time, is after every position of the stream before it.
//
// Control: compare the creation times unrounded, and sequence 1 read from JetStream is "after"
// sequence 2 read back from the store, which made a kept close newer than its recording do nothing
// (TestAFactNakedBehindItsOpenedIsKeptAndApplied found it).
func TestAStreamPointReadBackFromTheStoreOrdersAsJetStreamsOwn(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 12, 13, 15, 0, 0, 123456789, time.UTC)
	stored := created.Truncate(time.Microsecond)
	jetstream := func(seq uint64) StreamPoint { return StreamPoint{Created: created, Seq: seq} }
	store := func(seq uint64) StreamPoint { return StreamPoint{Created: stored, Seq: seq} }
	if !jetstream(1).Before(store(2)) || store(2).Before(jetstream(1)) {
		t.Fatal("sequence 1 from JetStream does not order before sequence 2 read back from the store")
	}
	if !store(1).Before(jetstream(2)) || jetstream(2).Before(store(1)) {
		t.Fatal("sequence 1 read back from the store does not order before sequence 2 from JetStream")
	}
	if jetstream(1).Before(store(1)) || store(1).Before(jetstream(1)) {
		t.Fatal("one position read from JetStream and read back from the store orders before itself")
	}
	remade := StreamPoint{Created: created.Add(time.Hour), Seq: 1}
	if !jetstream(9).Before(remade) {
		t.Fatal("a stream made again does not order after the stream before it")
	}
}

// The kept facts' bound is the stream's MaxAge as the consumers read it when they opened, whatever
// it is: a stream of 1 hour deletes a kept fact an hour old and keeps one kept half an hour ago.
// A stream that deletes nothing (a MaxAge of 0) gives the kept facts a bound of their own,
// KeptFactsBoundWithoutMaxAge, so the table cannot grow without one.
//
// Control: hold the bound at 72 hours whatever the stream says, and the run of a stream of 1 hour
// deletes nothing at an hour; take the bound away for a MaxAge of 0, and that run keeps its fact
// for ever.
func TestTheKeptFactsBoundFollowsTheStreamsMaxAge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		maxAge time.Duration
		bound  time.Duration
	}{
		{name: "a stream of one hour", maxAge: time.Hour, bound: time.Hour},
		{name: "a stream that deletes nothing", maxAge: 0, bound: KeptFactsBoundWithoutMaxAge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			spec, err := normalizedSpec(consumerSpec(&lockedBuffer{}))
			if err != nil {
				t.Fatal(err)
			}
			kept := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
			now := kept
			spec.Now = func() time.Time { return now }
			consumers := &Consumers{spec: spec, pool: pool, maxAge: tc.maxAge}
			if got := consumers.keptFactsBound(); got != tc.bound {
				t.Fatalf("the kept facts' bound = %s, want %s", got, tc.bound)
			}
			stream := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			ctx := WithStreamPositionForTests(context.Background(), spec.Project, StreamPoint{Created: stream, Seq: 10}, kept)
			if _, err := ApplyFact(ctx, pool, "github", "closed-7", PullRequestClosed{Repo: "sjawhar/legion", Number: 7, HeadSHA: "head", UpdatedAt: kept}); err != nil {
				t.Fatalf("keep the close: %v", err)
			}
			now = kept.Add(tc.bound / 2)
			if deleted, err := consumers.DeleteExpiredKeptFacts(context.Background()); err != nil || deleted != 0 {
				t.Fatalf("the pass at half the bound deleted %d, %v; want none", deleted, err)
			}
			now = kept.Add(tc.bound)
			if deleted, err := consumers.DeleteExpiredKeptFacts(context.Background()); err != nil || deleted != 1 {
				t.Fatalf("the pass at the bound deleted %d, %v; want the kept close", deleted, err)
			}
		})
	}
}

// Every fact that can record a pull request names it, so its identity key is taken in sorted order
// before any handler runs and before any leaf lock: the opened, the read of a link, the read of a
// task's branches and the boot's link reads. A fact that records one it did not name is refused
// (ErrPullRequestKeyNotHeld), with nothing written.
//
// Control: take the missing key late, inside the transaction, in place of the refusal, and the
// second half of this test records the pull request instead of refusing, so it fails.
func TestEveryRecorderNamesItsPullRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact Fact
		want []int
	}{
		{name: "an opened", fact: PullRequestOpened{Repo: "sjawhar/legion", Number: 42}, want: []int{42}},
		{name: "a link read", fact: PullRequestLinkReadDone{Issue: "CAPTURE-1", Repo: "sjawhar/legion", Number: 43}, want: []int{43}},
		{name: "a branch read", fact: PullRequestBranchReadDone{Issue: "CAPTURE-1", Open: []PullRequestOpened{{Number: 44}, {Number: 45}}}, want: []int{44, 45}},
		{name: "the boot's link reads", fact: DaemonBooted{Links: &BootLinks{Reads: []PullRequestLinkReadDone{{Number: 46}}}}, want: []int{46}},
		{name: "a kept kind, which keeps its own", fact: PullRequestClosed{Repo: "sjawhar/legion", Number: 47}, want: []int{47}},
		{name: "a fact of no pull request", fact: DispatchIssue{Key: "CAPTURE-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pullRequestNumbers(tc.fact); !slices.Equal(got, tc.want) {
				t.Fatalf("the pull requests %T names = %v, want %v", tc.fact, got, tc.want)
			}
		})
	}
	t.Run("a recording of a pull request the fact did not name is refused", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		var refused error
		handler := applyFuncHandler(func(ctx context.Context, tx pgx.Tx, _ Fact) (Result, error) {
			refused = NoteRecorded(ctx, tx, []string{"sjawhar/legion"}, 999)
			return Result{}, nil
		})
		if _, err := ApplyFact(context.Background(), pool, "github", "unnamed-recorder", PullRequestOpened{Repo: "sjawhar/legion", Number: 42}, handler); err != nil {
			t.Fatalf("apply the fact: %v", err)
		}
		if !errors.Is(refused, ErrPullRequestKeyNotHeld) {
			t.Fatalf("the recording of a pull request the fact did not name = %v, want %v", refused, ErrPullRequestKeyNotHeld)
		}
	})
}

// applyFuncHandler is a handler of one function.
type applyFuncHandler func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error)

func (h applyFuncHandler) Apply(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
	return h(ctx, tx, fact)
}
