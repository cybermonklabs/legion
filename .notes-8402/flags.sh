set -euo pipefail
root=$PWD; A=$(uname -m); nproc; go version; bun --version
T=$(mktemp -d /work/tmp/engine.XXXX)
case $A in x86_64) S=3581863e3cbcfd0fce0efc682ce7e9e93da96668a977791d356a26d2a7e9b17a;; aarch64) S=a1546d5646eb184437918d6635ca6b762a0e889eac09cef720ee7a1ed3fe7795;; esac
(curl -fsSL --retry 3 -o "$T/zig.tar.xz" "https://ziglang.org/download/0.17.1/zig-$A-linux-0.17.1.tar.xz"
echo "$S  $T/zig.tar.xz" | sha256sum -c -
mkdir "$T/zig"; tar -xJf "$T/zig.tar.xz" -C "$T/zig" --strip-components=1) &
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -2
(cd packages/contracts && bun run gen:go:envoy-web 2>&1 | tail -2)
wait
for tool in cc c++; do printf '#!/bin/sh\nexec %s/zig/zig %s -target %s-linux-gnu.2.36 "$@"\n' "$T" "$tool" "$A" > "$T/zig-$tool"; chmod +x "$T/zig-$tool"; done
E=$root/packages/envoy/internal/dispatch/editorengine; D=$root/packages/envoy/internal/dispatch/pmdoc/testdata
cd packages/proof-editor
bun scripts/build-engine-bundle.ts --out "$E/bundle/engine.js"; sha256sum "$E/bundle/engine.js"
bun scripts/engine-answers.ts --engine "$E/bundle/engine.js" --out "$E/bundle/start.json"
mkdir -p "$E/answers"; bun scripts/engine-answers.ts --engine "$E/bundle/engine.js" --out "$E/answers/answers.json" "$D/fixtures.json" "$D/splices.json"
cd "$root/packages/envoy"
export CGO_ENABLED=1 CC=$T/zig-cc CXX=$T/zig-c++ ZIG_GLOBAL_CACHE_DIR=$T/zc ZIG_LOCAL_CACHE_DIR=$T/zl CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -nostdlib++ -lunwind'

cat > "$E/limits_test.go" <<'L1M'
//go:build editorengine

package editorengine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	v8 "github.com/tommie/v8go"

	"github.com/sjawhar/envoy/internal/dispatch/editorengine/bundle"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const greedyCode = `
;{
  const { call } = dispatchEngine;
  let calls = 0;
  let list = [];
  const empty = () => [];
  const warmed = (run) => { for (let at = 0; at < 20000; at++) run(empty(), [at]); };
  const compiledInTheNextCall = (run) => {
    new Function("run", "%PrepareFunctionForOptimization(run)")(run);
    for (let at = 0; at < 20; at++) run(empty(), [at]);
    new Function("run", "%OptimizeMaglevOnNextCall(run, 'concurrent')")(run);
  };
  const hot = (body, most, warm = warmed) => {
    const run = new Function("held", "over", body);
    warm(run);
    list = empty();
    run(list, Array.from({ length: most }, (_, at) => at));
    return most + " entries";
  };
  const acts = {
    "a list that grows": () => { const held = []; for (;;) held.push(Array(1000).fill(held.length)); },
    "a list of 800 MB": () => { list = []; while (list.length < 200000) list.push(Array(1000).fill(list.length)); return "800 MB"; },
    "a list of 800 MB in a hot forEach": () => hot("over.forEach((at) => { held.push(Array(1000).fill(at)); });", 200000),
    "a list of 800 MB in a hot loop that calls nothing": () => hot("for (let at = 0; at < over.length; at++) held[at] = new Array(1000);", 200000),
    "a list of 800 MB in the call that starts its compile": () => hot("for (let at = 0; at < over.length; at++) held[at] = new Array(1000);", 200000, compiledInTheNextCall),
    "how long the list is": () => list.length + "",
    "a list that grows in a function called 20,000 times before": () => {
      const grow = new Function("most", "const held = []; for (let at = 0; at < most; at++) held.push(Array(1000).fill(at)); return held.length;");
      for (let at = 0; at < 20000; at++) grow(1);
      return grow(Infinity) + "";
    },
    "a list that doubles": () => { let held = [1, 2, 3, 4]; for (;;) held = held.concat(held); },
    "one parse that passes the limit": () => JSON.parse("[" + "{},".repeat(5592404) + "1]").length + "",
    "a parse whose garbage is gone before the answer": () => {
      JSON.parse("[" + "{},".repeat(5592404) + "1]");
      for (const size of [1, 2, 3]) JSON.parse("[" + "{},".repeat(600000 + size) + "1]");
      return "gone";
    },
    "a call that never ends": () => { for (;;); },
    "a function that calls itself": () => { const again = (depth) => again(depth + 1) + 1; return again(0); },
    "a warm-up": () => "warm",
    "how many calls": () => calls + "",
  };
  dispatchEngine.call = (request) => {
    calls += 1;
    return (acts[request] ?? (() => call(request)))();
  };
}`

