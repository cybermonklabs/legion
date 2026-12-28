package bzltestutil

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

func TestReviewProbeOwnWorkNotSubtracted(t *testing.T) {
	type step struct {
		ms    int
		frame string
	}
	for _, tc := range []struct {
		name    string
		steps   []step
		trueOwn float64
		maxOwn  float64
	}{
		{"work, then wait, then a parallel child", []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{50000, "=== WAIT  TestOne/a"}, {100000, "=== WAKE  TestOne/a"}, {100000, "=== RUN   TestOne/a/b"}, {100000, "=== PAUSE TestOne/a/b"},
			{100000, "=== CONT  TestOne/a/b"}, {101000, "--- PASS: TestOne/a/b (1.00s)"}, {101000, "--- PASS: TestOne/a (100.00s)"}, {101000, "--- PASS: TestOne (0.00s)"}},
			51, 51.2},
		{"wait, parallel child works, parent cleanup works", []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{0, "=== WAIT  TestOne/a"}, {100000, "=== WAKE  TestOne/a"}, {100000, "=== RUN   TestOne/a/b"}, {100000, "=== PAUSE TestOne/a/b"},
			{100000, "=== CONT  TestOne/a/b"}, {101000, "--- PASS: TestOne/a/b (1.00s)"}, {161000, "--- PASS: TestOne/a (160.00s)"}, {161000, "--- PASS: TestOne (0.00s)"}},
			61, 61.2},
		{"parent cleanup works while a sibling waits", []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== RUN   TestOne/c"}, {0, "=== PAUSE TestOne/c"},
			{0, "=== CONT  TestOne/a"}, {0, "=== RUN   TestOne/a/b"}, {0, "=== PAUSE TestOne/a/b"}, {0, "=== CONT  TestOne/c"}, {0, "=== WAIT  TestOne/c"},
			{0, "=== CONT  TestOne/a/b"}, {0, "=== WAIT  TestOne/a/b"}, {10000, "=== WAKE  TestOne/a/b"}, {10000, "--- PASS: TestOne/a/b (10.00s)"},
			{71000, "--- PASS: TestOne/a (61.00s)"}, {71000, "=== WAKE  TestOne/c"}, {71000, "--- PASS: TestOne/c (71.00s)"}, {71000, "--- PASS: TestOne (0.00s)"}},
			61, 61.2},
		{"two nested waiting parents, one child works", []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== RUN   TestOne/c"}, {0, "=== PAUSE TestOne/c"},
			{0, "=== CONT  TestOne/a"}, {0, "=== CONT  TestOne/c"}, {0, "=== WAIT  TestOne/a"}, {0, "=== WAIT  TestOne/c"},
			{40000, "=== WAKE  TestOne/a"}, {40000, "=== RUN   TestOne/a/b"}, {40000, "=== PAUSE TestOne/a/b"}, {40000, "=== CONT  TestOne/a/b"},
			{101000, "--- PASS: TestOne/a/b (61.00s)"}, {101000, "--- PASS: TestOne/a (40.00s)"},
			{150000, "=== WAKE  TestOne/c"}, {150000, "=== RUN   TestOne/c/d"}, {150000, "=== PAUSE TestOne/c/d"}, {150000, "=== CONT  TestOne/c/d"},
			{151000, "--- PASS: TestOne/c/d (1.00s)"}, {151000, "--- PASS: TestOne/c (150.00s)"}, {151000, "--- PASS: TestOne (0.00s)"}},
			62, 62.3},
		{"wait in a parallel parent's cleanup after its child works", []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{0, "=== RUN   TestOne/a/b"}, {0, "=== PAUSE TestOne/a/b"}, {0, "=== CONT  TestOne/a/b"}, {61000, "--- PASS: TestOne/a/b (61.00s)"},
			{61000, "=== WAIT  TestOne/a"}, {161000, "=== WAKE  TestOne/a"}, {161000, "--- PASS: TestOne/a (100.00s)"}, {161000, "--- PASS: TestOne (0.00s)"}},
			61, 61.2},
		{"sequential parent of a waiting parallel child", []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/s"}, {0, "=== RUN   TestOne/s/p"}, {0, "=== PAUSE TestOne/s/p"}, {0, "=== CONT  TestOne/s/p"},
			{0, "=== WAIT  TestOne/s/p"}, {100000, "=== WAKE  TestOne/s/p"}, {100000, "--- PASS: TestOne/s/p (100.00s)"}, {100000, "--- PASS: TestOne/s (0.00s)"},
			{100000, "--- PASS: TestOne (100.00s)"}},
			0, 100.1},
		{"wait before the parallel pause, work after CONT, then a parallel child", []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== WAIT  TestOne/a"}, {10000, "=== WAKE  TestOne/a"}, {10000, "=== PAUSE TestOne/a"},
			{50000, "=== CONT  TestOne/a"}, {55000, "=== RUN   TestOne/a/b"}, {55000, "=== PAUSE TestOne/a/b"}, {55000, "=== CONT  TestOne/a/b"},
			{56000, "--- PASS: TestOne/a/b (1.00s)"}, {56000, "--- PASS: TestOne/a (15.00s)"}, {56000, "--- PASS: TestOne (10.00s)"}},
			6, 16.2},
		{"top-level test waits, then its parallel child queues 70 s", []step{
			{0, "=== RUN   TestOne"}, {0, "=== PAUSE TestOne"}, {0, "=== CONT  TestOne"}, {0, "=== WAIT  TestOne"}, {100000, "=== WAKE  TestOne"},
			{100000, "=== RUN   TestOne/a"}, {100000, "=== PAUSE TestOne/a"}, {170000, "=== CONT  TestOne/a"},
			{171000, "--- PASS: TestOne/a (1.00s)"}, {171000, "--- PASS: TestOne (100.00s)"}},
			1, 1.2},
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
				t.Fatalf("finish: %v (records %q)", err, records.String())
			}
			line, _, _ := strings.Cut(records.String(), "\n")
			var row struct {
				Seconds float64 `json:"seconds"`
				Wait    float64 `json:"wait"`
			}
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatal(err)
			}
			own := row.Seconds - row.Wait
			t.Logf("record %s own %.3f true own %.3f", line, own, tc.trueOwn)
			if own < tc.trueOwn || own > tc.maxOwn {
				t.Errorf("own %.3f outside [%.3f, %.3f]", own, tc.trueOwn, tc.maxOwn)
			}
		})
	}
}
