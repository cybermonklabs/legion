package bzltestutil

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

// Review probe for PR #13379: same step harness as TestCaseClockLessSlotWaits.
func TestReviewAdversarialSlotWaits(t *testing.T) {
	type step struct {
		ms    int
		frame string
	}
	for _, tc := range []struct {
		name string
		own  float64 // framed own work in the scenario, seconds
		steps []step
	}{
		{"R1 slot wait in parallel subtest, child queued 70 s for -test.parallel", 1, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{0, "=== WAIT  TestOne/a"}, {100000, "=== WAKE  TestOne/a"}, {100000, "=== RUN   TestOne/a/b"}, {100000, "=== PAUSE TestOne/a/b"},
			{170000, "=== CONT  TestOne/a/b"}, {171000, "--- PASS: TestOne/a/b (1.00s)"}, {171000, "--- PASS: TestOne/a (100.00s)"}, {171000, "--- PASS: TestOne (0.00s)"}}},
		{"R1c control: R1 without the slot wait", 1, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{0, "=== RUN   TestOne/a/b"}, {0, "=== PAUSE TestOne/a/b"},
			{70000, "=== CONT  TestOne/a/b"}, {71000, "--- PASS: TestOne/a/b (1.00s)"}, {71000, "--- PASS: TestOne/a (0.00s)"}, {71000, "--- PASS: TestOne (0.00s)"}}},
		{"R1b slot wait in parallel subtest, child queued 30 s", 1, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{0, "=== WAIT  TestOne/a"}, {100000, "=== WAKE  TestOne/a"}, {100000, "=== RUN   TestOne/a/b"}, {100000, "=== PAUSE TestOne/a/b"},
			{130000, "=== CONT  TestOne/a/b"}, {131000, "--- PASS: TestOne/a/b (1.00s)"}, {131000, "--- PASS: TestOne/a (100.00s)"}, {131000, "--- PASS: TestOne (0.00s)"}}},
		{"R2 slot wait, child queued 30 s, parent cleanup 50 s", 51, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{0, "=== WAIT  TestOne/a"}, {100000, "=== WAKE  TestOne/a"}, {100000, "=== RUN   TestOne/a/b"}, {100000, "=== PAUSE TestOne/a/b"},
			{130000, "=== CONT  TestOne/a/b"}, {131000, "--- PASS: TestOne/a/b (1.00s)"}, {181000, "--- PASS: TestOne/a (150.00s)"}, {181000, "--- PASS: TestOne (0.00s)"}}},
		{"R2n slot wait, child runs at once, parent cleanup 50 s", 51, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{0, "=== WAIT  TestOne/a"}, {100000, "=== WAKE  TestOne/a"}, {100000, "=== RUN   TestOne/a/b"}, {100000, "=== PAUSE TestOne/a/b"},
			{100000, "=== CONT  TestOne/a/b"}, {101000, "--- PASS: TestOne/a/b (1.00s)"}, {151000, "--- PASS: TestOne/a (150.00s)"}, {151000, "--- PASS: TestOne (0.00s)"}}},
		{"R3 sibling named a/b run on the root's t from inside a (a works 100 s after CONT)", 100, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== RUN   TestOne/a/b"}, {0, "=== PAUSE TestOne/a/b"},
			{0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"}, {0, "=== CONT  TestOne/a/b"}, {0, "=== WAIT  TestOne/a/b"},
			{100000, "--- PASS: TestOne/a (100.00s)"}, {100000, "=== WAKE  TestOne/a/b"}, {100000, "--- PASS: TestOne/a/b (100.00s)"}, {100000, "--- PASS: TestOne (0.00s)"}}},
		{"R3r R3 with a/b continuing first", 100, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== RUN   TestOne/a/b"}, {0, "=== PAUSE TestOne/a/b"},
			{0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a/b"}, {0, "=== WAIT  TestOne/a/b"}, {0, "=== CONT  TestOne/a"},
			{100000, "--- PASS: TestOne/a (100.00s)"}, {100000, "=== WAKE  TestOne/a/b"}, {100000, "--- PASS: TestOne/a/b (100.00s)"}, {100000, "--- PASS: TestOne (0.00s)"}}},
		{"R3c control: R3 names without the slash collision (b instead of a/b)", 100, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== RUN   TestOne/b"}, {0, "=== PAUSE TestOne/b"},
			{0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"}, {0, "=== CONT  TestOne/b"}, {0, "=== WAIT  TestOne/b"},
			{100000, "--- PASS: TestOne/a (100.00s)"}, {100000, "=== WAKE  TestOne/b"}, {100000, "--- PASS: TestOne/b (100.00s)"}, {100000, "--- PASS: TestOne (0.00s)"}}},
		{"R4 ForSlot in the root's t.Cleanup after a parallel child", 11, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{1000, "--- PASS: TestOne/a (1.00s)"}, {1000, "=== WAIT  TestOne"}, {101000, "=== WAKE  TestOne"}, {111000, "--- PASS: TestOne (110.00s)"}}},
		{"R5 ForSlot on the root's t from a goroutine while a parallel child works", 100, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{0, "=== WAIT  TestOne"}, {100000, "--- PASS: TestOne/a (100.00s)"}, {100000, "=== WAKE  TestOne"}, {100000, "--- PASS: TestOne (0.00s)"}}},
		{"R6 parent cleanup 50 s after a waiting parallel child", 50, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/x"}, {0, "=== PAUSE TestOne/x"}, {0, "=== CONT  TestOne/x"},
			{0, "=== RUN   TestOne/x/c"}, {0, "=== PAUSE TestOne/x/c"}, {0, "=== CONT  TestOne/x/c"}, {0, "=== WAIT  TestOne/x/c"},
			{100000, "=== WAKE  TestOne/x/c"}, {100000, "--- PASS: TestOne/x/c (100.00s)"}, {150000, "--- PASS: TestOne/x (50.00s)"}, {150000, "--- PASS: TestOne (0.00s)"}}},
		{"R7 serial wrapper of a waiting parallel child (documented overcount)", 0, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/s"}, {0, "=== RUN   TestOne/s/p"}, {0, "=== PAUSE TestOne/s/p"},
			{0, "=== CONT  TestOne/s/p"}, {0, "=== WAIT  TestOne/s/p"}, {100000, "=== WAKE  TestOne/s/p"}, {100000, "--- PASS: TestOne/s/p (100.00s)"},
			{100000, "--- PASS: TestOne/s (100.00s)"}, {100000, "--- PASS: TestOne (100.00s)"}}},
		{"R8 two overlapping sibling waits, a third sibling works 10 s", 10, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== RUN   TestOne/b"}, {0, "=== PAUSE TestOne/b"},
			{0, "=== RUN   TestOne/c"}, {0, "=== PAUSE TestOne/c"}, {0, "=== CONT  TestOne/a"}, {0, "=== CONT  TestOne/b"}, {0, "=== CONT  TestOne/c"},
			{0, "=== WAIT  TestOne/a"}, {0, "=== WAIT  TestOne/b"}, {10000, "--- PASS: TestOne/c (10.00s)"},
			{50000, "=== WAKE  TestOne/a"}, {50000, "--- PASS: TestOne/a (50.00s)"}, {100000, "=== WAKE  TestOne/b"}, {100000, "--- PASS: TestOne/b (100.00s)"},
			{100000, "--- PASS: TestOne (0.00s)"}}},
		{"R9 two waits of one test with work between and after", 20, []step{
			{0, "=== RUN   TestOne"}, {0, "=== WAIT  TestOne"}, {50000, "=== WAKE  TestOne"}, {60000, "=== WAIT  TestOne"},
			{100000, "=== WAKE  TestOne"}, {110000, "--- PASS: TestOne (110.00s)"}}},
		{"R10 parallel subtest waits, then its parallel child waits too", 1, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{0, "=== WAIT  TestOne/a"}, {100000, "=== WAKE  TestOne/a"}, {100000, "=== RUN   TestOne/a/b"}, {100000, "=== PAUSE TestOne/a/b"},
			{100000, "=== CONT  TestOne/a/b"}, {100000, "=== WAIT  TestOne/a/b"}, {200000, "=== WAKE  TestOne/a/b"},
			{201000, "--- PASS: TestOne/a/b (101.00s)"}, {201000, "--- PASS: TestOne/a (100.00s)"}, {201000, "--- PASS: TestOne (0.00s)"}}},
		{"R11 root body works 30 s, then its parallel child waits", 30, []step{
			{0, "=== RUN   TestOne"}, {30000, "=== RUN   TestOne/a"}, {30000, "=== PAUSE TestOne/a"}, {30000, "=== CONT  TestOne/a"},
			{30000, "=== WAIT  TestOne/a"}, {130000, "=== WAKE  TestOne/a"}, {130000, "--- PASS: TestOne/a (100.00s)"}, {130000, "--- PASS: TestOne (30.00s)"}}},
		{"R12 two waiting parallel subtests, each with a child queued 70 s", 1, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== RUN   TestOne/b"}, {0, "=== PAUSE TestOne/b"},
			{0, "=== CONT  TestOne/a"}, {0, "=== CONT  TestOne/b"}, {0, "=== WAIT  TestOne/a"}, {0, "=== WAIT  TestOne/b"},
			{100000, "=== WAKE  TestOne/a"}, {100000, "=== WAKE  TestOne/b"},
			{100000, "=== RUN   TestOne/a/x"}, {100000, "=== PAUSE TestOne/a/x"}, {100000, "=== RUN   TestOne/b/x"}, {100000, "=== PAUSE TestOne/b/x"},
			{170000, "=== CONT  TestOne/a/x"}, {170000, "=== CONT  TestOne/b/x"}, {171000, "--- PASS: TestOne/a/x (1.00s)"}, {171000, "--- PASS: TestOne/b/x (1.00s)"},
			{171000, "--- PASS: TestOne/a (100.00s)"}, {171000, "--- PASS: TestOne/b (100.00s)"}, {171000, "--- PASS: TestOne (0.00s)"}}},
		{"R13 root missing duration, child waits", 0, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{0, "=== WAIT  TestOne/a"}, {100000, "=== WAKE  TestOne/a"}, {100000, "--- PASS: TestOne/a (100.00s)"}, {100000, "--- PASS: TestOne"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var records bytes.Buffer
			c := NewConverter(io.Discard, "test", Timestamp)
			c.caseCap = newCaseCap(&records, true)
			start := time.Now()
			now := start
			c.caseCap.now = func() time.Time { return now }
			for _, s := range tc.steps {
				now = start.Add(time.Duration(s.ms) * time.Millisecond)
				io.WriteString(c, "\x16"+s.frame+"\n")
			}
			io.WriteString(c, "\x16PASS\n")
			c.Close()
			if err := c.caseCap.finish(true); err != nil {
				t.Logf("RESULT %-75s fault: %v", tc.name, err)
				return
			}
			line, _, _ := strings.Cut(records.String(), "\n")
			var row struct{ Seconds, Wait float64 }
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatal(err)
			}
			charged := row.Seconds - row.Wait
			verdict := "ok"
			switch {
			case charged+1e-9 < tc.own:
				verdict = "UNDER"
			case charged > tc.own+0.2:
				verdict = "OVER"
			}
			t.Logf("RESULT %-75s %s charged=%.2f own=%.0f %s", tc.name, line, charged, tc.own, verdict)
		})
	}
}