const plainRead = `{"op":"read","markdown":"as ever"}`

func greedyEngine(t *testing.T, config Config, start ...exchange) *Engine {
	t.Helper()
	engine, err := newEngine(config, bundle.Code+greedyCode, start, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	if err := errors.Join(engine.Install(pmdoc.SchemaJSON()), engine.Warm(t.Context())); err != nil {
		t.Fatal(err)
	}
	return engine
}

func ofEveryInstance(engine *Engine, request string) ([]string, []error) {
	answers, failures := make([]string, engine.config.Instances), make([]error, engine.config.Instances)
	var calls sync.WaitGroup
	for index := range answers {
		calls.Go(func() { answers[index], failures[index] = engine.Call(context.Background(), []byte(request)) })
	}
	calls.Wait()
	return answers, failures
}

func everyInstanceStillAnswers(t *testing.T, engine *Engine) {
	t.Helper()
	answers, failures := ofEveryInstance(engine, plainRead)
	for index, answer := range answers {
		if failures[index] != nil || !strings.Contains(answer, `"text":"as ever"`) {
			t.Errorf("the next call answers %q, %v", answer, failures[index])
		}
	}
}

func TestEveryInstancePassesItsMemoryLimitAtOneTime(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	for _, request := range []string{
		"a list that grows",
		"a list that grows in a function called 20,000 times before",
		"a list that doubles",
		"one parse that passes the limit",
		"a parse whose garbage is gone before the answer",
	} {
		t.Run(request, func(t *testing.T) {
			engine := greedyEngine(t, Config{Instances: RoomBytes / HeapGrowth / DefaultHeapLimit})
			for range 4000 {
				ofEveryInstance(engine, "a warm-up")
			}
			answers, failures := ofEveryInstance(engine, request)
			for index, failure := range failures {
				if !errors.Is(failure, ErrMemoryLimit) {
					t.Errorf("call %d of %d past its memory limit answers %.100q, %v", index+1, len(failures), answers[index], failure)
				}
			}
			everyInstanceStillAnswers(t, engine)
		})
	}
}

func endsInItsRoom(t *testing.T, request string) {
	t.Helper()
	engine := greedyEngine(t, Config{Instances: 1})
	inst := <-engine.idle
	defer engine.put(inst)
	if answer, err := inst.call(t.Context(), DefaultCPULimit, request); !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("%s answers %q, %v", request, answer, err)
	}
	answer, err := inst.call(t.Context(), DefaultCPULimit, "how long the list is")
	if err != nil {
		t.Fatal(err)
	}
	length, err := strconv.Atoi(answer)
	if err != nil {
		t.Fatal(err)
	}
	if held := uint64(length) * 4000; held < DefaultHeapLimit/2 || held > HeapGrowth*DefaultHeapLimit {
		t.Errorf("a call ends when its list holds %d MiB, and its memory limit is %d MiB", held>>20, DefaultHeapLimit>>20)
	}
}

