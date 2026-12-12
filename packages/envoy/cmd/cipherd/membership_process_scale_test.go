//go:build hotreadsprocess

package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
)

// The command owns one end, measured before process startup. Stopping waits for an
// already-running callback so neither a failed signal nor a later invocation can
// inherit an unobserved deadline event.
type membershipDeadlineEvidence struct {
	End          time.Time `json:"end"`
	FiredAt      time.Time `json:"fired_at"`
	SignalSent   bool      `json:"sigterm_delivered"`
	SignalFailed bool      `json:"sigterm_failed"`
}

type membershipCommandDeadline struct {
	timer    *time.Timer
	done     chan struct{}
	once     sync.Once
	evidence membershipDeadlineEvidence
}

func membershipArmDeadline(start time.Time, signal func() error) *membershipCommandDeadline {
	d := &membershipCommandDeadline{done: make(chan struct{}), evidence: membershipDeadlineEvidence{End: start.Add(1800 * time.Second)}}
	d.timer = time.AfterFunc(max(0, time.Until(d.evidence.End)), func() {
		defer close(d.done)
		d.evidence.FiredAt = time.Now()
		err := signal()
		d.evidence.SignalSent, d.evidence.SignalFailed = err == nil, err != nil
	})
	return d
}

func (d *membershipCommandDeadline) stop() membershipDeadlineEvidence {
	d.once.Do(func() {
		if d.timer.Stop() {
			close(d.done)
		}
	})
	<-d.done
	return d.evidence
}

type membershipScaleSnapshot struct {
	Progress membershipProgress `json:"progress"`
	Anchors  int64              `json:"anchor_rows"`
	Computed int64              `json:"computed_rows"`
}

func membershipScaleRead(t *testing.T, db *pgx.Conn) membershipScaleSnapshot {
	t.Helper()
	var s membershipScaleSnapshot
	var present bool
	if err := db.QueryRow(t.Context(), `select to_regclass('pending_membership_generations') is not null`).Scan(&present); err != nil {
		t.Fatal("read scale schema presence")
	}
	// A first invocation may create the generation. Absence is recorded, not
	// replaced with an invented marker or a pre-initialization migrate invocation.
	if !present {
		return s
	}
	s.Progress = membershipRead(t, db)
	if err := db.QueryRow(t.Context(), `select count(*),count(*) filter(where computed) from pending_memberships`).Scan(&s.Anchors, &s.Computed); err != nil {
		t.Fatal("read committed scale data")
	}
	return s
}

type membershipScaleAttempt struct {
	Attempt       membershipAttempt       `json:"attempt"`
	Before        membershipScaleSnapshot `json:"before"`
	After         membershipScaleSnapshot `json:"after"`
	Indexes       bool                    `json:"indexes_valid"`
	Lists         bool                    `json:"lists_equal"`
	ChecksSeconds float64                 `json:"checks_finished_seconds"`
}

func membershipScaleMonotone(before, after membershipScaleSnapshot) bool {
	b, a := before.Progress, after.Progress
	return a.Generation > 0 && (b.Generation == a.Generation || before == (membershipScaleSnapshot{})) &&
		a.Seeded >= b.Seeded && a.Backfilled >= b.Backfilled && a.Cursor >= b.Cursor &&
		(!b.SeedInstalled || a.SeedInstalled) && (!b.SeedComplete || a.SeedComplete) &&
		(!b.Tracking || a.Tracking) && (!b.Reconciled || a.Reconciled) && (!b.Ready || a.Ready) &&
		a.Anchors >= b.Anchors && a.Records >= b.Records &&
		after.Anchors >= before.Anchors && after.Computed >= before.Computed &&
		after.Computed <= after.Anchors && a.Uncomputed == after.Anchors-after.Computed
}

