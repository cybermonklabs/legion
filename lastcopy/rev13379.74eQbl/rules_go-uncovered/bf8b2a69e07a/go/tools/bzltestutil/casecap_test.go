package bzltestutil

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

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
			`{"case":"TestOne","status":"pass","seconds":3,"wait":2}`, ""},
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
