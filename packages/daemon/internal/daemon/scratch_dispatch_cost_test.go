package daemon

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testdbcost"
)

// scratchDispatchSpanKey is the key of the span a scratch Dispatch's first start records.
const scratchDispatchSpanKey = "daemon scratch dispatch"

// A scratch Dispatch's first start is one span of the test process (packages/envoy/testdbcost):
// kind migrate, key "daemon scratch dispatch", the database's name and process=child, named for
// the test. It holds the child's boot, whether on a migrated clone or on an empty database whose
// migrations the child applies: it starts at or before the first output the child wrote and ends
// at or after the moment the readiness wait saw GET /api/v1 answer 200, not at the line that says
// the server listens. A stop and a start again on the same server record no second span. A first
// start whose child exits before it is ready records its span as failed before it fails the test.
//
// The first output's moment is the first write of the child's output that reached this process
// (firstOutput), which is after the child wrote it.
func TestAScratchDispatchsFirstStartIsOneSpanAndARestartIsNone(t *testing.T) {
	// Not parallel: testdbcost.Divert moves the process's span lines into this test's directory with
	// t.Setenv, and copies them into the binary's record at the test's end.
	dir := testdbcost.Divert(t)
	t.Run("a start, a stop and a start again", func(t *testing.T) {
		output := &firstOutput{}
		d := startScratchDispatchOn(t, scratchDispatchOptions{log: output})
		ready := d.ready
		d.stop()
		d.start()
		spans := scratchDispatchSpans(t, dir, d.database)
		if len(spans) != 1 {
			t.Fatalf("%d spans of key %q for the scratch Dispatch's database, want the one of its first start: %v",
				len(spans), scratchDispatchSpanKey, spans)
		}
		span := spans[0]
		checkScratchDispatchSpan(t, span, false)
		start, _ := span["start"].(float64)
		seconds, _ := span["seconds"].(float64)
		first := output.first()
		if first.IsZero() {
			t.Fatal("the scratch Dispatch wrote no output")
		}
		// The start is kept to the microsecond as testdbcost keeps it (unixSeconds), so the
		// comparison is exact.
		if firstSeconds := unixMicroSeconds(first); start > firstSeconds {
			t.Errorf("the span starts at %.6f, after the child's first output at %.6f", start, firstSeconds)
		}
		// The end is the start, kept to the microsecond, plus the seconds, and the sum is a float of
		// about 1.8e9 whose step is a quarter of a microsecond, so it is held to the 200 within two
		// microseconds: far less than the GET that follows the listening line takes.
		if end, readySeconds := start+seconds, unixMicroSeconds(ready); end+2e-6 < readySeconds {
			t.Errorf("the span ends at %.6f, before the readiness wait saw the 200 at %.6f", end, readySeconds)
		}
	})
	t.Run("a first start that fails", func(t *testing.T) {
		// An empty DATABASE_URL, set after the scratch server's own, is one Dispatch refuses at boot
		// ("DATABASE_URL required"), so the child exits before it is ready.
		root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
		if err != nil {
			t.Fatalf("resolve repository root: %v", err)
		}
		binary, database := scratchDispatchClone(t, root)
		d := newScratchDispatch(t, root, binary, database, t.TempDir())
		t.Cleanup(func() { d.stop() })
		d.env = []string{"DATABASE_URL="}
		var fatalCalled bool
		d.fatalf = func(string, ...any) {
			fatalCalled = true
			runtime.Goexit()
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			d.start()
		}()
		<-done
		if !fatalCalled {
			t.Fatal("the failed start did not call its fatal seam")
		}
		if d.exited == nil || d.command != nil {
			t.Fatalf("child started = %t, command retained = %t; want a started child with no retained command",
				d.exited != nil, d.command != nil)
		}
		spans := scratchDispatchSpans(t, dir, d.database)
		if len(spans) != 1 {
			t.Fatalf("%d spans of key %q for the scratch Dispatch's database, want the one of its failed start: %v",
				len(spans), scratchDispatchSpanKey, spans)
		}
		checkScratchDispatchSpan(t, spans[0], true)
	})
}

// checkScratchDispatchSpan holds span to what every span of a scratch Dispatch's first start says:
// kind migrate, process=child, t's name, and failed exactly when failed.
func checkScratchDispatchSpan(t *testing.T, span map[string]any, failed bool) {
	t.Helper()
	attrs, _ := span["attrs"].(map[string]any)
	if span["kind"] != "migrate" || attrs["process"] != "child" || span["test"] != t.Name() || span["error"] != failed {
		t.Errorf("the span is kind %v, process %v, test %v, error %v; want kind migrate, process child, test %q, error %v",
			span["kind"], attrs["process"], span["test"], span["error"], t.Name(), failed)
	}
}

// scratchDispatchSpans is each line of key scratchDispatchSpanKey whose db attribute names the
// database databaseURL names, among the files the test binary's recorder wrote under dir
// (testdbcost's <exec row>-<pid>.jsonl), each as its JSON object.
func scratchDispatchSpans(t *testing.T, dir, databaseURL string) []map[string]any {
	t.Helper()
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		// pgx's error can quote the URL's password, so none of it is printed.
		t.Fatal("the scratch Dispatch's database URL does not parse")
	}
	database := config.Database
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		t.Fatalf("list the span files: %v", err)
	}
	var spans []map[string]any
	for _, file := range files {
		f, err := os.Open(file)
		if err != nil {
			t.Fatalf("open %s: %v", file, err)
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 1<<16), 1<<20)
		for scanner.Scan() {
			var line map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
				t.Fatalf("%s holds a line that is no JSON object (%v): %s", file, err, scanner.Bytes())
			}
			if attrs, _ := line["attrs"].(map[string]any); line["key"] == scratchDispatchSpanKey && attrs["db"] == database {
				spans = append(spans, line)
			}
		}
		err = scanner.Err()
		f.Close()
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
	}
	return spans
}

// unixMicroSeconds is at in Unix seconds, to the microsecond, as testdbcost writes a span's start.
func unixMicroSeconds(at time.Time) float64 {
	return float64(at.UnixMicro()) / 1e6
}

// firstOutput is a scratch Dispatch's log (scratchDispatchOptions.log) that keeps only the moment
// the first of the child's output reached it.
type firstOutput struct {
	mu sync.Mutex
	at time.Time
}

// Write keeps the moment of the first write and drops p.
func (o *firstOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.at.IsZero() {
		o.at = time.Now()
	}
	return len(p), nil
}

// first is the moment of the first write, zero before one.
func (o *firstOutput) first() time.Time {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.at
}
