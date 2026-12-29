//go:build catchupload

package loadrun

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestFullLateJudge(t *testing.T) {
	at := func(n int) time.Time { return time.Unix(int64(n), 0) }
	for _, row := range []struct {
		name   string
		change func([]fullLateMade, []fullLateStretch, []fullLateEnd, []fullLateGet) ([]fullLateMade, []fullLateStretch, []fullLateEnd, []fullLateGet)
		want   string
	}{
		{"six behind with gets in the stretch", nil, "not judged"},
		{"the first consumer brought copies", func(m []fullLateMade, s []fullLateStretch, e []fullLateEnd, g []fullLateGet) ([]fullLateMade, []fullLateStretch, []fullLateEnd, []fullLateGet) {
			m[0].from = 50
			return m, s, e, g
		}, "not judged"},
		{"one consumer on n1", func(m []fullLateMade, s []fullLateStretch, e []fullLateEnd, g []fullLateGet) ([]fullLateMade, []fullLateStretch, []fullLateEnd, []fullLateGet) {
			m[2].server = "n1"
			return m, s, e, g
		}, "missed"},
		{"one consumer without a look", func(m []fullLateMade, s []fullLateStretch, e []fullLateEnd, g []fullLateGet) ([]fullLateMade, []fullLateStretch, []fullLateEnd, []fullLateGet) {
			m[2].last = 0
			return m, s, e, g
		}, "missed"},
		{"one consumer already had the missing copy", func(m []fullLateMade, s []fullLateStretch, e []fullLateEnd, g []fullLateGet) ([]fullLateMade, []fullLateStretch, []fullLateEnd, []fullLateGet) {
			m[2].last = 100
			return m, s, e, g
		}, "missed"},
		{"a get outside the excused stretch", func(m []fullLateMade, s []fullLateStretch, e []fullLateEnd, g []fullLateGet) ([]fullLateMade, []fullLateStretch, []fullLateEnd, []fullLateGet) {
			return m, s, e, append(g, fullLateGet{at(9), 201})
		}, "missed"},
		{"one excused stretch and one unexcused", func(m []fullLateMade, s []fullLateStretch, e []fullLateEnd, g []fullLateGet) ([]fullLateMade, []fullLateStretch, []fullLateEnd, []fullLateGet) {
			m = append(m, fullLateMade{fullLateConsumer{at(9), at(9), 300}, "n1", 0})
			s = append(s, fullLateStretch{at(9), at(11), 300, 400, 0})
			e = append(e, fullLateEnd{at(10), 299, 400})
			return m, s, e, g
		}, "missed"},
		{"a hole before an accepted tail", func(m []fullLateMade, s []fullLateStretch, e []fullLateEnd, g []fullLateGet) ([]fullLateMade, []fullLateStretch, []fullLateEnd, []fullLateGet) {
			s[0].from, s[0].copies = 90, 9
			return m, s, e, g
		}, "missed"},
		{"no missing copy and one known behind consumer", func(m []fullLateMade, _ []fullLateStretch, _ []fullLateEnd, _ []fullLateGet) ([]fullLateMade, []fullLateStretch, []fullLateEnd, []fullLateGet) {
			return m, nil, nil, nil
		}, "held"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var made []fullLateMade
			for i := range 6 {
				made = append(made, fullLateMade{fullLateConsumer{at(i + 1), at(i + 1), 100}, "n2", 99})
			}
			stretches := []fullLateStretch{{at(6), at(8), 100, 200, 0}}
			ends := []fullLateEnd{{at(7), 99, 200}}
			gets := []fullLateGet{{at(8), 100}, {at(9), 200}}
			if row.change != nil {
				made, stretches, ends, gets = row.change(made, stretches, ends, gets)
			}
			got := fullJudgeLate(made, stretches, ends, gets)
			if got.verdict() != row.want {
				t.Fatalf("%+v gives %s, want %s", got, got.verdict(), row.want)
			}
		})
	}
}

func TestFullLateNoProof(t *testing.T) {
	at := time.Unix(1, 0)
	for _, last := range []uint64{0, 100} {
		got := fullJudgeLate([]fullLateMade{{fullLateConsumer{at, at, 100}, "n2", last}}, nil, nil, nil)
		if got.behind != 0 || got.excused != 0 || got.verdict() != "not judged" {
			t.Errorf("n2 at %d: %+v", last, got)
		}
	}
}

func TestFullLateGetTime(t *testing.T) {
	at := func(n int) time.Time { return time.Unix(int64(n), 0) }
	var made []fullLateMade
	for i := range 6 {
		made = append(made, fullLateMade{fullLateConsumer{at(i + 1), at(i + 1), 100}, "n2", 99})
	}
	got := fullJudgeLate(made, []fullLateStretch{{at(6), at(8), 100, 200, 0}}, []fullLateEnd{{at(7), 99, 200}}, []fullLateGet{{at(5), 150}})
	if got.gets != 1 || got.verdict() != "missed" {
		t.Errorf("a get before the stretch is excused: %+v", got)
	}
}

func TestFullLateTailRecord(t *testing.T) {
	at := time.Unix(10, 0)
	for _, ends := range [][]fullLateEnd{nil, {{at, 99, 200}, {at, 99, 200}}} {
		made := make([]fullLateMade, 6)
		for i := range made {
			made[i] = fullLateMade{fullLateConsumer{at, at, 100}, "n2", 99}
		}
		got := fullJudgeLate(made, []fullLateStretch{{at, at, 100, 200, 0}}, ends, nil)
		if got.without != 101 || got.excused != 0 {
			t.Errorf("without exactly one accepted tail: %+v", got)
		}
	}
}

