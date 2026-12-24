package intake

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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
			clock := clocktest.New(kept)
			spec.Clock = clock
			consumers := &Consumers{spec: spec, pool: pool, maxAge: tc.maxAge}
			if got := keptFactsBound(consumers.maxAge); got != tc.bound {
				t.Fatalf("the kept facts' bound = %s, want %s", got, tc.bound)
			}
			stream := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			ctx := WithStreamPositionForTests(context.Background(), spec.Project, StreamPoint{Created: stream, Seq: 10}, kept)
			if _, err := ApplyFact(ctx, testpg.ForProject(pool), "github", "closed-7", PullRequestClosed{Repo: "sjawhar/legion", Number: 7, HeadSHA: "head", UpdatedAt: kept}); err != nil {
				t.Fatalf("keep the close: %v", err)
			}
			clock.Set(kept.Add(tc.bound / 2))
			if deleted, err := consumers.DeleteExpiredKeptFacts(context.Background()); err != nil || deleted != 0 {
				t.Fatalf("the pass at half the bound deleted %d, %v; want none", deleted, err)
			}
			clock.Set(kept.Add(tc.bound))
			if deleted, err := consumers.DeleteExpiredKeptFacts(context.Background()); err != nil || deleted != 1 {
				t.Fatalf("the pass at the bound deleted %d, %v; want the kept close", deleted, err)
			}
		})
	}
}

func TestRetentionSweepDeletesOnlyExpiredLegacyNoticeMarks(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	if _, err := pool.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values
		('outbox-notice-published', 'old', now() - interval '73 hours'),
		('outbox-notice-published', 'recent', now() - interval '71 hours'),
		('api', 'old', now() - interval '73 hours')`); err != nil {
		t.Fatalf("seed two notice marks and an unrelated processed event: %v", err)
	}
	marks := func() []string {
		t.Helper()
		rows, err := pool.Query(ctx, `select source || '/' || event_id from processed_events order by source, event_id`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := marks(); !slices.Equal(got, []string{"api/old", "outbox-notice-published/old", "outbox-notice-published/recent"}) {
		t.Fatalf("marks before the sweep = %v, want all three seed marks", got)
	}
	spec, err := normalizedSpec(consumerSpec(&lockedBuffer{}))
	if err != nil {
		t.Fatal(err)
	}
	ticks := make(chan time.Time)
	spec.KeptSweepTicks = ticks
	consumers := &Consumers{spec: spec, pool: pool}
	done := make(chan error, 1)
	go func() { done <- consumers.sweepKeptFacts(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("retention sweep: %v", err)
		}
	}()
	for range 2 {
		select {
		case ticks <- time.Time{}:
		case <-ctx.Done():
			t.Fatalf("retention pass did not finish: %v", ctx.Err())
		}
	}
	if got := marks(); !slices.Equal(got, []string{"api/old", "outbox-notice-published/recent"}) {
		t.Fatalf("marks after the sweep = %v, want the recent notice mark and the unrelated event only", got)
	}
}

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

			a.refused = NoteRecorded(ctx, tx, []string{"sjawhar/legion"}, 999)
			attempts = append(attempts, a)
			return Result{}, a.refused
		})
		if _, err := ApplyFact(context.Background(), testpg.ForProject(pool), "github", eventID, PullRequestOpened{Repo: "sjawhar/legion", Number: 42}, handler); err != nil {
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

type applyFuncHandler func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error)

func (h applyFuncHandler) Apply(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
	return h(ctx, tx, fact)
}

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
