package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// `--slowdown` is R3's factor f: a segment with 42 more issues in flight than the record takes f
// times its time, so f is a finite number above 0. A value that is no such factor is refused
// with the flag's name, as a seed range the run cannot make is: zero and a negative number are
// not run as 1 in silence, and NaN or an infinity does not reach the run's arithmetic.
func TestLegionSimRunRefusesASlowdownThatIsNoFactor(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	for _, value := range []string{"0", "-1", "NaN", "+Inf"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			out, code := runLegionSimFailing(t, binary, "run",
				"--window", filepath.Join("testdata", "window.json"), "--slowdown", value)
			if code != 2 || !strings.Contains(out, "--slowdown") {
				t.Errorf("`legion-sim run --slowdown %s` exited %d saying\n%s\nwant 2 and a refusal naming --slowdown",
					value, code, out[:min(len(out), 400)])
			}
		})
	}
}
