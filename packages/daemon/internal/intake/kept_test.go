package intake

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A stream position read back from the store, whose creation time PostgreSQL keeps to the
// microsecond, orders against JetStream's own, in nanoseconds, by its sequence: the same stream's
// sequence 2 is after its sequence 1 whichever side was read back. A stream made again, at a later
// creation time, is after every position of the stream before it.
//
// Control: compare the creation times unrounded, and sequence 1 read from JetStream is "after"
// sequence 2 read back from the store, which made a kept close newer than its recording do nothing
// (TestRuntimeAFactNakedBehindItsOpenedIsKeptAndApplied found it).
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
			if got := keptFactsBound(consumers.maxAge); got != tc.bound {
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

// With ConsumerSpec.KeptSweepTicks set, the deletion pass runs once for each moment it delivers,
// on the consumers' clock, and at no other: an unbuffered send returns once the pass before it has
// ended. A tick at the bound less one minute deletes nothing; a tick at the bound deletes the kept
// close.
//
// Control: run the pass on its ticker whatever the spec says, and the first tick is never taken
// (the ticker's period is an hour here); the test fails at its send.
func TestTheKeptFactsPassRunsOncePerTestTick(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	spec, err := normalizedSpec(consumerSpec(&lockedBuffer{}))
	if err != nil {
		t.Fatal(err)
	}
	kept := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var now atomic.Pointer[time.Time]
	now.Store(&kept)
	spec.Now = func() time.Time { return *now.Load() }
	ticks := make(chan time.Time)
	spec.KeptSweepTicks = ticks
	consumers := &Consumers{spec: spec, pool: pool, maxAge: time.Hour, sweepEvery: time.Hour}
	ctx := WithStreamPositionForTests(context.Background(), spec.Project, StreamPoint{Created: kept, Seq: 10}, kept)
	if _, err := ApplyFact(ctx, pool, "github", "closed-8", PullRequestClosed{Repo: "sjawhar/legion", Number: 8, HeadSHA: "head"}); err != nil {
		t.Fatalf("keep the close: %v", err)
	}
	run, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- consumers.sweepKeptFacts(run) }()
	defer func() {
		cancel()
		<-done
	}()
	tick := func(at time.Time) {
		t.Helper()
		now.Store(&at)
		select {
		case ticks <- at:
		case <-time.After(10 * time.Second):
			t.Fatalf("the pass did not take the tick at %s", at)
		}
	}
	count := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(context.Background(), `select count(*) from kept_pull_request_facts where number = 8`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	tick(kept.Add(time.Hour - time.Minute))
	tick(kept.Add(time.Hour - time.Minute)) // returns once the first pass ended
	if got := count(); got != 1 {
		t.Fatalf("kept facts of #8 after the passes at the bound less one minute = %d, want 1", got)
	}
	tick(kept.Add(time.Hour))
	tick(kept.Add(time.Hour))
	if got := count(); got != 0 {
		t.Fatalf("kept facts of #8 after the pass at the bound = %d, want none", got)
	}
}

// Every fact that can record a pull request names it, so its identity key is taken in sorted order
// before any handler runs and before any leaf lock: the opened, the read of a link, the read of a
// task's branches and the boot's link reads. Each also carries the point it records the pull
// request at when no stream message delivered it (recordingPoints): the stream position read just
// before its read of GitHub (StreamAt), under the pull request's own repository and number, so two
// of one number in two repositories keep their own points. A fact that records one it did not name
// is refused (ErrPullRequestKeyNotHeld) with nothing written, and runs again with that pull
// request's key taken with its own, before its handlers: the handler of the second attempt finds
// the key held before it records, and the refused attempt's mark was never committed.
//
// Control: take the missing key late, inside the transaction, in place of the refusal, and the
// first attempt records the pull request with its key taken after the handler began, so the test
// counts one attempt where it wants two. Control: drop the point from one recorder's case of
// recordedPullRequests (a recorder that records its pull request at no point), and its row here
// fails, as the daemon's stream-order matrix fails for that recorder. The daemon's
// TestRuntimeEachPullRequestABootReadsIsRecordedAtItsOwnRead runs two of one number through the
// recording, with the control that keys the points by the number alone.
func TestEveryRecorderNamesItsPullRequests(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	at := func(seq uint64) StreamPoint { return StreamPoint{Created: created, Seq: seq} }
	pr := func(repo string, number int) PullRequestLink { return PullRequestLink{Repo: repo, Number: number} }
	read := func(repo string, number int, seq uint64) PullRequestLinkReadDone {
		return PullRequestLinkReadDone{Repo: repo, Number: number, StreamAt: at(seq)}
	}
	for _, tc := range []struct {
		name   string
		fact   Fact
		want   []int
		points map[PullRequestLink]StreamPoint
	}{
		{name: "an opened", fact: PullRequestOpened{Repo: "sjawhar/legion", Number: 42, StreamAt: at(1)}, want: []int{42},
			points: map[PullRequestLink]StreamPoint{pr("sjawhar/legion", 42): at(1)}},
		{name: "a link read", fact: PullRequestLinkReadDone{Issue: "CAPTURE-1", Repo: "sjawhar/legion", Number: 43, StreamAt: at(2)}, want: []int{43},
			points: map[PullRequestLink]StreamPoint{pr("sjawhar/legion", 43): at(2)}},
		{name: "a branch read", fact: PullRequestBranchReadDone{Issue: "CAPTURE-1", Open: []PullRequestOpened{{Repo: "sjawhar/legion", Number: 44},
			{Repo: "sjawhar/legion", Number: 45}}, StreamAt: at(3)},
			want: []int{44, 45}, points: map[PullRequestLink]StreamPoint{pr("sjawhar/legion", 44): at(3), pr("sjawhar/legion", 45): at(3)}},
		{name: "the boot's link reads", fact: DaemonBooted{Links: &BootLinks{Reads: []PullRequestLinkReadDone{read("sjawhar/legion", 46, 4), read("sjawhar/legion", 48, 5)}}},
			want: []int{46, 48}, points: map[PullRequestLink]StreamPoint{pr("sjawhar/legion", 46): at(4), pr("sjawhar/legion", 48): at(5)}},
		{name: "the boot's reads of one number in two repositories", fact: DaemonBooted{Links: &BootLinks{Reads: []PullRequestLinkReadDone{read("Acme/Widgets", 86, 11),
			read("acme/gadgets", 86, 20)}}},
			want: []int{86, 86}, points: map[PullRequestLink]StreamPoint{pr("acme/widgets", 86): at(11), pr("acme/gadgets", 86): at(20)}},
		{name: "a recorder read at no known point", fact: PullRequestLinkReadDone{Issue: "CAPTURE-1", Repo: "sjawhar/legion", Number: 49}, want: []int{49},
			points: map[PullRequestLink]StreamPoint{}},
		{name: "a kept kind, which keeps its own", fact: PullRequestClosed{Repo: "sjawhar/legion", Number: 47}, want: []int{47}, points: map[PullRequestLink]StreamPoint{}},
		{name: "a fact of no pull request", fact: DispatchIssue{Key: "CAPTURE-1"}, points: map[PullRequestLink]StreamPoint{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pullRequestNumbers(tc.fact); !slices.Equal(got, tc.want) {
				t.Fatalf("the pull requests %T names = %v, want %v", tc.fact, got, tc.want)
			}
			if got := recordingPoints(context.Background(), tc.fact); !reflect.DeepEqual(got, tc.points) {
				t.Fatalf("the points %T records its pull requests at = %v, want %v", tc.fact, got, tc.points)
			}
		})
	}
	t.Run("a recording of a pull request the fact did not name is refused and runs again with its key", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		const eventID = "unnamed-recorder"
		type attempt struct {
			heldFirst, markCommitted bool
			refused                  error
		}
		var attempts []attempt
		handler := applyFuncHandler(func(ctx context.Context, tx pgx.Tx, _ Fact) (Result, error) {
			var a attempt
			if err := tx.QueryRow(ctx, `select exists (select 1 from pg_locks where locktype = 'advisory' and classid::bigint = 1208005
				and objid::bigint = 999 and objsubid = 2 and pid = pg_backend_pid() and granted)`).Scan(&a.heldFirst); err != nil {
				return Result{}, err
			}
			if err := pool.QueryRow(ctx, `select exists (select 1 from processed_events where source = 'github' and event_id = $1)`, eventID).Scan(&a.markCommitted); err != nil {
				return Result{}, err
			}
			// The handler fails its transaction with the refusal, as putPullRequest does.
			a.refused = NoteRecorded(ctx, tx, []string{"sjawhar/legion"}, 999)
			attempts = append(attempts, a)
			return Result{}, a.refused
		})
		if _, err := ApplyFact(context.Background(), pool, "github", eventID, PullRequestOpened{Repo: "sjawhar/legion", Number: 42}, handler); err != nil {
			t.Fatalf("apply the fact: %v", err)
		}
		if len(attempts) != 2 {
			t.Fatalf("attempts = %+v, want two: the first refused for #999, the second with its key", attempts)
		}
		if first := attempts[0]; first.heldFirst || !errors.Is(first.refused, ErrPullRequestKeyNotHeld) {
			t.Fatalf("the first attempt = %+v, want #999's key not held and the recording refused with %v", first, ErrPullRequestKeyNotHeld)
		}
		if second := attempts[1]; !second.heldFirst || second.markCommitted || second.refused != nil {
			t.Fatalf("the second attempt = %+v, want #999's key held before its handler, no mark of the refused attempt committed, and the recording noted", second)
		}
	})
}

