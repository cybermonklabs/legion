package bzltestutil

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCaseClockParallelSubtests(t *testing.T) {
	type frame struct {
		at   int
		line string
	}
	parallel := []frame{
		{0, "=== RUN   TestOne"}, {0, "=== PAUSE TestOne"}, {10, "=== CONT  TestOne"},
		{10, "=== RUN   TestOne/a"}, {10, "=== PAUSE TestOne/a"},
		{10, "=== RUN   TestOne/b"}, {10, "=== PAUSE TestOne/b"},
	}
	eleven := []frame{
		{0, "=== RUN   TestOne"}, {0, "=== PAUSE TestOne"}, {10, "=== CONT  TestOne"},
		{10, "=== RUN   TestOther"}, {10, "=== PAUSE TestOther"},
		{10, "=== RUN   TestNext"}, {10, "=== PAUSE TestNext"},
	}
	for i := range 11 {
		name := "TestOne/" + strconv.Itoa(i)
		eleven = append(eleven, frame{10, "=== RUN   " + name}, frame{10, "=== PAUSE " + name})
	}
	eleven = append(eleven, frame{10, "=== CONT  TestOther"}, frame{40010, "--- PASS: TestOther (40.00s)"},
		frame{40010, "=== CONT  TestNext"}, frame{70010, "--- PASS: TestNext (30.00s)"})
	for i := range 11 {
		eleven = append(eleven, frame{70010, "=== CONT  TestOne/" + strconv.Itoa(i)})
	}
	for i := range 11 {
		eleven = append(eleven, frame{71010, "--- PASS: TestOne/" + strconv.Itoa(i) + " (1.00s)"})
	}
	eleven = append(eleven, frame{71010, "--- PASS: TestOne (0.00s)"})
	for _, tc := range []struct {
		name   string
		frames []frame
		want   float64
		over   bool
	}{
		{"outside slot contention", append([]frame{
			{0, "=== RUN   TestOther"}, {0, "=== PAUSE TestOther"},
			{0, "=== RUN   TestNext"}, {0, "=== PAUSE TestNext"},
			parallel[0], parallel[1], parallel[2], parallel[3], parallel[4], parallel[5], parallel[6],
			{10, "=== CONT  TestOther"}, {40010, "--- PASS: TestOther (40.00s)"},
			{40010, "=== CONT  TestNext"}, {70010, "--- PASS: TestNext (30.00s)"},
		},
			frame{70010, "=== CONT  TestOne/a"}, frame{71010, "--- PASS: TestOne/a (1.00s)"},
			frame{71010, "=== CONT  TestOne/b"}, frame{72010, "--- PASS: TestOne/b (1.00s)"},
			frame{72010, "--- PASS: TestOne (0.00s)"}), 2.06, false},
		{"eleven children wait for outside slots", eleven, 1.06, false},
		{"own work overlaps", append(append([]frame{}, parallel...),
			frame{10, "=== CONT  TestOne/a"}, frame{10010, "=== CONT  TestOne/b"},
			frame{60010, "--- PASS: TestOne/a (60.00s)"}, frame{70010, "--- PASS: TestOne/b (60.00s)"},
			frame{70010, "--- PASS: TestOne (0.00s)"}), 70, true},
		{"idle again between children", append(append([]frame{}, parallel...),
			frame{10, "=== CONT  TestOne/a"}, frame{1010, "--- SKIP: TestOne/a (1.00s)"},
			frame{71010, "=== CONT  TestOne/b"}, frame{72010, "--- PASS: TestOne/b (1.00s)"},
			frame{72010, "--- PASS: TestOne (0.00s)"}), 2, false},
		{"nested a/b/c", []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"},
			{10000, "=== CONT  TestOne/a"}, {10000, "=== RUN   TestOne/a/b"}, {10000, "=== PAUSE TestOne/a/b"},
			{20000, "=== CONT  TestOne/a/b"}, {20000, "=== RUN   TestOne/a/b/c"}, {20000, "=== PAUSE TestOne/a/b/c"},
			{30000, "=== CONT  TestOne/a/b/c"}, {31000, "--- PASS: TestOne/a/b/c (1.00s)"},
			{31000, "--- PASS: TestOne/a/b (0.00s)"}, {31000, "--- PASS: TestOne/a (0.00s)"},
			{31000, "--- PASS: TestOne (0.00s)"},
		}, 1.18, false},
		{"nested parallel descendants wait for outside slots", []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"},
			{0, "=== CONT  TestOne/a"}, {200, "=== RUN   TestOne/a/b"}, {200, "=== PAUSE TestOne/a/b"},
			{84200, "=== CONT  TestOne/a/b"}, {84400, "--- PASS: TestOne/a/b (0.20s)"},
			{84400, "--- PASS: TestOne/a (0.20s)"}, {84400, "--- PASS: TestOne (0.00s)"},
		}, .52, false},
		{"serial reacquire is also inside the top-level body", []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"},
			{0, "=== RUN   TestOne/a/b"}, {0, "=== PAUSE TestOne/a/b"},
			{0, "=== CONT  TestOne/a/b"}, {200, "--- PASS: TestOne/a/b (0.20s)"},
			{84200, "--- PASS: TestOne/a (0.00s)"}, {84200, "--- PASS: TestOne (84.20s)"},
		}, 84.2, true},
		{"nested leaf does seventy seconds of work", []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"},
			{0, "=== CONT  TestOne/a"}, {0, "=== RUN   TestOne/a/b"}, {0, "=== PAUSE TestOne/a/b"},
			{1000, "=== CONT  TestOne/a/b"}, {71000, "--- PASS: TestOne/a/b (70.00s)"},
			{71000, "--- PASS: TestOne/a (0.00s)"}, {71000, "--- PASS: TestOne (0.00s)"},
		}, 70.12, true},
		{"nested late cleanup counts once", []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"},
			{0, "=== CONT  TestOne/a"}, {0, "=== RUN   TestOne/a/b"}, {0, "=== PAUSE TestOne/a/b"},
			{70000, "=== CONT  TestOne/a/b"}, {71000, "--- PASS: TestOne/a/b (1.00s)"},
			{105000, "--- PASS: TestOne/a (34.00s)"}, {105000, "--- PASS: TestOne (0.00s)"},
		}, 35.12, false},
		{"overlapping nested cleanup uses upper bound", []frame{
			{0, "=== RUN   TestOne"},
			{0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"},
			{0, "=== RUN   TestOne/b"}, {0, "=== PAUSE TestOne/b"},
			{0, "=== CONT  TestOne/a"}, {0, "=== RUN   TestOne/a/leaf"}, {0, "=== PAUSE TestOne/a/leaf"},
			{0, "=== CONT  TestOne/b"}, {0, "=== RUN   TestOne/b/leaf"}, {0, "=== PAUSE TestOne/b/leaf"},
			{70000, "=== CONT  TestOne/a/leaf"}, {70000, "=== CONT  TestOne/b/leaf"},
			{71000, "--- PASS: TestOne/a/leaf (1.00s)"}, {71000, "--- PASS: TestOne/b/leaf (1.00s)"},
			{105000, "--- PASS: TestOne/a (34.00s)"}, {105000, "--- PASS: TestOne/b (34.00s)"},
			{105000, "--- PASS: TestOne (0.00s)"},
		}, 69.18, true},
		{"serial parent with work after launching children", []frame{
			{0, "=== RUN   TestOne"}, {1000, "=== RUN   TestOne/a"}, {1000, "=== PAUSE TestOne/a"},
			{70000, "=== CONT  TestOne/a"}, {71000, "--- PASS: TestOne/a (1.00s)"},
			{71000, "--- PASS: TestOne (2.00s)"},
		}, 3.06, false},
		{"slash in sibling name", []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"},
			{0, "=== RUN   TestOne/a/b"}, {0, "=== PAUSE TestOne/a/b"},
			{70000, "=== CONT  TestOne/a"}, {70000, "=== CONT  TestOne/a/b"},
			{71000, "--- PASS: TestOne/a/b (1.00s)"}, {72000, "--- PASS: TestOne/a (2.00s)"},
			{72000, "--- PASS: TestOne (0.00s)"},
		}, 2.06, false},
		{"slash in concurrent sibling name", []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"},
			{0, "=== RUN   TestOne/a/b"}, {0, "=== PAUSE TestOne/a/b"},
			{10, "--- PASS: TestOne/a (0.01s)"},
			{70000, "=== CONT  TestOne/a/b"}, {71000, "--- PASS: TestOne/a/b (1.00s)"},
			{71000, "--- PASS: TestOne (0.02s)"},
		}, 1.08, false},
		{"concurrent Run does not stop parent body", []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"},
			{0, "=== RUN   TestOne/serial"}, {60000, "--- PASS: TestOne/serial (60.00s)"},
			{80000, "=== CONT  TestOne/a"}, {81000, "--- PASS: TestOne/a (1.00s)"},
			{81000, "--- PASS: TestOne (65.00s)"},
		}, 66.06, true},
		{"grandchild continues before top level returns", []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"},
			{0, "=== RUN   TestOne/a/b"}, {0, "=== PAUSE TestOne/a/b"},
			{50, "=== CONT  TestOne/a/b"}, {100, "--- PASS: TestOne/a/b (0.05s)"},
			{100, "--- PASS: TestOne/a (0.00s)"}, {66000, "--- PASS: TestOne (66.00s)"},
		}, 66, true},
		{"cleanup after last child", []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"},
			{0, "=== CONT  TestOne/a"}, {1000, "--- PASS: TestOne/a (1.00s)"},
			{62000, "--- PASS: TestOne (61.00s)"},
		}, 62, true},
		{"late cleanup counts once", []frame{
			{0, "=== RUN   TestOne"}, {0, "=== PAUSE TestOne"}, {10, "=== CONT  TestOne"},
			{10, "=== RUN   TestOne/a"}, {10, "=== PAUSE TestOne/a"},
			{70010, "=== CONT  TestOne/a"}, {71010, "--- PASS: TestOne/a (1.00s)"},
			{105010, "--- PASS: TestOne (34.00s)"},
		}, 35.06, false},
		{"pre-pause work counts once", []frame{
			{0, "=== RUN   TestOne"}, {34000, "=== PAUSE TestOne"}, {35000, "=== CONT  TestOne"},
			{35000, "=== RUN   TestOne/a"}, {35000, "=== PAUSE TestOne/a"},
			{105000, "=== CONT  TestOne/a"}, {106000, "--- PASS: TestOne/a (1.00s)"},
			{106000, "--- PASS: TestOne (34.00s)"},
		}, 35.06, false},
		{"both parts of the parent body count", []frame{
			{0, "=== RUN   TestOne"}, {34000, "=== PAUSE TestOne"}, {35000, "=== CONT  TestOne"},
			{69000, "=== RUN   TestOne/a"}, {69000, "=== PAUSE TestOne/a"},
			{139000, "=== CONT  TestOne/a"}, {140000, "--- PASS: TestOne/a (1.00s)"},
			{140000, "--- PASS: TestOne (68.00s)"},
		}, 69.06, true},
		{"serial subtest only", []frame{
			{0, "=== RUN   TestOne"}, {1000, "=== RUN   TestOne/a"},
			{2000, "--- PASS: TestOne/a (1.00s)"}, {3000, "--- PASS: TestOne (3.00s)"},
		}, 3, false},
		{"missing duration", []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"},
			{70000, "=== CONT  TestOne/a"}, {71000, "--- PASS: TestOne/a (1.00s)"},
			{72000, "--- PASS: TestOne"},
		}, 72, true},
		{"bad duration", []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"},
			{70000, "=== CONT  TestOne/a"}, {71000, "--- PASS: TestOne/a (1.00s)"},
			{72000, "--- PASS: TestOne (NaNs)"},
		}, 72, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var records bytes.Buffer
			c := NewConverter(io.Discard, "test", Timestamp)
			c.caseCap = newCaseCap(&records, false)
			var now time.Time
			c.caseCap.now = func() time.Time { return now }
			for _, f := range tc.frames {
				now = time.UnixMilli(int64(f.at))
				io.WriteString(c, "\x16"+f.line+"\n")
			}
			io.WriteString(c, "\x16PASS\n")
			c.Close()
			if err := c.caseCap.finish(true); err != nil {
				t.Fatal(err)
			}
			dec := json.NewDecoder(&records)
			for dec.More() {
				var row struct {
					Case    string
					Seconds float64
				}
				if err := dec.Decode(&row); err != nil {
					t.Fatal(err)
				}
				if row.Case != "TestOne" {
					continue
				}
				if row.Seconds != tc.want || (row.Seconds > 60) != tc.over {
					t.Fatalf("TestOne took %g s (over 60 s cap: %t); want %g s (over cap: %t)",
						row.Seconds, row.Seconds > 60, tc.want, tc.over)
				}
				return
			}
			t.Fatal("missing TestOne record")
		})
	}
}