func membershipScaleMayResume(s membershipScaleAttempt) bool {
	a, d := s.Attempt, s.Attempt.Deadline
	if a.Exit != 1 || !a.ReadbackValid || !membershipReadbackValid(a) || a.Progress.Ready ||
		a.DurationSeconds < 1800 || a.DurationSeconds >= 1810 || d.End.IsZero() || d.FiredAt.Before(d.End) ||
		d.FiredAt.After(d.End.Add(time.Duration((a.DurationSeconds-1800)*float64(time.Second)))) || !d.SignalSent || d.SignalFailed ||
		a.Progress != s.After.Progress || !membershipScaleMonotone(s.Before, s.After) {
		return false
	}
	lines, _ := membershipReport(a)
	prefix := "migrate: pending membership "
	p := a.Progress
	if lines[1] != fmt.Sprintf("%sseed installed=%t rows=%d complete=%t", prefix, p.SeedInstalled, p.Seeded, p.SeedComplete) ||
		lines[2] != fmt.Sprintf("%stracking active=%t", prefix, p.Tracking) ||
		lines[3] != fmt.Sprintf("%sbackfill rows=%d uncomputed=%d", prefix, p.Backfilled, p.Uncomputed) && lines[3] != fmt.Sprintf("%sbackfill rows=%d uncomputed=unknown", prefix, p.Backfilled) ||
		lines[5] != prefix+"completion ready=false" {
		return false
	}
	// A timeout is not merely a nonzero command at the deadline. Require the
	// phase error's cancellation, not an unrelated SQL refusal or corruption.
	if !membershipPhaseFailure(a, a.Progress.Stage) {
		return false
	}
	native := strings.TrimPrefix(a.NativeErrors[0], "migrate: pending membership "+a.Progress.Stage+": ")
	native = strings.TrimPrefix(native, "set migration settings: ")
	if native != "context canceled" && native != "context deadline exceeded" && native != "timeout: context canceled" && native != "timeout: context deadline exceeded" {
		return false
	}
	b := s.Before.Progress
	return p.Seeded > b.Seeded && s.After.Anchors > s.Before.Anchors ||
		p.Backfilled > b.Backfilled && s.After.Computed > s.Before.Computed ||
		!b.SeedComplete && p.SeedComplete || !b.Tracking && p.Tracking
}

// Only this function invokes the callback: there is no retry loop or third call.
func membershipRunScale(read func() membershipScaleSnapshot, invoke func(int, membershipScaleSnapshot) membershipScaleAttempt) []membershipScaleAttempt {
	first := invoke(1, read())
	attempts := []membershipScaleAttempt{first}
	if membershipScaleMayResume(first) {
		before := read()
		// Refuse a changed generation or committed state before starting another
		// process, not merely when judging its result afterward.
		if before == first.After {
			attempts = append(attempts, invoke(2, before))
		}
	}
	return attempts
}

func membershipScaleComplete(attempts []membershipScaleAttempt) bool {
	if len(attempts) < 1 || len(attempts) > 2 {
		return false
	}
	if len(attempts) == 2 && (!membershipScaleMayResume(attempts[0]) || attempts[1].Before != attempts[0].After) {
		return false
	}
	last := attempts[len(attempts)-1]
	// membershipSucceeded holds the migrate command and its report to the original
	// 1800-second end. The driver's index and list checks run after the command
	// exits, so ChecksSeconds records their time and does not bound it.
	return membershipSucceeded(last.Attempt) && last.Attempt.Progress == last.After.Progress &&
		membershipScaleMonotone(last.Before, last.After) && last.Indexes && last.Lists
}

func membershipScaleCase() membershipScaleAttempt {
	before := membershipScaleSnapshot{Progress: membershipProgress{Generation: 2}}
	after := membershipScaleSnapshot{Progress: membershipProgress{Generation: 2, SeedInstalled: true, Seeded: 1000, Cursor: "1000", Uncomputed: 1000, Stage: "seed"}, Anchors: 1000}
	a := membershipControlReport(after.Progress, 1, 1801, "migrate: pending membership seed: context canceled\n", false)
	end := time.Unix(2000, 0)
	a.Deadline = membershipDeadlineEvidence{End: end, FiredAt: end, SignalSent: true}
	return membershipScaleAttempt{Attempt: a, Before: before, After: after, ChecksSeconds: 1802}
}

