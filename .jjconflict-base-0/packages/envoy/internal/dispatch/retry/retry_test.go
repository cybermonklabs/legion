package retry

import (
	"math"
	"slices"
	"testing"
	"time"
)

const (
	ms     = time.Millisecond
	sec    = time.Second
	minute = time.Minute
)

// queueBackoff is the schedule of the durable retry queues (Delay): 1 s doubling to 5 min.
var queueBackoff = Backoff{Base: time.Second, Cap: 5 * time.Minute}

// drawBottom and drawTop stand in for rand.Int64N at the two ends of what it answers: 0, and one
// less than the bound it is handed.
func drawBottom(int64) int64 { return 0 }
func drawTop(n int64) int64  { return n - 1 }

// randomBottom and randomTop stand in for rand.Float64 at the two ends of what it answers: 0, and
// the float64 just below 1.
func randomBottom() float64 { return 0 }
func randomTop() float64    { return math.Nextafter(1, 0) }

func TestDelayDoublesUpToTheMax(t *testing.T) {
	t.Parallel()
	cases := []struct {
		attempts int
		want     time.Duration
	}{
		{-1, time.Second},
		{0, time.Second},
		{1, time.Second},
		{2, 2 * time.Second},
		{3, 4 * time.Second},
		{4, 8 * time.Second},
		{5, 16 * time.Second},
		{6, 32 * time.Second},
		{7, 64 * time.Second},
		{8, 128 * time.Second},
		{9, 256 * time.Second},
		{10, 5 * time.Minute},
		{11, 5 * time.Minute},
	}
	for _, tc := range cases {
		if got := Delay(tc.attempts); got != tc.want {
			t.Errorf("Delay(%d) = %v, want %v", tc.attempts, got, tc.want)
		}
	}
}

func TestABackoffDoublesFromItsBaseToItsCap(t *testing.T) {
	t.Parallel()
	want := []time.Duration{1 * sec, 2 * sec, 4 * sec, 8 * sec, 16 * sec, 32 * sec, 64 * sec, 128 * sec, 256 * sec, 5 * minute, 5 * minute, 5 * minute}
	for i, w := range want {
		if got := queueBackoff.Ceiling(i + 1); got != w {
			t.Errorf("Ceiling(%d) = %v, want %v", i+1, got, w)
		}
	}
}

func TestABackoffReadsAnAttemptBelowOneAsTheFirst(t *testing.T) {
	t.Parallel()
	for _, attempt := range []int{0, -1} {
		if got := queueBackoff.Ceiling(attempt); got != time.Second {
			t.Errorf("Ceiling(%d) = %v, want the first wait, 1s", attempt, got)
		}
		if got := queueBackoff.Wait(attempt); got != time.Second {
			t.Errorf("Wait(%d) = %v, want the first wait, 1s", attempt, got)
		}
	}
}

func TestNextStartsAtTheBaseAndDoublesToTheCap(t *testing.T) {
	t.Parallel()
	cases := []struct {
		previous, want time.Duration
	}{
		{0, time.Second},
		{-1, time.Second},
		{time.Second, 2 * time.Second},
		{1500 * ms, 3 * time.Second},
		{200 * time.Second, 5 * time.Minute},
		{5 * time.Minute, 5 * time.Minute},
	}
	for _, tc := range cases {
		if got := queueBackoff.Next(tc.previous); got != tc.want {
			t.Errorf("Next(%v) = %v, want %v", tc.previous, got, tc.want)
		}
	}
}

func TestABackoffNeverOverflows(t *testing.T) {
	t.Parallel()
	longest := time.Duration(math.MaxInt64)
	for _, b := range []Backoff{queueBackoff, {Base: time.Second, Cap: longest}} {
		for _, attempt := range []int{64, 1000, math.MaxInt} {
			if got := b.Ceiling(attempt); got != b.Cap {
				t.Errorf("%+v: Ceiling(%d) = %v, want the cap %v", b, attempt, got, b.Cap)
			}
		}
		for _, previous := range []time.Duration{longest/2 + 1, longest - 1, longest} {
			if got := b.Next(previous); got != b.Cap {
				t.Errorf("%+v: Next(%v) = %v, want the cap %v", b, previous, got, b.Cap)
			}
		}
	}
	added := Backoff{Base: time.Second, Cap: longest, Jitter: AddUpToCeilingOver(1, drawTop)}
	if got := added.Wait(1000); got != longest {
		t.Errorf("a wait that adds up to its whole ceiling to the longest ceiling = %v, want %v", got, longest)
	}
	full := Backoff{Base: time.Second, Cap: longest, Jitter: DrawBelowCeiling(randomTop)}
	if got := full.Wait(1000); got <= 0 || got >= longest {
		t.Errorf("a wait drawn below the longest ceiling = %v, want within (0, %v)", got, longest)
	}
}

