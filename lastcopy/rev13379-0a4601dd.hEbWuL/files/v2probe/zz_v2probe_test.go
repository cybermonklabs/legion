package bzltestutil

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

func TestReviewV2Probe(t *testing.T) {
	type step struct {
		ms    int
		frame string
	}
	for _, tc := range []struct {
		name string
		own  float64
		steps []step
	}{
		{"G1 goroutine ForSlot on a's t while a's parallel child works (a worked 31 s first)", 61, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{31000, "=== RUN   TestOne/a/b"}, {31000, "=== PAUSE TestOne/a/b"}, {31000, "=== CONT  TestOne/a/b"}, {31000, "=== WAIT  TestOne/a"},
			{61000, "=== WAKE  TestOne/a"}, {61000, "--- PASS: TestOne/a/b (30.00s)"}, {61000, "--- PASS: TestOne/a (31.00s)"}, {61000, "--- PASS: TestOne (0.00s)"}}},
		{"G1c control: G1 without the goroutine wait", 61, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{31000, "=== RUN   TestOne/a/b"}, {31000, "=== PAUSE TestOne/a/b"}, {31000, "=== CONT  TestOne/a/b"},
			{61000, "--- PASS: TestOne/a/b (30.00s)"}, {61000, "--- PASS: TestOne/a (31.00s)"}, {61000, "--- PASS: TestOne (0.00s)"}}},
		{"G2 goroutine ForSlot on a's t while its child works, child queued first", 61, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{31000, "=== RUN   TestOne/a/b"}, {31000, "=== PAUSE TestOne/a/b"}, {31000, "=== WAIT  TestOne/a"}, {40000, "=== CONT  TestOne/a/b"},
			{70000, "=== WAKE  TestOne/a"}, {70000, "--- PASS: TestOne/a/b (30.00s)"}, {70000, "--- PASS: TestOne/a (31.00s)"}, {70000, "--- PASS: TestOne (0.00s)"}}},
		{"G3 sequential subtest waits, then its parallel child works", 31, []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/s"}, {0, "=== WAIT  TestOne/s"}, {30000, "=== WAKE  TestOne/s"},
			{30000, "=== RUN   TestOne/s/p"}, {30000, "=== PAUSE TestOne/s/p"}, {30000, "=== CONT  TestOne/s/p"},
			{61000, "--- PASS: TestOne/s/p (31.00s)"}, {61000, "--- PASS: TestOne/s (30.00s)"}, {61000, "--- PASS: TestOne (61.00s)"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var records bytes.Buffer
			c := NewConverter(io.Discard, "test", Timestamp)
			c.caseCap = newCaseCap(&records, true)
			start := time.Unix(0, 0)
			now := start
			c.caseCap.now = func() time.Time { return now }
			for _, s := range tc.steps {
				now = start.Add(time.Duration(s.ms) * time.Millisecond)
				io.WriteString(c, "\x16"+s.frame+"\n")
			}
			io.WriteString(c, "\x16PASS\n")
			c.Close()
			if err := c.caseCap.finish(true); err != nil {
				t.Logf("RESULT %-80s fault: %v", tc.name, err)
				return
			}
			line, _, _ := strings.Cut(records.String(), "\n")
			var row struct{ Seconds, Wait float64 }
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatal(err)
			}
			charged := row.Seconds - row.Wait
			verdict := "ok"
			if charged+1e-9 < tc.own {
				verdict = "UNDER"
			} else if charged > tc.own+0.25 {
				verdict = "OVER"
			}
			t.Logf("RESULT %-80s %s charged=%.2f own=%.0f %s", tc.name, line, charged, tc.own, verdict)
		})
	}
}
