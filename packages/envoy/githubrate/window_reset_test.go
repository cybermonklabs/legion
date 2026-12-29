package githubrate

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func clockAt(t *testing.T, clock string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.TimeOnly, clock)
	if err != nil {
		t.Fatal(err)
	}
	return time.Date(2026, 12, 27, parsed.Hour(), parsed.Minute(), parsed.Second(), 0, time.UTC)
}

func windowsText(windows []Window) string {
	parts := make([]string, 0, len(windows))
	for _, window := range windows {
		parts = append(parts, fmt.Sprintf("%s %d/%d under %s", window.Resource, window.Used, window.Limit, window.Reset.Format(time.TimeOnly)))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func coreWindow(used int, reset time.Time) Window {
	return Window{Resource: Core, Limit: 15000, Remaining: 15000 - used, Used: used, Reset: reset.UTC()}
}

// resetRig sends each answer through the counting transport, as any call of the process meets it,
// then hands GitHub's counter to Observe, as the rate reading does.
type resetRig struct {
	t       *testing.T
	server  *windowServer
	path    string
	now     time.Time
	counter *Counter
	client  *http.Client
}

func newResetRig(t *testing.T, start time.Time) *resetRig {
	t.Helper()
	server, path := newWindowServer(t)
	rig := &resetRig{t: t, server: server, path: path, now: start}
	rig.counter = NewCounterWithClock(func() time.Time { return rig.now })
	rig.counter.Register("ghs_first", "101")
	rig.client = &http.Client{Transport: rig.counter.Transport("", nil)}
	return rig
}

func (r *resetRig) meter(at string, reset time.Time, used int) {
	r.t.Helper()
	r.now = clockAt(r.t, at)
	r.server.set(reset, used)
	call(r.t, r.client, r.path, "Bearer ghs_first", "outbox")
}

func TestMeteredRepliesCarryNoCountOfAnEarlierReset(t *testing.T) {
	rig := newResetRig(t, clockAt(t, "09:59:10"))
	earlier, later := clockAt(t, "10:59:00"), clockAt(t, "11:03:00")
	rig.meter("09:59:10", earlier, 500)
	rig.meter("10:03:10", later, 2)
	got := rig.counter.Windows("101")
	if want := []Window{coreWindow(500, earlier), coreWindow(2, later)}; !reflect.DeepEqual(got, want) {
		t.Errorf("the emitted windows are %s, want %s", windowsText(got), windowsText(want))
	}
	for _, window := range got {
		if window.Reset.Equal(later) && window.Used != 2 {
			t.Errorf("the window under 11:03:00 says %d, want 2: the count of reset 10:59:00 carried into it", window.Used)
		}
	}
}

func TestMeteredRepliesOutOfOrderEmitOneWindowForEachReset(t *testing.T) {
	rig := newResetRig(t, clockAt(t, "10:02:00"))
	for _, answer := range []struct {
		at, reset string
		used      int
	}{{"10:02:00", "11:03:00", 6000}, {"10:03:00", "11:01:00", 6001}, {"10:04:00", "11:07:00", 6002}} {
		rig.meter(answer.at, clockAt(t, answer.reset), answer.used)
	}
	want := []Window{coreWindow(6001, clockAt(t, "11:01:00")), coreWindow(6000, clockAt(t, "11:03:00")), coreWindow(6002, clockAt(t, "11:07:00"))}
	if got := rig.counter.Windows("101"); !reflect.DeepEqual(got, want) {
		t.Errorf("the emitted windows are %s, want %s", windowsText(got), windowsText(want))
	}
}

func (r *resetRig) answer(at string, reset time.Time, used int) (Bucket, Bucket, error) {
	r.t.Helper()
	r.now = clockAt(r.t, at)
	r.server.set(reset, used)
	answer, err := CoreBucket(call(r.t, r.client, r.path, "Bearer ghs_first", "api"))
	if err != nil {
		r.t.Fatal(err)
	}
	read, err := r.counter.Observe("101", Core, answer)
	return answer, read, err
}

func TestEachResetPublishesItsOwnLargestUsed(t *testing.T) {
	rig := newResetRig(t, clockAt(t, "10:02:00"))
	var want []Window
	for i, answer := range []struct {
		at, reset string
		used      int
	}{
		{"10:02:00", "11:03:00", 6000},
		{"10:03:00", "11:01:00", 6001},
		{"10:04:00", "11:07:00", 6002},
	} {
		reset := clockAt(t, answer.reset)
		_, read, err := rig.answer(answer.at, reset, answer.used)
		if err != nil || read.Used != answer.used || !read.Reset.Equal(reset) {
			t.Errorf("answer %d's reading says %d under %s (conflict %v), want %d under %s",
				i+1, read.Used, read.Reset.Format(time.TimeOnly), err, answer.used, answer.reset)
		}
		want = append(want, coreWindow(answer.used, reset))
		slices.SortFunc(want, func(a, b Window) int { return a.Reset.Compare(b.Reset) })
		if got := rig.counter.Windows("101"); !reflect.DeepEqual(got, want) {
			t.Errorf("after answer %d the published windows are %s, want %s", i+1, windowsText(got), windowsText(want))
		}
	}
}

func TestALaterResetCarriesNoCountOfAnEarlierReset(t *testing.T) {
	rig := newResetRig(t, clockAt(t, "09:59:10"))
	earlier, later := clockAt(t, "10:59:00"), clockAt(t, "11:03:00")
	if _, _, err := rig.answer("09:59:10", earlier, 500); err != nil {
		t.Fatal(err)
	}
	_, read, err := rig.answer("10:03:10", later, 2)
	if err != nil || read.Used != 2 || !read.Reset.Equal(later) {
		t.Errorf("the 11:03 reading says %d under %s (conflict %v), want 2 under 11:03:00", read.Used, read.Reset.Format(time.TimeOnly), err)
	}
	want := []Window{coreWindow(500, earlier), coreWindow(2, later)}
	if got := rig.counter.Windows("101"); !reflect.DeepEqual(got, want) {
		t.Errorf("the published windows are %s, want %s", windowsText(got), windowsText(want))
	}
	rig.now = earlier
	if got, want := rig.counter.Windows("101"), []Window{coreWindow(2, later)}; !reflect.DeepEqual(got, want) {
		t.Errorf("at 10:59:00 the published windows are %s, want %s: a reset ends its own window alone", windowsText(got), windowsText(want))
	}
}

func TestEachExactResetIsItsOwnWindow(t *testing.T) {
	rig := newResetRig(t, clockAt(t, "10:00:00"))
	reset := clockAt(t, "11:00:00")
	var want []Window
	for _, answer := range []struct {
		drift time.Duration
		used  int
	}{{0, 10}, {time.Second, 11}, {-time.Second, 12}, {2 * time.Second, 13}, {-2 * time.Second, 14}, {0, 15}} {
		_, read, err := rig.answer("10:00:00", reset.Add(answer.drift), answer.used)
		if err != nil || read.Used != answer.used || !read.Reset.Equal(reset.Add(answer.drift)) {
			t.Errorf("an answer %s off the reset reads %d under %s (conflict %v), want its own %d",
				answer.drift, read.Used, read.Reset.Format(time.TimeOnly), err, answer.used)
		}
		if answer.drift != 0 || answer.used == 15 {
			want = append(want, coreWindow(answer.used, reset.Add(answer.drift)))
		}
	}
	slices.SortFunc(want, func(a, b Window) int { return a.Reset.Compare(b.Reset) })
	if got := rig.counter.Windows("101"); !reflect.DeepEqual(got, want) {
		t.Errorf("the published windows are %s, want %s", windowsText(got), windowsText(want))
	}
}

func TestArrivalOrderMovesNoCount(t *testing.T) {
	early, between, late := clockAt(t, "11:00:00"), clockAt(t, "11:00:02"), clockAt(t, "11:00:03")
	used := map[time.Time]int{early: 10, between: 201, late: 200}
	want := []Window{coreWindow(10, early), coreWindow(201, between), coreWindow(200, late)}
	for _, order := range [][]time.Time{{early, late, between}, {late, early, between}, {between, late, early}} {
		rig := newResetRig(t, clockAt(t, "10:00:00"))
		for _, reset := range order {
			rig.meter("10:00:00", reset, used[reset])
		}
		if got := rig.counter.Windows("101"); !reflect.DeepEqual(got, want) {
			t.Errorf("answers under %s, %s, %s: the windows are %s, want %s", order[0].Format(time.TimeOnly),
				order[1].Format(time.TimeOnly), order[2].Format(time.TimeOnly), windowsText(got), windowsText(want))
		}
	}
}

func TestAnAnswerWithoutAUsedCountKeepsNothing(t *testing.T) {
	rig := newResetRig(t, clockAt(t, "10:00:00"))
	rig.meter("10:00:00", clockAt(t, "11:00:00"), -1)
	if got := rig.counter.Windows("101"); len(got) != 0 {
		t.Errorf("after an answer with no used count the windows are %s, want none", windowsText(got))
	}
}

func TestAnAnswerUnderAPassedResetKeepsNothing(t *testing.T) {
	rig := newResetRig(t, clockAt(t, "11:00:05"))
	rig.meter("11:00:05", clockAt(t, "11:00:00"), 50)
	if len(rig.counter.resets) != 0 {
		t.Errorf("after an answer under a reset that has passed, the counter keeps %d resets, want none", len(rig.counter.resets))
	}
}

func TestAPassedResetOfAnIdleInstallationIsDropped(t *testing.T) {
	rig := newResetRig(t, clockAt(t, "10:00:00"))
	rig.counter.Register("ghs_second", "102")
	rig.meter("10:00:00", clockAt(t, "11:00:00"), 7)
	rig.now = clockAt(t, "11:00:01")
	rig.server.set(clockAt(t, "12:00:00"), 3)
	call(t, rig.client, rig.path, "Bearer ghs_second", "outbox")
	for key := range rig.counter.resets {
		if key.installation == "101" {
			t.Errorf("installation 101's reset 11:00:00 is still kept at 11:00:01, after it passed")
		}
	}
}

// GitHub names a reset by its own clock, so its answer can name a reset that has passed by this
// process's clock. The counter keeps no count of a passed reset, so the reading of such an answer
// carries the used count and limit GitHub named in that answer, under that reset, and no count of
// any other reset.
func TestAReadingUnderAPassedResetCarriesItsOwnAnswer(t *testing.T) {
	passed, later := clockAt(t, "11:00:00"), clockAt(t, "11:00:01")
	for _, row := range []struct {
		name, at    string
		established time.Time
		accepted    bool
		windows     []Window
	}{
		{"beside a live reset one second later", "11:00:00", later, true, []Window{coreWindow(6000, later)}},
		{"under the established reset after it passed", "11:00:03", passed, false, []Window{}},
		{"with no window before it", "11:00:03", time.Time{}, false, []Window{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newResetRig(t, clockAt(t, "10:30:00"))
			if !row.established.IsZero() {
				if _, _, err := rig.answer("10:30:00", row.established, 6000); err != nil {
					t.Fatal(err)
				}
			}
			_, read, err := rig.answer(row.at, passed, 50)
			t.Logf("at %s an answer of 50 of 15000 under 11:00:00 reads %d of %d under %s (conflict %v)",
				row.at, read.Used, read.Limit, read.Reset.Format(time.TimeOnly), err)
			if row.accepted && err != nil {
				t.Errorf("the answer is a conflict: %v", err)
			}
			if read.Used != 50 || read.Limit != 15000 || !read.Reset.Equal(passed) {
				t.Errorf("the reading says %d of %d under %s, want GitHub's own 50 of 15000 under 11:00:00",
					read.Used, read.Limit, read.Reset.Format(time.TimeOnly))
			}
			if got := rig.counter.Windows("101"); !reflect.DeepEqual(got, row.windows) {
				t.Errorf("the published windows are %s, want %s", windowsText(got), windowsText(row.windows))
			}
		})
	}
}

// An answer of no calls, used 0, is a count GitHub named as much as an answer of 50. When the
// counter holds no count of the reading's reset and the answer names that reset, the reading
// carries the answer's own 0 of 15000, not "no count" (0 of 0).
func TestAnIdleAnswerUnderTheReadingsResetCarriesItsOwnAnswer(t *testing.T) {
	reset := clockAt(t, "11:00:00")
	type step struct {
		at   string
		used int
	}
	for _, row := range []struct {
		name  string
		steps []step
	}{
		{"under a passed established reset", []step{{"10:30:00", 6000}, {"11:00:03", 0}}},
		{"after the clock steps back before a reset it saw pass", []step{{"11:00:03", 50}, {"10:59:00", 0}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newResetRig(t, clockAt(t, "10:30:00"))
			var read Bucket
			var err error
			for _, s := range row.steps {
				_, read, err = rig.answer(s.at, reset, s.used)
				t.Logf("at %s an answer of %d of 15000 under 11:00:00 reads %d of %d under %s (conflict %v)",
					s.at, s.used, read.Used, read.Limit, read.Reset.Format(time.TimeOnly), err)
			}
			if read.Used != 0 || read.Limit != 15000 || !read.Reset.Equal(reset) {
				t.Errorf("the reading says %d of %d under %s, want GitHub's own 0 of 15000 under 11:00:00",
					read.Used, read.Limit, read.Reset.Format(time.TimeOnly))
			}
		})
	}
}

func TestAReadingCarriesNoCountOfAnotherReset(t *testing.T) {
	rig := newResetRig(t, clockAt(t, "10:30:00"))
	established := clockAt(t, "11:00:01")
	if _, _, err := rig.answer("10:30:00", established, 6000); err != nil {
		t.Fatal(err)
	}
	passed := clockAt(t, "11:00:00")
	_, read, err := rig.answer("11:00:05", passed, 50)
	t.Logf("at 11:00:05 an answer of 50 under 11:00:00 reads %d of %d under %s (conflict %v)",
		read.Used, read.Limit, read.Reset.Format(time.TimeOnly), err)
	if err == nil || !read.Reset.Equal(passed) || read.Used != 50 || read.Limit != 15000 {
		t.Errorf("the reading says %d of %d under %s (conflict %v), want GitHub's own 50 of 15000 under 11:00:00 and a passed-reset error",
			read.Used, read.Limit, read.Reset.Format(time.TimeOnly), err)
	}
	if got := rig.counter.Windows("101"); len(got) != 0 {
		t.Errorf("the expired windows are %s, want none", windowsText(got))
	}
}

// A bucket that is no answer carries no count, under the reading's reset too: answerBucket marks a
// missing X-RateLimit-Used header with -1, and GitHub never names a limit of 0.
func TestABucketThatIsNoAnswerCarriesNoCount(t *testing.T) {
	reset := clockAt(t, "11:00:00")
	for _, row := range []struct {
		name   string
		at     string
		bucket Bucket
	}{
		{"with no used header", "10:30:00", Bucket{Used: -1, Limit: 15000, Reset: reset}},
		{"with a limit of 0", "11:00:03", Bucket{Used: 50, Limit: 0, Reset: reset}},
	} {
		t.Run(row.name, func(t *testing.T) {
			now := clockAt(t, row.at)
			counter := NewCounterWithClock(func() time.Time { return now })
			read, err := counter.Observe("101", Core, row.bucket)
			t.Logf("at %s a bucket of %d of %d under 11:00:00 reads %d of %d under %s (conflict %v)",
				row.at, row.bucket.Used, row.bucket.Limit, read.Used, read.Limit, read.Reset.Format(time.TimeOnly), err)
			if read.Used != 0 || read.Limit != 0 || !read.Reset.Equal(reset) {
				t.Errorf("the reading says %d of %d under %s, want no count (0 of 0) under 11:00:00",
					read.Used, read.Limit, read.Reset.Format(time.TimeOnly))
			}
		})
	}
}