func TestMembershipScaleFiniteResumption(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*membershipScaleAttempt)
		want   int
	}{
		{"valid_deadline_progress", func(*membershipScaleAttempt) {}, 2},
		{"absent_schema", func(s *membershipScaleAttempt) { s.Before = membershipScaleSnapshot{} }, 2},
		{"pin_cancellation", func(s *membershipScaleAttempt) {
			s.Attempt.NativeErrors = []string{"migrate: pending membership seed: set migration settings: timeout: context canceled"}
		}, 2},
		{"early", func(s *membershipScaleAttempt) { s.Attempt.DurationSeconds = 1799 }, 1},
		{"unrelated_error", func(s *membershipScaleAttempt) {
			s.Attempt.NativeErrors = []string{"migrate: pending membership seed: permission denied"}
		}, 1},
		{"no_progress", func(s *membershipScaleAttempt) { s.Before = s.After }, 1},
		{"counter_without_data", func(s *membershipScaleAttempt) { s.After.Anchors = 0 }, 1},
		{"wrong_generation", func(s *membershipScaleAttempt) { s.Before.Progress.Generation = 1 }, 1},
		{"regression", func(s *membershipScaleAttempt) { s.Before.Progress.Backfilled = 1 }, 1},
		{"malformed", func(s *membershipScaleAttempt) { s.Attempt.Readback[1] = "malformed" }, 1},
		{"readback_mismatch", func(s *membershipScaleAttempt) { s.After.Progress.Seeded++ }, 1},
		{"report_counter_mismatch", func(s *membershipScaleAttempt) {
			s.Attempt.Readback[1] = "migrate: pending membership seed installed=true rows=2000 complete=false"
		}, 1},
		{"signal_failure", func(s *membershipScaleAttempt) { s.Attempt.Deadline.SignalFailed = true }, 1},
		{"signal_not_sent", func(s *membershipScaleAttempt) { s.Attempt.Deadline.SignalSent = false }, 1},
		{"timer_not_fired", func(s *membershipScaleAttempt) { s.Attempt.Deadline.FiredAt = time.Time{} }, 1},
		{"timer_after_exit", func(s *membershipScaleAttempt) {
			s.Attempt.Deadline.FiredAt = s.Attempt.Deadline.End.Add(2 * time.Second)
		}, 1},
		{"timer_early", func(s *membershipScaleAttempt) { s.Attempt.Deadline.FiredAt = s.Attempt.Deadline.End.Add(-time.Second) }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := membershipScaleCase()
			tc.change(&first)
			calls, reads := 0, 0
			attempts := membershipRunScale(func() membershipScaleSnapshot {
				reads++
				if reads == 1 {
					return first.Before
				}
				return first.After
			}, func(n int, _ membershipScaleSnapshot) membershipScaleAttempt {
				calls++
				if n != calls {
					t.Fatal("wrong attempt ordinal")
				}
				return first
			})
			if calls != tc.want || len(attempts) != tc.want || membershipScaleComplete(attempts) {
				t.Fatalf("calls=%d attempts=%d complete=%t", calls, len(attempts), membershipScaleComplete(attempts))
			}
		})
	}
	first := membershipScaleCase()
	p := first.After.Progress
	p.SeedComplete = true
	p.Tracking = true
	p.Backfilled = 1000
	p.Uncomputed = 0
	p.Reconciled = true
	p.Ready = true
	p.Anchors = 1000
	p.Records = 1000
	p.Stage = ""
	second := membershipScaleAttempt{Attempt: membershipControlReport(p, 0, 9, "", true), Before: first.After, After: membershipScaleSnapshot{Progress: p, Anchors: 1000, Computed: 1000}, Indexes: true, Lists: true, ChecksSeconds: 10}
	calls, reads := 0, 0
	read := func() membershipScaleSnapshot {
		reads++
		if reads == 1 {
			return first.Before
		}
		return first.After
	}
	attempts := membershipRunScale(read, func(n int, _ membershipScaleSnapshot) membershipScaleAttempt {
		calls++
		if n == 1 {
			return first
		}
		return second
	})
	if calls != 2 || !membershipScaleComplete(attempts) {
		t.Fatal("successful second invocation did not use its own duration and readback")
	}
	calls = 0
	once := membershipRunScale(func() membershipScaleSnapshot { return second.Before }, func(int, membershipScaleSnapshot) membershipScaleAttempt { calls++; return second })
	if calls != 1 || !membershipScaleComplete(once) {
		t.Fatal("successful first invocation was retried")
	}
	// A command that ends in time completes the scale even when the later index
	// and list checks finish after the 1800-second end.
	for _, timing := range []struct{ command, checks float64 }{{9, 1801}, {1800, 1900}} {
		slow := second
		slow.Attempt.DurationSeconds, slow.ChecksSeconds = timing.command, timing.checks
		if !membershipScaleComplete([]membershipScaleAttempt{first, slow}) || !membershipScaleComplete([]membershipScaleAttempt{slow}) {
			t.Fatalf("a %.0f s command failed the scale because its checks finished at %.0f s", timing.command, timing.checks)
		}
	}
	for _, change := range []func(*membershipScaleAttempt){
		// The command itself passes its end. Its checks finish after it, so only
		// the command bound refuses this attempt.
		func(s *membershipScaleAttempt) { s.Attempt.DurationSeconds, s.ChecksSeconds = 1801, 1802 },
		func(s *membershipScaleAttempt) { s.Attempt.Readback = nil },
		func(s *membershipScaleAttempt) { s.Indexes = false },
		func(s *membershipScaleAttempt) { s.Lists = false },
		func(s *membershipScaleAttempt) { s.Before.Progress.Generation++ },
	} {
		bad := second
		change(&bad)
		if membershipScaleComplete([]membershipScaleAttempt{first, bad}) {
			t.Fatal("second invocation borrowed first invocation evidence")
		}
	}
	for _, change := range []func(*membershipScaleSnapshot){
		func(p *membershipScaleSnapshot) { p.Progress.Generation++ },
		func(p *membershipScaleSnapshot) { p.Progress.Seeded-- },
		func(p *membershipScaleSnapshot) { p.Anchors-- },
	} {
		calls, reads = 0, 0
		attempts := membershipRunScale(func() membershipScaleSnapshot {
			reads++
			if reads == 1 {
				return first.Before
			}
			changed := first.After
			change(&changed)
			return changed
		}, func(int, membershipScaleSnapshot) membershipScaleAttempt { calls++; return first })
		if calls != 1 || len(attempts) != 1 {
			t.Fatal("changed committed state started another invocation")
		}
	}
}