func TestCaseClockUnlocatedCleanup(t *testing.T) {
	span := func(start, end int64) caseSpan {
		return caseSpan{time.Unix(start, 0), time.Unix(end, 0)}
	}
	clock := caseClock{
		spans:   []caseSpan{span(0, 34), span(40, 41), span(86, 120)},
		budgets: []caseBudget{{span(0, 120), 34 * time.Second}},
		waits:   []caseSpan{span(35, 87)},
	}
	if elapsed, wait := clock.elapsed(); elapsed != 103*time.Second || wait != 2*time.Second {
		t.Fatalf("got elapsed %v, wait %v; want 103s elapsed and 2s of wait inside observed spans", elapsed, wait)
	}
}

// Uses a deterministic clock; no sleeps.
func TestCaseClockAtParse(t *testing.T) {
	var records bytes.Buffer
	c := NewConverter(io.Discard, "test", Timestamp)
	c.caseCap = newCaseCap(&records, false)
	start := time.Now()
	now := start
	c.caseCap.now = func() time.Time { return now }
	write := func(at int, s string) {
		now = start.Add(time.Duration(at) * time.Millisecond)
		io.WriteString(c, s)
	}
	write(0, "\x16=== RUN   TestOne\n")
	write(10, "\x16=== PAUSE TestOne\n")
	write(100, "\x16=== CONT  TestOne\n")
	write(110, "--- SKIP: TestOne (0.00s)\n") // Unframed user output.
	write(120, "\x16--- SKIP: TestOne (0.01s)\n")
	write(300, "\x16PASS\n") // Flushes the converter's pending SKIP.
	c.Close()
	if err := c.caseCap.finish(true); err != nil {
		t.Fatal(err)
	}
	var record struct {
		Case, Status string
		Seconds      float64
	}
	dec := json.NewDecoder(&records)
	if err := dec.Decode(&record); err != nil {
		t.Fatal(err)
	}
	if record.Case != "TestOne" || record.Status != "skip" || record.Seconds != .03 {
		t.Fatalf("expected TestOne skip at .03s, got %+v", record)
	}
	var done struct{ Complete bool }
	if err := dec.Decode(&done); err != nil || !done.Complete {
		t.Fatalf("missing completion: %v", err)
	}
}