func TestAHeapStaysInItsRoomUntilItsCallEnds(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	for _, request := range []string{
		"a list of 800 MB",
		"a list of 800 MB in a hot forEach",
		"a list of 800 MB in a hot loop that calls nothing",
	} {
		t.Run(request, func(t *testing.T) { endsInItsRoom(t, request) })
	}
}

func largestAccepted(t *testing.T, head, unit string) (string, int) {
	t.Helper()
	const sample = 500
	text := func(times, words int) string {
		return head + strings.Repeat(strings.ReplaceAll(unit, "WORDS", strings.Repeat("some words ", words/11)+"end"), times)
	}
	bare := len(text(1, 0)) - len(head)
	times := min(pmdoc.MaxDocumentElements*sample/pmdoc.MeasureDocument(text(sample, 0)).Elements, pmdoc.MaxDocumentBytes/bare)
	for ; times > 0; times -= times/100 + 1 {
		candidate := text(times, max(0, pmdoc.MaxDocumentBytes*99/100/times-bare))
		size := pmdoc.MeasureDocument(candidate)
		if !size.Counted || size.Bytes > pmdoc.MaxDocumentBytes || size.Elements > pmdoc.MaxDocumentElements {
			continue
		}
		if size.Bytes < pmdoc.MaxDocumentBytes*9/10 && size.Elements < pmdoc.MaxDocumentElements*9/10 {
			t.Fatalf("a text of %+v is far from the largest that Dispatch accepts", size)
		}
		return candidate, size.Elements
	}
	t.Fatalf("Dispatch accepts no text of %q", unit)
	return "", 0
}