func TestMembershipCommandDeadlineAttribution(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		time.Sleep(1200 * time.Second) // Process startup consumes the same command budget.
		calls := 0
		d := membershipArmDeadline(start, func() error { calls++; return nil })
		time.Sleep(599 * time.Second)
		synctest.Wait()
		if calls != 0 {
			t.Fatal("deadline fired before original end")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		e := d.stop()
		if calls != 1 || !e.SignalSent || e.SignalFailed || !e.FiredAt.Equal(start.Add(1800*time.Second)) {
			t.Fatalf("wrong original deadline: %+v calls=%d", e, calls)
		}
		d.stop() // Cleanup is idempotent, including after the callback finished.
		next := membershipArmDeadline(time.Now(), func() error { calls++; return os.ErrProcessDone })
		time.Sleep(1800 * time.Second)
		synctest.Wait()
		failed := next.stop()
		if calls != 2 || failed.SignalSent || !failed.SignalFailed {
			t.Fatal("failed signal qualified as delivered")
		}
		stopped := membershipArmDeadline(time.Now(), func() error { t.Error("stopped invocation signaled later work"); return nil })
		if got := stopped.stop(); !got.FiredAt.IsZero() || got.SignalSent {
			t.Fatal("early completion inherited deadline")
		}
		stopped.stop()
		time.Sleep(1800 * time.Second)
		synctest.Wait()
		overdue := membershipArmDeadline(time.Now().Add(-1801*time.Second), func() error { calls++; return nil })
		synctest.Wait()
		if got := overdue.stop(); !got.SignalSent || got.FiredAt.Before(got.End) {
			t.Fatal(fmt.Sprint("startup past end received a fresh budget: ", got))
		}
		entered, release := make(chan struct{}), make(chan struct{})
		running := membershipArmDeadline(time.Now(), func() error { close(entered); <-release; return nil })
		time.Sleep(1800 * time.Second)
		<-entered
		stoppedSignal := make(chan membershipDeadlineEvidence, 1)
		go func() { stoppedSignal <- running.stop() }()
		synctest.Wait()
		select {
		case <-stoppedSignal:
			t.Fatal("stop did not retain the in-flight signal result")
		default:
		}
		close(release)
		synctest.Wait()
		if result := <-stoppedSignal; !result.SignalSent {
			t.Fatal("delivered in-flight signal was lost")
		}
	})
}