func TestACapBelowItsBaseReadsAsTheBase(t *testing.T) {
	t.Parallel()
	b := Backoff{Base: 2 * time.Second, Cap: time.Second}
	for _, attempt := range []int{1, 2, 10} {
		if got := b.Ceiling(attempt); got != 2*time.Second {
			t.Errorf("Ceiling(%d) = %v, want the base, 2s", attempt, got)
		}
	}
	for _, previous := range []time.Duration{0, time.Second, 2 * time.Second, time.Minute} {
		if got := b.Next(previous); got != 2*time.Second {
			t.Errorf("Next(%v) = %v, want the base, 2s", previous, got)
		}
	}
}

func TestEachJitterStaysWithinItsBounds(t *testing.T) {
	t.Parallel()
	ceiling := 10 * time.Second
	cases := []struct {
		name   string
		jitter Jitter
		want   time.Duration
	}{
		{"no jitter", Jitter{}, ceiling},
		{"added half, its draw at 0", AddUpToCeilingOver(2, drawBottom), ceiling},
		{"added half, its draw at its top", AddUpToCeilingOver(2, drawTop), ceiling + ceiling/2},
		{"full, its draw at 0", DrawBelowCeiling(randomBottom), 0},
		{"full, its draw just below 1", DrawBelowCeiling(randomTop), ceiling - time.Nanosecond},
	}
	for _, tc := range cases {
		b := Backoff{Base: ceiling, Cap: ceiling, Jitter: tc.jitter}
		if got := b.Wait(1); got != tc.want {
			t.Errorf("%s: Wait(1) = %v, want %v", tc.name, got, tc.want)
		}
		if got := b.Ceiling(1); got != ceiling {
			t.Errorf("%s: Ceiling(1) = %v, want %v with no jitter", tc.name, got, ceiling)
		}
	}
	var handed int64
	odd := Backoff{Base: 3, Cap: 3, Jitter: AddUpToCeilingOver(2, func(n int64) int64 { handed = n; return n - 1 })}
	if got := odd.Wait(1); got != 4 || handed != 2 {
		t.Errorf("a 3ns ceiling's added half drew from [0, %d) and waited %v, want [0, 2) and 4ns", handed, got)
	}
}

// reading is how a schedule row reads its waits, as its caller does.
type reading int

const (
	// byAttempt: the n'th wait is Ceiling(n).
	byAttempt reading = iota
	// byAttemptJittered: the n'th wait is Wait(n).
	byAttemptJittered
	// byPrevious: the first wait is Next(from), and each later one Next of the one before.
	byPrevious
)

func TestEachCallersBackoffKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	rows := []struct {
		caller  string
		backoff Backoff
		reading reading
		from    time.Duration
		waits   []time.Duration
	}{
		{
			caller:  "B1 retry.Delay (the outbox's rows, embedqueue's rows)",
			backoff: Backoff{Base: 1 * sec, Cap: 5 * minute},
			waits:   []time.Duration{1 * sec, 2 * sec, 4 * sec, 8 * sec, 16 * sec, 32 * sec, 64 * sec, 128 * sec, 256 * sec, 300 * sec, 300 * sec},
		},
		{
			caller:  "B2 embedqueue batchBackoff, its draw at 0",
			backoff: Backoff{Base: 1 * sec, Cap: 5 * minute, Jitter: AddUpToCeilingOver(2, drawBottom)},
			reading: byAttemptJittered,
			waits:   []time.Duration{1 * sec, 2 * sec, 4 * sec, 8 * sec, 16 * sec, 32 * sec, 64 * sec, 128 * sec, 256 * sec, 300 * sec, 300 * sec},
		},
		{
			caller:  "B2 embedqueue batchBackoff, its draw at its top",
			backoff: Backoff{Base: 1 * sec, Cap: 5 * minute, Jitter: AddUpToCeilingOver(2, drawTop)},
			reading: byAttemptJittered,
			waits:   []time.Duration{1500 * ms, 3 * sec, 6 * sec, 12 * sec, 24 * sec, 48 * sec, 96 * sec, 192 * sec, 384 * sec, 450 * sec, 450 * sec},
		},
		{
			caller:  "B3 redeliver backoff",
			backoff: Backoff{Base: 2 * minute, Cap: time.Hour},
			waits:   []time.Duration{2 * minute, 4 * minute, 8 * minute, 16 * minute, 32 * minute, 60 * minute, 60 * minute},
		},
		{
			caller:  "B4 docs catchUpRetryBackoff",
			backoff: Backoff{Base: 2 * sec, Cap: 1 * minute},
			waits:   []time.Duration{2 * sec, 4 * sec, 8 * sec, 16 * sec, 32 * sec, 60 * sec, 60 * sec},
		},
		{
			caller:  "B5 embedqueue CountsDeps.backoff, its ceilings",
			backoff: Backoff{Base: 10 * sec, Cap: 10 * minute, Jitter: DrawBelowCeiling(randomTop)},
			waits:   []time.Duration{10 * sec, 20 * sec, 40 * sec, 80 * sec, 160 * sec, 320 * sec, 600 * sec, 600 * sec},
		},
		{
			caller:  "B5 embedqueue CountsDeps.backoff, its draw at 0",
			backoff: Backoff{Base: 10 * sec, Cap: 10 * minute, Jitter: DrawBelowCeiling(randomBottom)},
			reading: byAttemptJittered,
			waits:   []time.Duration{0, 0, 0, 0, 0, 0, 0, 0},
		},
		{
			caller:  "B5 embedqueue CountsDeps.backoff, its draw just below 1",
			backoff: Backoff{Base: 10 * sec, Cap: 10 * minute, Jitter: DrawBelowCeiling(randomTop)},
			reading: byAttemptJittered,
			waits: []time.Duration{
				10*sec - 1, 20*sec - 1, 40*sec - 1, 80*sec - 1, 160*sec - 1, 320*sec - 1, 600*sec - 1, 600*sec - 1,
			},
		},
		{
			caller:  "B6 api mentionOrderRetry",
			backoff: Backoff{Base: 50 * ms, Cap: 2 * sec},
			waits:   []time.Duration{50 * ms, 100 * ms, 200 * ms, 400 * ms, 800 * ms, 1600 * ms, 2000 * ms, 2000 * ms},
		},
		{
			caller:  "B7 cireconcile verifyRetryAfter",
			backoff: Backoff{Base: 1 * minute, Cap: 8 * minute},
			waits:   []time.Duration{1 * minute, 2 * minute, 4 * minute, 8 * minute, 8 * minute},
		},
		{
			caller:  "B8 cireconcile unrecordedRetryAfter",
			backoff: Backoff{Base: 10 * minute, Cap: 6 * time.Hour},
			waits:   []time.Duration{10 * minute, 20 * minute, 40 * minute, 80 * minute, 160 * minute, 320 * minute, 360 * minute, 360 * minute},
		},
		{
			caller:  "B9 api takeoverRetry.again",
			backoff: Backoff{Base: 250 * ms, Cap: 2 * sec},
			reading: byPrevious,
			waits:   []time.Duration{250 * ms, 500 * ms, 1000 * ms, 2000 * ms, 2000 * ms},
		},
		{
			caller:  "B10 api eventGapReread.schedule, its default first",
			backoff: Backoff{Base: 10 * ms, Cap: max(250*ms, 10*ms)},
			reading: byPrevious,
			waits:   []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms, 160 * ms, 250 * ms, 250 * ms},
		},
		{
			caller:  "B10 api eventGapReread.schedule, a first of 400ms",
			backoff: Backoff{Base: 400 * ms, Cap: max(250*ms, 400*ms)},
			reading: byPrevious,
			waits:   []time.Duration{400 * ms, 400 * ms},
		},
		{
			caller:  "B11 api eventFeedHead",
			backoff: Backoff{Base: 10 * ms, Cap: 250 * ms},
			reading: byPrevious,
			waits:   []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms, 160 * ms, 250 * ms, 250 * ms},
		},
		{
			caller:  "B12 delivery retryHeld",
			backoff: Backoff{Base: 250 * ms, Cap: 2 * sec},
			reading: byPrevious,
			waits:   []time.Duration{250 * ms, 500 * ms, 1000 * ms, 2000 * ms, 2000 * ms},
		},
		{
			caller:  "B13 docs compactionQueue settle, from the default timing",
			backoff: Backoff{Base: 1 * sec, Cap: 1 * minute},
			reading: byPrevious,
			waits:   []time.Duration{1 * sec, 2 * sec, 4 * sec, 8 * sec, 16 * sec, 32 * sec, 60 * sec, 60 * sec},
		},
		{
			caller:  "B14 docs closeWhenFree",
			backoff: Backoff{Base: 1 * ms, Cap: 50 * ms},
			reading: byPrevious,
			waits:   []time.Duration{1 * ms, 2 * ms, 4 * ms, 8 * ms, 16 * ms, 32 * ms, 50 * ms, 50 * ms},
		},
		{
			caller:  "B15 docs RunTaskProgressReconciliation",
			backoff: Backoff{Base: 1 * sec, Cap: 1 * minute},
			reading: byPrevious,
			waits:   []time.Duration{1 * sec, 2 * sec, 4 * sec, 8 * sec, 16 * sec, 32 * sec},
		},
		{
			caller:  "B16 events Horizon.Await",
			backoff: Backoff{Base: 10 * ms, Cap: 250 * ms},
			reading: byPrevious,
			waits:   []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms, 160 * ms, 250 * ms, 250 * ms},
		},
		{
			caller:  "B17 graphcensus recordBackfillHorizon",
			backoff: Backoff{Base: 10 * ms, Cap: 250 * ms},
			reading: byPrevious,
			waits:   []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms, 160 * ms, 250 * ms, 250 * ms},
		},
		{
			caller:  "B18 legion Intake.untilDone",
			backoff: Backoff{Base: 1 * sec, Cap: 30 * sec},
			reading: byPrevious,
			waits:   []time.Duration{1 * sec, 2 * sec, 4 * sec, 8 * sec, 16 * sec, 30 * sec, 30 * sec},
		},
		{
			caller:  "B19 store lockMigrations",
			backoff: Backoff{Base: 50 * ms, Cap: 1 * sec},
			reading: byPrevious,
			waits:   []time.Duration{50 * ms, 100 * ms, 200 * ms, 400 * ms, 800 * ms, 1000 * ms, 1000 * ms},
		},
		{
			caller:  "B20 textversions toHorizon",
			backoff: Backoff{Base: 1 * sec, Cap: 8 * sec},
			reading: byPrevious,
			waits:   []time.Duration{1 * sec, 2 * sec, 4 * sec, 8 * sec, 8 * sec},
		},
		{
			caller:  "B21 textversions fillUnder, a failed pass",
			backoff: Backoff{Base: 1 * sec, Cap: 1 * minute},
			reading: byPrevious,
			waits:   []time.Duration{1 * sec, 2 * sec, 4 * sec, 8 * sec, 16 * sec, 32 * sec, 60 * sec, 60 * sec},
		},
		{
			caller:  "B22 textversions fillUnder, a horizon held below",
			backoff: Backoff{Base: 1 * sec, Cap: 8 * sec},
			reading: byPrevious,
			waits:   []time.Duration{1 * sec, 2 * sec, 4 * sec, 8 * sec, 8 * sec},
		},
		{
			caller:  "B23 embed RateLimitedEmbedder.backOff",
			backoff: Backoff{Base: 750 * ms, Cap: 5 * minute},
			reading: byPrevious,
			waits:   []time.Duration{750 * ms, 1500 * ms, 3 * sec, 6 * sec, 12 * sec, 24 * sec, 48 * sec, 96 * sec, 192 * sec, 300 * sec, 300 * sec},
		},
		{
			caller:  "B23 embed RateLimitedEmbedder.backOff, from a pace of 1.2s",
			backoff: Backoff{Base: 750 * ms, Cap: 5 * minute},
			reading: byPrevious,
			from:    1200 * ms,
			waits:   []time.Duration{2400 * ms},
		},
		{
			caller:  "B24 delivery askGitHubPage",
			backoff: Backoff{Base: 1 * sec, Cap: 2 * sec},
			waits:   []time.Duration{1 * sec, 2 * sec},
		},
		{
			caller:  "B25 docs task progress batch retry",
			backoff: Backoff{Base: 200 * ms, Cap: 1 * sec},
			waits:   []time.Duration{200 * ms, 400 * ms, 800 * ms, 1000 * ms, 1000 * ms},
		},
		{
			caller:  "B26 legionfacts heldBackoff (duty.Backoff)",
			backoff: Backoff{Base: 250 * ms, Cap: 10 * sec},
			reading: byPrevious,
			waits:   []time.Duration{250 * ms, 500 * ms, 1000 * ms, 2 * sec, 4 * sec, 8 * sec, 10 * sec, 10 * sec},
		},
		{
			caller:  "B27 mergewindow passRetry",
			backoff: Backoff{Base: 5 * sec, Cap: 1 * minute},
			waits:   []time.Duration{5 * sec, 10 * sec, 20 * sec, 40 * sec, 60 * sec, 60 * sec},
		},
	}
	for _, row := range rows {
		t.Run(row.caller, func(t *testing.T) {
			got := make([]time.Duration, len(row.waits))
			previous := row.from
			for i := range got {
				switch row.reading {
				case byAttempt:
					got[i] = row.backoff.Ceiling(i + 1)
				case byAttemptJittered:
					got[i] = row.backoff.Wait(i + 1)
				case byPrevious:
					got[i] = row.backoff.Next(previous)
					previous = got[i]
				}
			}
			if !slices.Equal(got, row.waits) {
				t.Fatalf("waits %v, want %v", got, row.waits)
			}
		})
	}
}