func TestTheLargestAcceptedTextsFitInEveryInstanceAtOneTime(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	kinds := map[string]struct{ head, unit string }{
		"links":                {unit: "[WORDS](https://example.com/a)\n\n"},
		"table cells":          {head: "| a | b | c | d |\n| - | - | - | - |\n", unit: "| WORDS | b | c | d |\n"},
		"one long paragraph":   {unit: "WORDS "},
		"code blocks":          {unit: "```\nWORDS\n```\n\n"},
		"callouts":             {unit: ":::callout{}\nWORDS\n:::\n\n"},
		"escapes in one block": {unit: `a\*\_\[`},
	}
	engine, err := newEngine(Config{Instances: len(kinds)}, bundle.Code, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	if err := errors.Join(engine.Install(pmdoc.SchemaJSON()), engine.Warm(t.Context())); err != nil {
		t.Fatal(err)
	}
	ask := func(request any, answer any) error {
		body, err := json.Marshal(request)
		if err != nil {
			return err
		}
		given, err := engine.Call(t.Context(), body)
		if err != nil {
			return err
		}
		if strings.HasPrefix(given, `{"error"`) {
			return fmt.Errorf("%.300s", given)
		}
		return json.Unmarshal([]byte(given), answer)
	}
	t.Run("at one time", func(t *testing.T) {
		for kind, of := range kinds {
			t.Run(kind, func(t *testing.T) {
				t.Parallel()
				text, elements := largestAccepted(t, of.head, of.unit)
				ids := make([]string, elements)
				for at := range ids {
					ids[at] = fmt.Sprintf("b-%d", at)
				}
				var read struct {
					Doc json.RawMessage `json:"doc"`
				}
				if err := ask(map[string]any{"op": "read", "markdown": text, "ids": ids}, &read); err != nil {
					t.Fatalf("reading %d bytes: %v", len(text), err)
				}
				var written struct {
					Markdown string `json:"markdown"`
				}
				if err := ask(map[string]any{"op": "write", "doc": read.Doc}, &written); err != nil {
					t.Fatalf("writing %d bytes: %v", len(text), err)
				}
				if len(written.Markdown) < len(text)*9/10 {
					t.Errorf("a text of %d bytes is written with %d", len(text), len(written.Markdown))
				}
			})
		}
	})
}

const ownProcess = "EDITORENGINE_TEST_OWN_PROCESS"

func inAProcessOfItsOwn(t *testing.T, env ...string) bool {
	t.Helper()
	if os.Getenv(ownProcess) == t.Name() {
		return true
	}
	out, errs, err := testwait.RunChild(t, os.Args[0], 50*time.Second, "^"+t.Name()+"$", append(env, ownProcess+"="+t.Name())...)
	if err != nil {
		t.Fatalf("%v\n%s%s", err, out, errs)
	}
	return false
}

func TestAHeapStaysInItsRoomInTheCallThatStartsACompile(t *testing.T) {
	t.Parallel()
	if inAProcessOfItsOwn(t) {
		v8.SetFlags("--allow-natives-syntax")
		endsInItsRoom(t, "a list of 800 MB in the call that starts its compile")
	}
}

func TestGreedyRequestsOfTheLargestSizeStayInTheirRoomAtOneTime(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	units := []string{`\n`, `\t`, `a\n`, `a\n\n`, "a*b ", "> "}
	engine := greedyEngine(t, Config{Instances: len(units)})
	var calls sync.WaitGroup
	for _, unit := range units {
		calls.Go(func() {
			request := `{"op":"read","ids":["b-1"],"markdown":"`
			request += strings.Repeat(unit, (DefaultRequestLimit-len(request)-2)/len(unit)) + `"}`
			inst, err := engine.acquire(t.Context())
			if err != nil {
				t.Error(err)
				return
			}
			defer engine.replace(inst)
			if _, err := inst.call(t.Context(), 5*time.Second, request); err != nil && !errors.Is(err, ErrMemoryLimit) && !errors.Is(err, ErrCPULimit) {
				t.Errorf("a request of %q ends with %v", unit, err)
			}
			if held := inst.iso.GetHeapStatistics().TotalHeapSize; held > HeapGrowth*DefaultHeapLimit {
				t.Errorf("a request of %q leaves a heap of %d MiB", unit, held>>20)
			}
		})
	}
	calls.Wait()
}

func TestAStopThatComesBeforeTheCallIsKept(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 1})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ended := make(chan error, 1)
	go func() {
		inst := <-engine.idle
		defer engine.put(inst)
		_, err := inst.limited(ctx, DefaultCPULimit, func() (string, error) {
			time.Sleep(50 * time.Millisecond)
			return inst.ask(inst.callHost, "a call that never ends")
		})
		ended <- err
	}()
	if err, stopped := testwait.Within(ended, 10*time.Second); !stopped || !errors.Is(err, context.Canceled) {
		t.Fatalf("a call whose stop came first has ended: %t, with %v", stopped, err)
	}
}

func TestEveryInstanceIsStoppedWhenItsCallNeverEnds(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 2, CPULimit: time.Second})
	_, failures := ofEveryInstance(engine, "a call that never ends")
	for _, failure := range failures {
		if !errors.Is(failure, ErrCPULimit) {
			t.Errorf("a call that never ends answers %v", failure)
		}
	}
	everyInstanceStillAnswers(t, engine)
}

func TestACallEndsWithItsContext(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 1})
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := engine.Call(ctx, []byte("a call that never ends")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a call past its context answers %v", err)
	}
	everyInstanceStillAnswers(t, engine)
}

func TestAVeryDeepRecursionIsAnError(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 2})
	_, failures := ofEveryInstance(engine, "a function that calls itself")
	for _, failure := range failures {
		if failure == nil || !strings.Contains(failure.Error(), "Maximum call stack size exceeded") {
			t.Errorf("a function that calls itself answers %v", failure)
		}
	}
	everyInstanceStillAnswers(t, engine)
}

