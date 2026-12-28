package testwait

import (
	"flag"
	"testing"
	"time"
)

type boundedTB struct {
	testing.TB
	deadline time.Time
}

func (b boundedTB) Deadline() (time.Time, bool) { return b.deadline, true }

func setTimeoutFlag(t *testing.T, timeout time.Duration) {
	t.Helper()
	own := timeoutFlag()
	t.Cleanup(func() { _ = flag.Set("test.timeout", own.String()) })
	if err := flag.Set("test.timeout", timeout.String()); err != nil {
		t.Fatal(err)
	}
}

func TestAWaitKeepsAQuarterOfTheTimeoutAndAtMostHalfAMinute(t *testing.T) {
	for _, tc := range []struct{ timeout, kept time.Duration }{
		{timeout: 20 * time.Second, kept: 5 * time.Second},
		{timeout: 55 * time.Second, kept: 13750 * time.Millisecond},
		{timeout: 2 * time.Minute, kept: 30 * time.Second},
		{timeout: 5 * time.Minute, kept: 30 * time.Second},
	} {
		t.Run(tc.timeout.String(), func(t *testing.T) {
			setTimeoutFlag(t, tc.timeout)
			bounded := boundedTB{TB: t, deadline: time.Now().Add(tc.timeout)}
			want := bounded.deadline.Add(-tc.kept)
			if end, _ := Context(bounded).Deadline(); !end.Equal(want) {
				t.Errorf("Context ends %s before the deadline, want %s", bounded.deadline.Sub(end), tc.kept)
			}
			if end, _ := giveUpAt(bounded); !end.Equal(want) {
				t.Errorf("Eventually and Until end %s before the deadline, want %s", bounded.deadline.Sub(end), tc.kept)
			}
		})
	}
}

func TestRemainingKeepsAQuarterOfTheTimeout(t *testing.T) {
	deadline, limited := t.Deadline()
	if !limited || time.Until(deadline) > DefaultSpan {
		t.Skip("the test binary's deadline does not end this wait: run it with a -timeout of a minute")
	}
	setTimeoutFlag(t, 20*time.Second)
	before := time.Now()
	left := Remaining(t)
	after := time.Now()
	if end := deadline.Add(-5 * time.Second); end.Before(before.Add(left)) || end.After(after.Add(left)) {
		t.Errorf("Remaining gave %s with %s left to the deadline, want 5 s less", left, deadline.Sub(before))
	}
}