// A fact runs the test hooks registered for a pull request number it names (UseTestHooksFor): the
// number it keeps a fact of, or one it can record, whatever its repository. A fact of another
// number runs the process's hooks (UseTestHooks). Restoring removes the number's hooks, and a
// number holds one registration at a time.
//
// Control: answer the process's hooks whatever the fact names, and the close of #5 runs the
// process's hooks; the test fails.
func TestTestHooksAreKeyedByPullRequest(t *testing.T) {
	// Not parallel: UseTestHooks sets the process's hooks.
	restoreGlobal := UseTestHooks(TestHooks{Unserialized: false})
	defer restoreGlobal()
	global := hooksFor(DispatchIssue{Key: "CAPTURE-1"})
	restore := UseTestHooksFor(5, TestHooks{Unserialized: true})
	if got := hooksFor(PullRequestClosed{Repo: "other/repo", Number: 5}); got == nil || !got.Unserialized {
		t.Fatalf("the hooks of a close of #5 = %+v, want #5's", got)
	}
	if got := hooksFor(PullRequestBranchReadDone{Issue: "CAPTURE-1", Open: []PullRequestOpened{{Number: 4}, {Number: 5}}}); got == nil || !got.Unserialized {
		t.Fatalf("the hooks of a branch read that can record #5 = %+v, want #5's", got)
	}
	if got := hooksFor(PullRequestClosed{Repo: "sjawhar/legion", Number: 6}); got != global {
		t.Fatalf("the hooks of a close of #6 = %+v, want the process's", got)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("a second registration of #5's hooks did not panic")
			}
		}()
		UseTestHooksFor(5, TestHooks{})
	}()
	restore()
	if got := hooksFor(PullRequestClosed{Repo: "sjawhar/legion", Number: 5}); got != global {
		t.Fatalf("the hooks of a close of #5 after its restore = %+v, want the process's", got)
	}
}