func TestARequestPastItsLimitIsRefused(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 1, RequestLimit: 1000})
	if _, err := engine.Call(t.Context(), make([]byte, 1001)); !errors.Is(err, ErrRequestLimit) {
		t.Errorf("a request of 1001 bytes answers %v", err)
	}
	everyInstanceStillAnswers(t, engine)
}

func TestAStoppedInstanceIsReplacedWithNoCallThatWaitsForIt(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 1}, exchange{Request: "a warm-up", Answer: "warm"})
	if _, err := engine.Call(t.Context(), []byte("a function that calls itself")); err == nil {
		t.Fatal("a function that calls itself has an answer")
	}
	fresh, started := testwait.Within(engine.idle, 10*time.Second)
	if !started {
		t.Fatal("no instance took the place of the stopped one, and no call asked for it")
	}
	engine.idle <- fresh
	if calls, err := engine.Call(t.Context(), []byte("how many calls")); err != nil || calls != "3" {
		t.Errorf("the new instance took the first call as its call %q, %v; its two warm-up calls come first", calls, err)
	}
}

func TestEnginesShareTheRoomOfTheProcess(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	if engine, err := New(Config{Instances: 7, HeapLimit: 128 << 20}); err == nil {
		engine.Close()
		t.Error("7 instances of 128 MiB, which can hold 3.5 GiB, are taken")
	}
	first, err := New(Config{Instances: 4, HeapLimit: 128 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if second, err := New(Config{Instances: 3, HeapLimit: 128 << 20}); err == nil {
		second.Close()
		t.Error("3 instances are taken beside 4 others, which can hold 3.5 GiB together")
	}
	first.Close()
	again, err := New(Config{Instances: 6, HeapLimit: 128 << 20})
	if err != nil {
		t.Fatalf("a closed engine keeps its room: %v", err)
	}
	again.Close()
}

func TestACallAfterCloseIsRefused(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 1})
	engine.Close()
	if _, err := engine.Call(t.Context(), []byte(plainRead)); !errors.Is(err, ErrClosed) {
		t.Errorf("a call after Close answers %v", err)
	}
}

const (
	codeLog         = "EDITORENGINE_TEST_CODE_LOG"
	largestFunction = 4 << 10
	bytecode        = "~"
)

func TestNoFunctionThatACallRunsIsLarge(t *testing.T) {
	t.Parallel()
	log := cmp.Or(os.Getenv(codeLog), filepath.Join(t.TempDir(), "code.log"))
	if inAProcessOfItsOwn(t, codeLog+"="+log) {
		v8.SetFlags("--no-lazy", "--log-code", "--no-log-source-code", "--no-logfile-per-isolate", "--logfile="+log)
		engine, err := New(Config{Instances: 1})
		if err != nil {
			t.Fatal(err)
		}
		defer engine.Close()
		if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
			t.Fatal(err)
		}
		return
	}
	written, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	outermost, others := 0, 0
	for line := range strings.Lines(string(written)) {
		fields := strings.Split(strings.TrimSpace(line), ",")
		if len(fields) < 9 || fields[0] != "code-creation" || fields[8] != bytecode || !strings.Contains(fields[6], " engine.js:") {
			continue
		}
		size, err := strconv.Atoi(fields[5])
		if err != nil {
			t.Fatalf("%v in %q", err, line)
		}
		if fields[6] == " engine.js:1:2" {
			outermost = max(outermost, size)
			continue
		}
		others++
		if size > largestFunction {
			t.Errorf("the function %q has %d bytes of bytecode, more than %d: V8 looks for a stop less often in the loops of a larger function", fields[6], size, largestFunction)
		}
	}
	if outermost <= largestFunction || others < 500 {
		t.Errorf("V8's log names %d functions, and %d bytes for the outermost one, which runs only when the code loads", others, outermost)
	}
}

const (
	withoutLimit         = "EDITORENGINE_TEST_WITHOUT_LIMIT"
	noCoreNotEvenToAPipe = 1
)