// Stream-state controls; no sleeps.
func TestCaseClockRequiresRunnerCompletion(t *testing.T) {
	const one = "\x16=== RUN   TestOne\n\x16--- PASS: TestOne (0.00s)\n"
	for _, tc := range []struct {
		name, stream       string
		allowEmpty, passes bool
	}{
		{"fake", "PASS\n", true, false},
		{"unfinished", "\x16=== RUN   TestMissing\n\x16PASS\n", true, false},
		{"truncated", "\x16PASS", true, false},
		{"unexpected empty", "\x16PASS\n", false, false},
		{"empty shard", "\x16PASS\n", true, true},
		{"every run", one + "\x16PASS\n" + one + "\x16PASS\n", false, true},
		{"run without cases", one + "\x16PASS\n\x16PASS\n", false, true},
		{"unterminated run", one + "\x16PASS\n" + one, true, false},
		{"failed run", "\x16=== RUN   TestOne\n\x16--- FAIL: TestOne (0.00s)\n\x16FAIL\n" + one + "\x16PASS\n", true, false},
		{"case across runs", "\x16=== RUN   TestOne\n\x16PASS\n\x16--- PASS: TestOne (0.00s)\n\x16PASS\n", true, false},
		{"unexpected CONT", "\x16=== RUN   TestOne\n\x16=== CONT  TestOne\n\x16--- PASS: TestOne (0.00s)\n\x16PASS\n", false, false},
		{"unfinished subtest", "\x16=== RUN   TestOne\n\x16=== RUN   TestOne/a\n\x16--- PASS: TestOne (0.00s)\n\x16PASS\n", false, false},
		{"unexpected subtest CONT", "\x16=== RUN   TestOne\n\x16=== CONT  TestOne/a\n\x16--- PASS: TestOne (0.00s)\n\x16PASS\n", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var records bytes.Buffer
			c := NewConverter(io.Discard, "test", Timestamp)
			c.caseCap = newCaseCap(&records, tc.allowEmpty)
			io.WriteString(c, tc.stream)
			c.Close()
			err := c.caseCap.finish(true)
			if (err == nil) != tc.passes || strings.Contains(records.String(), "complete") != tc.passes ||
				tc.passes && strings.Count(records.String(), `"case"`) != strings.Count(tc.stream, "--- ") {
				t.Fatalf("stream %q got %v and records %q", tc.stream, err, records.String())
			}
		})
	}
}