// applyFuncHandler is a handler of one function.
type applyFuncHandler func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error)

func (h applyFuncHandler) Apply(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
	return h(ctx, tx, fact)
}

// Each kept kind's fact comes back whole from its kept row (plan v6 §8): a fact with every exported
// field set is encoded as the keep encodes it (keepOrJudge) and decoded as the recording decodes it
// (decodeKept), under the kind keptKindOf names, and the two are equal. A field the encoding drops
// (an unexported one, `json:"-"`, a type that does not round-trip) comes back zero and fails here.
//
// Control: decode a kind as another type, or drop a kind from decodeKept, and that kind fails.
func TestEachKeptKindsFactRoundTripsThroughItsKeptRow(t *testing.T) {
	t.Parallel()
	for _, fact := range []Fact{PullRequestSynchronized{}, PullRequestClosed{}, PullRequestMerged{}, PullRequestDequeued{},
		PullRequestReview{}, PullRequestChecks{}} {
		filled := reflect.New(reflect.TypeOf(fact)).Elem()
		fillEveryField(t, filled, reflect.TypeOf(fact).Name())
		fact = filled.Interface().(Fact)
		kind, _, _, ok := keptKindOf(fact)
		if !ok {
			t.Fatalf("%T is no kept kind", fact)
		}
		t.Run(kind, func(t *testing.T) {
			raw, err := json.Marshal(fact)
			if err != nil {
				t.Fatalf("encode the %s fact: %v", kind, err)
			}
			decoded, err := decodeKept(kind, raw)
			if err != nil {
				t.Fatalf("decode the kept %s fact: %v", kind, err)
			}
			if !reflect.DeepEqual(decoded, fact) {
				t.Fatalf("the kept %s fact came back as %+v, want %+v", kind, decoded, fact)
			}
		})
	}
}

// fillEveryField sets every exported field of v, recursively, to a value that is not its zero:
// a string named by its path, a number, true, a time in UTC at the second, and a slice or a map of
// one element. A field of a kind it cannot fill fails the test, so a new field's kind is added here.
func fillEveryField(t *testing.T, v reflect.Value, path string) {
	t.Helper()
	if v.Type() == reflect.TypeFor[time.Time]() {
		v.Set(reflect.ValueOf(time.Date(2026, 12, 14, 2, 0, 0, 0, time.UTC)))
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(path)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(7)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Struct:
		for i := range v.NumField() {
			if field := v.Type().Field(i); field.IsExported() {
				fillEveryField(t, v.Field(i), path+"."+field.Name)
			}
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillEveryField(t, v.Elem(), path)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillEveryField(t, v.Index(0), path+"[0]")
	case reflect.Map:
		key, value := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fillEveryField(t, key, path+".key")
		fillEveryField(t, value, path+".value")
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(key, value)
	default:
		t.Fatalf("%s is a %s, which fillEveryField cannot fill", path, v.Kind())
	}
}