func TestWithoutALimit(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	switch os.Getenv(withoutLimit) {
	case "memory":
		noCore := syscall.Rlimit{Cur: noCoreNotEvenToAPipe, Max: noCoreNotEvenToAPipe}
		if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &noCore); err != nil {
			t.Fatal(err)
		}
		heaps.bytes = 1 << 40
		engine := greedyEngine(t, Config{Instances: 5, HeapLimit: 3 << 30})
		_, failures := ofEveryInstance(engine, "a list that grows")
		t.Log(failures)
		everyInstanceStillAnswers(t, engine)
	case "time":
		ofEveryInstance(greedyEngine(t, Config{Instances: 1, CPULimit: 24 * time.Hour}), "a call that never ends")
	default:
		t.Skip("TestEachLimitIsNeeded runs this in a process of its own")
	}
}

func TestEachLimitIsNeeded(t *testing.T) {
	for limit, without := range map[string]struct {
		wait time.Duration
		end  string
	}{
		"memory": {wait: 50 * time.Second, end: "JavaScript out of memory"},
		"time":   {wait: 5 * time.Second, end: "test timed out after 5s"},
	} {
		t.Run(limit, func(t *testing.T) {
			t.Parallel()
			out, errs, err := testwait.RunChild(t, os.Args[0], without.wait, "^TestWithoutALimit$", withoutLimit+"="+limit)
			if err == nil || !strings.Contains(out+errs, without.end) {
				t.Fatalf("without its limit of %s the process ends with %v, and not with %q:\n%s%s", limit, err, without.end, out, errs)
			}
			t.Logf("without its limit of %s: %v\n%.600s", limit, err, out+errs)
		})
	}
}
L1M

set +e +o pipefail
build() { (cd "$root/packages/envoy" && go test -c -tags editorengine -o "$T/$1.test" ./internal/dispatch/editorengine); }
cd "$E"; grep -n SetFlags instance.go; cp instance.go "$T/instance.go"
build any || exit 9
echo "== the whole package on 4 processors, 3 rounds"
taskset -c 0-3 env GOMAXPROCS=4 "$T/any.test" -test.v -test.timeout 170s -test.skip '^TestWithoutALimit$' -test.count 3 > "$T/all.out" 2>&1; echo "ALL exit $?"
grep -- '--- [A-Z]*: \|limits_test.go:[0-9]*: \|^panic' "$T/all.out" | grep -v 'without its limit' | sed 's/^ *//' | cut -c1-230 | sort | uniq -c | sed 's/^/ALL /' | head -90
for v in both turbofan-on maglev-inlining-on neither; do
  cp "$T/instance.go" instance.go; case $v in turbofan-on) sed -i 's/"--no-turbofan", //' instance.go;; maglev-inlining-on) sed -i 's/, "--no-maglev-inlining"//' instance.go;; neither) sed -i 's/keepTheStopCheckOfEachLoop()$//' engine_v8.go;; esac
  build flag || { echo "FLAG $v does not build"; continue; }
  for act in '^TestAHeapStaysInItsRoomUntilItsCallEnds$/^a_list_of_800_MB$' '^TestAHeapStaysInItsRoomUntilItsCallEnds$/^a_list_of_800_MB_in_a_hot_forEach$' '^TestAHeapStaysInItsRoomUntilItsCallEnds$/^a_list_of_800_MB_in_a_hot_loop_that_calls_nothing$' '^TestAHeapStaysInItsRoomInTheCallThatStartsACompile$'; do
    for round in $(seq 1 20); do "$T/flag.test" -test.v -test.timeout 60s -test.run "$act" 2>&1 | grep -o 'holds [0-9]* MiB\|^PASS\|^panic\|Fatal [A-Za-z ]*\|answers "[^"]*", [^ ]*' | sort -u | tr '\n' ' '; echo; done | sort | uniq -c | sed "s#^#FLAG $v ${act//[\^\$]/} #"
  done
done
echo "== done"
