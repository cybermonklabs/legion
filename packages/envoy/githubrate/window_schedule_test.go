package githubrate

import (
	"net/http"
	"testing"
	"time"
)

// A single idle answer near the start of the hour must not move its last-minute reading, and the
// next hour's answer read in the real hour's last minute is a window of its own beside the real
// one, not an error.
func TestIdleAnswerDoesNotMoveLastMinuteReading(t *testing.T) {
	for _, anomaly := range []bool{false, true} {
		t.Run(map[bool]string{false: "control", true: "one anomaly at +2m"}[anomaly], func(t *testing.T) {
			real := time.Date(2026, 11, 30, 15, 35, 25, 0, time.UTC)
			start := real.Add(-time.Hour)
			server, path := newWindowServer(t)
			counter := NewCounter()
			now := start.Add(10 * time.Second)
			counter.now = func() time.Time { return now }
			counter.Register("ghs_first", "101")
			client := &http.Client{Transport: counter.Transport("", nil)}
			server.set(real, 10)
			call(t, client, path, "Bearer ghs_first", "api")
			if anomaly {
				now = start.Add(2 * time.Minute)
				server.set(now.Add(time.Hour-time.Second), 0)
				call(t, client, path, "Bearer ghs_first", "anomaly")
			}
			now = start.Add(50 * time.Minute)
			held, err := counter.Observe("101", Core, Bucket{Used: 9000, Limit: 15000, Reset: real})
			t.Logf("15:25:25 reading: reset %s, err %v", held.Reset.Format(time.TimeOnly), err)
			if err != nil || !held.Reset.Equal(real) {
				t.Errorf("the reading's reset = %s (err %v), want the real %s", held.Reset.Format(time.TimeOnly), err, real.Format(time.TimeOnly))
			}
			// The next hour's answer at the real hour's last-minute reading opens a window of its own.
			now = held.Reset.Add(-BeforeReset)
			next := real.Add(time.Hour)
			held, err = counter.Observe("101", Core, Bucket{Used: 3, Limit: 15000, Reset: next})
			if err != nil || !held.Reset.Equal(next) || held.Used != 3 {
				t.Fatalf("the next hour's answer in the real hour's last minute: %+v, %v; want its own window, used 3, and no error", held, err)
			}
			windows := snapshotWindows(counter, "101", Core)
			if len(windows) != 2 || !windows[0].Reset.Equal(real) || windows[0].Used != 9000 || !windows[1].Reset.Equal(next) {
				t.Fatalf("windows = %+v, want the real hour's (used 9000) and the next hour's", windows)
			}
		})
	}
}

// A window's reset may drift up to ResetDrift from its first reset and stay that window; an answer
// past that opens one second window, whose own first reset bounds the answers it takes in turn, and
// no answer is an error. Once the first window has reset, the next hour's answer is a window of its
// own.
func TestAWindowsResetDriftIsBoundedByItsFirstReset(t *testing.T) {
	for _, resource := range []string{Core, GraphQL} {
		t.Run(resource, func(t *testing.T) {
			first := time.Date(2026, 11, 30, 15, 35, 25, 0, time.UTC)
			now := first.Add(-20 * time.Minute)
			counter := NewCounter()
			counter.now = func() time.Time { return now }
			if _, err := counter.Observe("101", resource, Bucket{Used: 1, Limit: 15000, Reset: first}); err != nil {
				t.Fatal(err)
			}
			for minutes := 1; minutes <= 10; minutes++ {
				answer := Bucket{Used: minutes + 1, Limit: 15000, Reset: first.Add(time.Duration(minutes) * time.Minute)}
				held, err := counter.Observe("101", resource, answer)
				if err != nil || !held.Reset.Equal(answer.Reset) {
					t.Fatalf("drift of +%dm: %+v, %v; want the answer's own reset and no error", minutes, held, err)
				}
			}
			windows := snapshotWindows(counter, "101", resource)
			if len(windows) != 2 || !windows[0].Reset.Equal(first.Add(5*time.Minute)) || windows[0].Used != 6 ||
				!windows[1].Reset.Equal(first.Add(10*time.Minute)) || windows[1].Used != 11 {
				t.Fatalf("windows = %+v, want the first to +5m (used 6) and one opened at +6m to +10m (used 11)", windows)
			}
			accepted, err := counter.Observe("101", resource, Bucket{Used: 2, Limit: 15000, Reset: first})
			if err != nil || !accepted.Reset.Equal(first) || accepted.Used != 6 {
				t.Fatalf("the accepted real reset must schedule its own last minute: %+v, %v", accepted, err)
			}
			now = first.Add(5*time.Minute + time.Second)
			next := first.Add(time.Hour)
			held, err := counter.Observe("101", resource, Bucket{Used: 1, Limit: 15000, Reset: next})
			if err != nil || !held.Reset.Equal(next) || held.Used != 1 {
				t.Fatalf("the bounded expiry must allow a real next window: %+v, %v", held, err)
			}
		})
	}
}
