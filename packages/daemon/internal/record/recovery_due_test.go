package record

import (
	"testing"
	"time"
)

func TestRecoveryDecisionsUseTheRecordedOutcomeAndTurnBound(t *testing.T) {
	t.Parallel()
	ended := time.Unix(20, 0)
	const bound = 10 * time.Minute
	next, later := ended.Add(time.Second), ended.Add(bound)
	for _, test := range []struct {
		name string
		mark RecoveryMark
		found bool
		at time.Time
		want RecoveryDue
		step int
	}{
		{"first stall", RecoveryMark{}, false, ended, DueStep, 1},
		{"acting cannot advance", RecoveryMark{Step: 1, Outcome: RecoveryActing}, true, later, DueNothing, 0},
		{"compaction just ended", RecoveryMark{Step: 1, Outcome: RecoveryRan, EndedAt: ended}, true, next, DueNothing, 0},
		{"same stall at bound", RecoveryMark{Step: 1, Outcome: RecoveryRan, EndedAt: ended}, true, later, DueStep, 2},
		{"after fresh session", RecoveryMark{Step: 2, Outcome: RecoveryRan, EndedAt: ended}, true, later, DueNotice, 0},
		{"fresh session refused", RecoveryMark{Step: 2, Outcome: RecoveryRefused, EndedAt: ended}, true, ended, DueNotice, 0},
		{"once spent", RecoveryMark{Step: 2, Outcome: RecoverySpent, EndedAt: ended}, true, later, DueAsToday, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, step := StallDue(RecoveryTookNothing, test.mark, test.found, test.at, bound)
			if got != test.want || step != test.step {
				t.Fatalf("stall decision = (%v, %d), want (%v, %d)", got, step, test.want, test.step)
			}
		})
	}
	for _, test := range []struct {
		name string
		mark RecoveryMark
		found bool
		run int
		errorAt, cleanAt time.Time
		want RecoveryDue
		step int
	}{
		{"an incomplete run", RecoveryMark{}, false, 5, ended, time.Time{}, DueNothing, 0},
		{"first six", RecoveryMark{}, false, 6, ended, time.Time{}, DueStep, 1},
		{"an older error", RecoveryMark{Step: 1, Outcome: RecoveryRan, EndedAt: ended}, true, 7, ended, time.Time{}, DueNothing, 0},
		{"the very next error", RecoveryMark{Step: 1, Outcome: RecoveryRan, EndedAt: ended}, true, 7, next, time.Time{}, DueStep, 2},
		{"new run below six", RecoveryMark{Step: 1, Outcome: RecoveryRan, EndedAt: ended}, true, 1, later, next, DueNothing, 0},
		{"new run after a clean turn", RecoveryMark{Step: 1, Outcome: RecoveryRan, EndedAt: ended}, true, 6, later, next, DueStep, 2},
		{"six after a fresh session", RecoveryMark{Step: 2, Outcome: RecoveryRan, EndedAt: ended}, true, 6, later, time.Time{}, DueNotice, 0},
		{"refused with no clean turn", RecoveryMark{Step: 2, Outcome: RecoveryRefused, EndedAt: ended}, true, 7, later, time.Time{}, DueNotice, 0},
		{"refused then a clean turn", RecoveryMark{Step: 2, Outcome: RecoveryRefused, EndedAt: ended}, true, 6, later, next, DueAsToday, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, step := ProviderErrorDue(test.mark, test.found, test.run, test.errorAt, test.cleanAt)
			if got != test.want || step != test.step {
				t.Fatalf("provider decision = (%v, %d), want (%v, %d)", got, step, test.want, test.step)
			}
		})
	}
	mark := RecoveryMark{Step: 1, Outcome: RecoveryActing, FailedLaunch: 5}
	if got := FailedWorkerDue(RecoveryMark{}, false, 5); got != DueStep {
		t.Fatalf("first worker failure = %v, want a step", got)
	}
	if got := FailedWorkerDue(mark, true, 5); got != DueNothing {
		t.Fatalf("duplicate failure = %v, want no second step", got)
	}
	if got := FailedWorkerDue(mark, true, 6); got != DueAsToday {
		t.Fatalf("new launch failure = %v, want the existing workflow decision", got)
	}
}