func TestFullLateShortening(t *testing.T) {
	if got := fullLateRemainder([]float64{12_000, 10_000, 11_000}, 100_000, 868_000); got != 320_000 {
		t.Errorf("remaining copies %d, want 320000", got)
	}
	if got := fullLateRemainder([]float64{12_000, 10_000, 11_000}, 50_000, 250_000); got != 250_000 {
		t.Errorf("remaining copies %d, want the full 250000", got)
	}
	if got := fullLateRemainder([]float64{12_000, 10_000, 11_000}, 50_000, 868_000); got != 270_000 {
		t.Errorf("remaining copies %d, want 270000 at the configured near border", got)
	}
	var state fullLateState
	for i := range 3 {
		if !state.repeat(fullLateVerdict{behind: 1, excused: 1}, 10_000+float64(i)) {
			t.Fatal("an excused pass was not repeated")
		}
	}
	if !state.short || !slices.Equal(state.speeds, []float64{10_000, 10_001, 10_002}) {
		t.Errorf("shortening state %+v", state)
	}
	for i := range 3 {
		if got := state.repeat(fullLateVerdict{}, 0); got != (i < 2) {
			t.Errorf("no known behind pass %d repeats %t", i+1, got)
		}
	}
	if state.excused != 3 {
		t.Fatalf("unexposed passes reset excused count: %+v", state)
	}
	for i := range 3 {
		if got := state.repeat(fullLateVerdict{behind: 1, excused: 1}, 20_000); got != (i < 2) {
			t.Errorf("shortened excused pass %d repeats %t", i+1, got)
		}
	}
	if !slices.Equal(state.speeds, []float64{10_000, 10_001, 10_002}) {
		t.Errorf("shortened passes changed original speeds: %v", state.speeds)
	}
}

func TestFullLateAcceptedEnd(t *testing.T) {
	rows := newFullRows(t.TempDir(), "rules")
	defer rows.close()
	consumer := fullConsumer{rows: rows, bounds: func(context.Context) (uint64, uint64, error) { return 1, 300, nil }}
	for attempt := range 6 {
		through, err := consumer.ends(t.Context(), 99, 200)
		if attempt < 5 && (err == nil || through != 99) || attempt == 5 && (err != nil || through != 200) {
			t.Fatalf("attempt %d: through %d, error %v", attempt+1, through, err)
		}
	}
	rows.flush()
	count := 0
	if err := fullEachRow(rows.dir, "accepted-ends", func(_ string, row fullCells) {
		count++
		if row.time("at").IsZero() || row.number("through") != 99 || row.number("until") != 200 {
			t.Errorf("accepted end %v", row)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("accepted ends %d, want 1", count)
	}
}

func TestFullLateBounds(t *testing.T) {
	for _, row := range []struct {
		name    string
		verdict fullLateVerdict
		judged  bool
	}{
		{"excused", fullLateVerdict{behind: 1, excused: 1}, false},
		{"unexposed", fullLateVerdict{}, false},
		{"missed", fullLateVerdict{behind: 1, excused: 1, without: 1}, true},
		{"held", fullLateVerdict{behind: 1}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := fullRulesRun(t)
			r.lateJudge.verdict = row.verdict
			r.recordLate("3", "late", "missing numbers", 1, "numbers")
			if len(r.checks) != 1 || r.checks[0].Judged != row.judged {
				t.Fatalf("late bound %+v, want judged %t", r.checks, row.judged)
			}
			r.atMost("3", "lost copy", 1, 0, "copies")
			want := 1
			if row.judged {
				want++
			}
			if len(r.failed("3")) != want {
				t.Errorf("loss or late bound waived: %+v", r.checks)
			}
		})
	}
}

func TestFullLateCatchup(t *testing.T) {
	at := func(n int) time.Time { return time.Unix(int64(n), 0) }
	looks := []fullLateLook{
		{at: at(0)},
		{at: at(1), server: 100, mailbox: 1_000},
		{at: at(4), server: 100, mailbox: 1_000},
		{at: at(11), server: 900, mailbox: 1_000},
		{at: at(12), server: 1_000, mailbox: 1_000},
	}
	measured, speed, caught := fullLateCatchup(looks, 100)
	if measured != 10*time.Second || speed != 80 || !caught {
		t.Errorf("catchup %s at %g/s, caught %t; want 10s, 80/s, true", measured, speed, caught)
	}
	measured, speed, caught = fullLateCatchup(looks[:3], 100)
	if measured >= 0 || speed != 0 || caught {
		t.Errorf("never caught up: %s at %g/s, caught %t", measured, speed, caught)
	}
	measured, speed, caught = fullLateCatchup(looks[3:], 100)
	if measured != 0 || speed != 0 || !caught {
		t.Errorf("already caught up: %s at %g/s, caught %t", measured, speed, caught)
	}
}

func TestFullLateWait(t *testing.T) {
	t.Run("transient errors", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			began, calls := time.Now(), 0
			err := fullLateWait(t.Context(), func(context.Context) (bool, error) {
				calls++
				switch calls {
				case 1:
					return false, errors.New("bounds unavailable")
				case 2:
					return false, errors.New("n2 unavailable")
				default:
					return true, nil
				}
			})
			if err != nil || calls != 3 || time.Since(began) != 800*time.Millisecond {
				t.Fatalf("calls %d after %s: %v", calls, time.Since(began), err)
			}
		})
	})
	t.Run("five minute deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			began := time.Now()
			err := fullLateWait(t.Context(), func(context.Context) (bool, error) {
				return false, errors.New("last monitor error")
			})
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "last monitor error") || time.Since(began) != 5*time.Minute {
				t.Fatalf("after %s: %v", time.Since(began), err)
			}
		})
	})
}