func TestCaseClockLessSlotWaits(t *testing.T) {
	type step struct {
		ms    int
		frame string
	}
	for _, tc := range []struct {
		name    string
		steps   []step
		records string
		fault   string
	}{
		{"no wait", []step{{0, "=== RUN   TestOne"}, {61000, "--- PASS: TestOne (61.00s)"}},
			`{"case":"TestOne","status":"pass","seconds":61}`, ""},
		{"own wait", []step{{0, "=== RUN   TestOne"}, {0, "=== WAIT  TestOne"}, {100000, "=== WAKE  TestOne"}, {103000, "--- PASS: TestOne (103.00s)"}},
			`{"case":"TestOne","status":"pass","seconds":103,"wait":100}`, ""},
		{"work after a wait", []step{{0, "=== RUN   TestOne"}, {0, "=== WAIT  TestOne"}, {50000, "=== WAKE  TestOne"}, {111000, "--- PASS: TestOne (111.00s)"}},
			`{"case":"TestOne","status":"pass","seconds":111,"wait":50}`, ""},
		{"wait after the parallel pause", []step{{0, "=== RUN   TestOne"}, {10, "=== PAUSE TestOne"}, {5000, "=== CONT  TestOne"}, {5000, "=== WAIT  TestOne"}, {6000, "=== WAKE  TestOne"}, {6010, "--- PASS: TestOne (1.01s)"}},
			`{"case":"TestOne","status":"pass","seconds":1.02,"wait":1}`, ""},
		{"two waits of one test", []step{{0, "=== RUN   TestOne"}, {0, "=== WAIT  TestOne"}, {0, "=== WAIT  TestOne"}, {1000, "=== WAKE  TestOne"}, {2000, "=== WAKE  TestOne"}, {2000, "--- PASS: TestOne (2.00s)"}},
			`{"case":"TestOne","status":"pass","seconds":2,"wait":2}`, ""},
		{"sequential subtest", []step{{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== WAIT  TestOne/a"}, {2000, "=== WAKE  TestOne/a"}, {2500, "--- PASS: TestOne/a (2.50s)"}, {3000, "--- PASS: TestOne (3.00s)"}},
			`{"case":"TestOne","status":"pass","seconds":3}`, ""},
		{"subtest run from a goroutine beside the parent's work", []step{{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/w"}, {0, "=== WAIT  TestOne/w"}, {50000, "=== WAKE  TestOne/w"}, {50000, "--- PASS: TestOne/w (50.00s)"}, {61000, "--- PASS: TestOne (61.00s)"}},
			`{"case":"TestOne","status":"pass","seconds":61}`, ""},
		{"sibling named a/b", []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== RUN   TestOne/a/b"}, {0, "=== PAUSE TestOne/a/b"},
			{0, "=== CONT  TestOne/a"}, {0, "=== CONT  TestOne/a/b"}, {0, "=== WAIT  TestOne/a/b"}, {50000, "=== WAKE  TestOne/a/b"}, {50000, "--- PASS: TestOne/a/b (50.00s)"},
			{61000, "--- PASS: TestOne/a (61.00s)"}, {61000, "--- PASS: TestOne (61.00s)"}},
			`{"case":"TestOne","status":"pass","seconds":61}`, ""},
		{"nested parallel subtest", []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"}, {0, "=== RUN   TestOne/a/b"}, {0, "=== PAUSE TestOne/a/b"},
			{0, "=== CONT  TestOne/a/b"}, {0, "=== WAIT  TestOne/a/b"}, {2000, "=== WAKE  TestOne/a/b"}, {2500, "--- PASS: TestOne/a/b (2.50s)"},
			{2500, "--- PASS: TestOne/a (2.50s)"}, {3000, "--- PASS: TestOne (3.00s)"}},
			`{"case":"TestOne","status":"pass","seconds":3,"wait":2}`, ""},
		{"parallel subtest waits, then runs a parallel child", []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{0, "=== WAIT  TestOne/a"}, {100000, "=== WAKE  TestOne/a"}, {100000, "=== RUN   TestOne/a/b"}, {100000, "=== PAUSE TestOne/a/b"},
			{100000, "=== CONT  TestOne/a/b"}, {101000, "--- PASS: TestOne/a/b (1.00s)"}, {101000, "--- PASS: TestOne/a (100.00s)"}, {101000, "--- PASS: TestOne (0.00s)"}},
			`{"case":"TestOne","status":"pass","seconds":101,"wait":100}`, ""},
		{"sibling works", []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== RUN   TestOne/b"}, {0, "=== PAUSE TestOne/b"},
			{0, "=== CONT  TestOne/a"}, {0, "=== CONT  TestOne/b"}, {0, "=== WAIT  TestOne/a"}, {1000, "--- PASS: TestOne/b (1.00s)"},
			{1500, "=== WAKE  TestOne/a"}, {1500, "--- PASS: TestOne/a (1.50s)"}, {1500, "--- PASS: TestOne (1.50s)"}},
			`{"case":"TestOne","status":"pass","seconds":1.5,"wait":0.5}`, ""},
		{"paused sibling", []step{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== RUN   TestOne/b"}, {0, "=== PAUSE TestOne/b"},
			{0, "=== CONT  TestOne/a"}, {0, "=== WAIT  TestOne/a"}, {1000, "=== WAKE  TestOne/a"}, {1000, "--- PASS: TestOne/a (1.00s)"},
			{1000, "=== CONT  TestOne/b"}, {1200, "--- PASS: TestOne/b (0.20s)"}, {1200, "--- PASS: TestOne (1.20s)"}},
			`{"case":"TestOne","status":"pass","seconds":1.2,"wait":1}`, ""},
		{"another case's wait", []step{{0, "=== RUN   TestOne"}, {0, "=== PAUSE TestOne"}, {0, "=== RUN   TestTwo"}, {0, "=== PAUSE TestTwo"},
			{0, "=== CONT  TestOne"}, {0, "=== CONT  TestTwo"}, {0, "=== WAIT  TestTwo"}, {61000, "--- PASS: TestOne (61.00s)"}, {62000, "=== WAKE  TestTwo"}, {62000, "--- PASS: TestTwo (62.00s)"}},
			`{"case":"TestOne","status":"pass","seconds":61}` + "\n" + `{"case":"TestTwo","status":"pass","seconds":62,"wait":62}`, ""},
		{"unframed lookalike", []step{{0, "=== RUN   TestOne"}, {0, "\x00=== WAIT  TestOne"}, {61000, "--- PASS: TestOne (61.00s)"}},
			`{"case":"TestOne","status":"pass","seconds":61}`, ""},
		{"wait of an ended case", []step{{0, "=== RUN   TestOne"}, {1000, "--- PASS: TestOne (1.00s)"}, {1000, "=== WAIT  TestOne"}}, "", "unexpected framed === WAIT  TestOne"},
		{"wait of a paused case", []step{{0, "=== RUN   TestOne"}, {0, "=== PAUSE TestOne"}, {0, "=== WAIT  TestOne"}, {0, "=== CONT  TestOne"}, {0, "--- PASS: TestOne (0.00s)"}}, "", "unexpected framed === WAIT  TestOne"},
		{"wait of a subtest not running", []step{{0, "=== RUN   TestOne"}, {0, "=== WAIT  TestOne/a"}, {0, "--- PASS: TestOne (0.00s)"}}, "", "unexpected framed === WAIT  TestOne/a"},
		{"wake without a wait", []step{{0, "=== RUN   TestOne"}, {0, "=== WAKE  TestOne"}, {0, "--- PASS: TestOne (0.00s)"}}, "", "unexpected framed === WAKE  TestOne"},
		{"case ends while it waits", []step{{0, "=== RUN   TestOne"}, {0, "=== WAIT  TestOne"}, {100000, "--- PASS: TestOne (100.00s)"}}, "", "framed pass for TestOne while TestOne waits for a slot"},
		{"case ends while a subtest waits", []step{{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== WAIT  TestOne/a"}, {100000, "--- PASS: TestOne (100.00s)"}}, "", "framed pass for TestOne while TestOne/a waits for a slot"},
		{"subtest ends while it waits", []step{{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== WAIT  TestOne/a"}, {100000, "--- PASS: TestOne/a (100.00s)"}, {100000, "--- PASS: TestOne (100.00s)"}}, "", "framed pass for TestOne/a while it waits for a slot"},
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
				frame := "\x16" + s.frame
				if s.frame[0] == 0 {
					frame = s.frame[1:]
				}
				io.WriteString(c, frame+"\n")
			}
			io.WriteString(c, "\x16PASS\n")
			c.Close()
			err := c.caseCap.finish(true)
			if tc.fault != "" {
				if err == nil || !strings.Contains(err.Error(), tc.fault) {
					t.Fatalf("got %v, want %q", err, tc.fault)
				}
				return
			}
			if want := tc.records + "\n" + `{"complete":true}` + "\n"; err != nil || records.String() != want {
				t.Fatalf("got %v and records %q, want %q", err, records.String(), want)
			}
		})
	}
}

func TestCaseClockSubtestBudgetExcludesProcessWait(t *testing.T) {
	type frame struct {
		ms   int
		line string
	}
	for _, tc := range []struct {
		name       string
		wait, work float64
		frames     []frame
	}{
		{"long child queue", 100, 1, []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{0, "=== WAIT  TestOne/a"}, {100000, "=== WAKE  TestOne/a"}, {100000, "=== RUN   TestOne/a/b"}, {100000, "=== PAUSE TestOne/a/b"},
			{170000, "=== CONT  TestOne/a/b"}, {171000, "--- PASS: TestOne/a/b (1.00s)"}, {171000, "--- PASS: TestOne/a (100.00s)"},
			{171000, "--- PASS: TestOne (0.00s)"},
		}},
		{"shorter child queue after nested process waits", 100, 1, []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{0, "=== WAIT  TestOne/a"}, {10000, "=== WAIT  TestOne/a"}, {40000, "=== WAKE  TestOne/a"}, {100000, "=== WAKE  TestOne/a"},
			{100000, "=== RUN   TestOne/a/b"}, {100000, "=== PAUSE TestOne/a/b"}, {130000, "=== CONT  TestOne/a/b"},
			{131000, "--- PASS: TestOne/a/b (1.00s)"}, {131000, "--- PASS: TestOne/a (100.00s)"}, {131000, "--- PASS: TestOne (0.00s)"},
		}},
		{"cleanup after a child queue", 100, 51, []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== CONT  TestOne/a"},
			{0, "=== WAIT  TestOne/a"}, {100000, "=== WAKE  TestOne/a"}, {100000, "=== RUN   TestOne/a/b"}, {100000, "=== PAUSE TestOne/a/b"},
			{130000, "=== CONT  TestOne/a/b"}, {131000, "--- PASS: TestOne/a/b (1.00s)"}, {181000, "--- PASS: TestOne/a (150.00s)"},
			{181000, "--- PASS: TestOne (0.00s)"},
		}},
		{"overlapping waits and child queues", 100, 1, []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== PAUSE TestOne/a"}, {0, "=== RUN   TestOne/b"}, {0, "=== PAUSE TestOne/b"},
			{0, "=== CONT  TestOne/a"}, {0, "=== CONT  TestOne/b"}, {0, "=== WAIT  TestOne/a"}, {0, "=== WAIT  TestOne/b"},
			{100000, "=== WAKE  TestOne/a"}, {100000, "=== WAKE  TestOne/b"}, {100000, "=== RUN   TestOne/a/x"}, {100000, "=== PAUSE TestOne/a/x"},
			{100000, "=== RUN   TestOne/b/x"}, {100000, "=== PAUSE TestOne/b/x"}, {170000, "=== CONT  TestOne/a/x"}, {170000, "=== CONT  TestOne/b/x"},
			{171000, "--- PASS: TestOne/a/x (1.00s)"}, {171000, "--- PASS: TestOne/b/x (1.00s)"},
			{171000, "--- PASS: TestOne/a (100.00s)"}, {171000, "--- PASS: TestOne/b (100.00s)"}, {171000, "--- PASS: TestOne (0.00s)"},
		}},
		{"a wait before PAUSE does not reduce work after CONT", 0, 76, []frame{
			{0, "=== RUN   TestOne"}, {0, "=== RUN   TestOne/a"}, {0, "=== WAIT  TestOne/a"}, {25000, "=== WAKE  TestOne/a"},
			{25000, "=== PAUSE TestOne/a"}, {25000, "=== CONT  TestOne/a"}, {75000, "=== RUN   TestOne/a/b"}, {75000, "=== PAUSE TestOne/a/b"},
			{145000, "=== CONT  TestOne/a/b"}, {146000, "--- PASS: TestOne/a/b (1.00s)"}, {146000, "--- PASS: TestOne/a (75.00s)"},
			{146000, "--- PASS: TestOne (25.00s)"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			c := NewConverter(io.Discard, "test", Timestamp)
			c.caseCap = newCaseCap(&output, false)
			start := time.Unix(0, 0)
			now := start
			c.caseCap.now = func() time.Time { return now }
			for _, frame := range tc.frames {
				now = start.Add(time.Duration(frame.ms) * time.Millisecond)
				io.WriteString(c, "\x16"+frame.line+"\n")
			}
			io.WriteString(c, "\x16PASS\n")
			c.Close()
			if err := c.caseCap.finish(true); err != nil {
				t.Fatal(err)
			}
			dec := json.NewDecoder(&output)
			var row struct {
				Case, Status  string
				Seconds, Wait float64
			}
			if err := dec.Decode(&row); err != nil || row.Case != "TestOne" || row.Status != "pass" {
				t.Fatalf("case record = %+v, %v", row, err)
			}
			var done struct{ Complete bool }
			if err := dec.Decode(&done); err != nil || !done.Complete || dec.More() {
				t.Fatalf("completion record = %+v, %v", done, err)
			}
			if own := row.Seconds - row.Wait; row.Wait != tc.wait || own < tc.work || own > tc.work+0.25 {
				t.Fatalf("charged %g s after %g s wait; want %g to %g s charged and %g s wait", own, row.Wait, tc.work, tc.work+0.25, tc.wait)
			}
		})
	}
}
