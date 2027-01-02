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
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/editorengine/bundle"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const greedyCode = `
;{
  const { call } = dispatchEngine;
  let calls = 0;
  let list = [];
  const acts = {
    "a list that grows": () => { const held = []; for (;;) held.push(Array(1000).fill(held.length)); },
    "a list of 800 MB": () => { list = []; while (list.length < 200000) list.push(Array(1000).fill(list.length)); return "800 MB"; },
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

func TestAHeapStaysInItsRoomUntilItsCallEnds(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 1})
	inst := <-engine.idle
	defer engine.put(inst)
	if answer, err := inst.call(t.Context(), DefaultCPULimit, "a list of 800 MB"); !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("a list of 800 MB answers %q, %v", answer, err)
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
cat > "$E/peak_trial_test.go" <<'G'
//go:build editorengine

package editorengine

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	v8 "github.com/tommie/v8go"

	"github.com/sjawhar/envoy/internal/dispatch/editorengine/bundle"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const peakCode = `
;{
  const { call } = dispatchEngine;
  const long = new Function("held", "if (held === 1) {" + "held.a = held.b + 1;".repeat(3000) + "} for (;;) held.push(Array(1000).fill(held.length));");
  const acts = {
    "list": () => { const held = []; for (;;) held.push(Array(1000).fill(held.length)); },
    "double": () => { let held = [1, 2, 3, 4]; for (;;) held = held.concat(held); },
    "longfn": () => long([]),
    "hugefn": () => new Function("held", "if (held === 1) {" + "held.a = held.b + 1;".repeat(9000) + "} for (;;) held.push(Array(1000).fill(held.length));")([]),
    "pushes": () => { const held = []; for (let at = 0; ; at++) held.push(at, at + 0.5, at, at, at, at, at, at); },
    "nested": () => { const held = []; const inner = (n) => { for (let at = 0; at < n; at++) held.push(Array(100).fill(at)); }; for (let n = 1; ; n = n * 2) inner(n); },
    "map": () => { const held = new Map(); for (let at = 0; ; at++) held.set(at, [at]); },
    "string": () => { const held = []; for (let at = 0; ; at++) held.push("x".repeat(4000) + at); },
    "objects": () => { const held = []; for (let at = 0; ; at++) held.push({ at, next: held[at - 1], list: [at, at] }); },
    "calls": () => { const held = []; const add = (n) => { held.push({ n, list: [n] }); }; for (let at = 0; ; at++) add(at); },
    "match": () => ("ab".repeat(8e6)).match(/ab/g).length + "",
    "split": () => ("ab ".repeat(5.5e6)).split(" ").length + "",
    "onebig": () => Array(60e6).fill(0).length + "",
    "oneflat": () => { const s = "xy".repeat(1.4e8); return s.charCodeAt(7) + "" + /z/.test(s); },
  };
  const hot = ([times, most, warm]) => {
    const fill = new Function("n", "const held = []; for (let at = 0; at < n; at++) held.push(Array(1000).fill(at)); return held.length;");
    for (let at = 0; at < times; at++) fill(warm);
    return fill(most) + "";
  };
  const bulky = (times, loop) => new Function("held", "if (held === 1) {" + "held.a = held.b + 1;".repeat(times) + "} " + loop);
  for (const [size, times] of [["s", 1], ["m", 300], ["k", 600], ["n", 1500], ["o", 2600], ["p", 5400], ["l", 3000], ["h", 9000]]) {
    acts["lit " + size] = () => bulky(times, "for (let at = 0; ; at++) held[at] = [at, at, at, at, at, at, at, at];")([]) + "";
    acts["big " + size] = () => bulky(times, "for (let at = 0; ; at++) held[at] = new Array(1000);")([]) + "";
    acts["slice " + size] = () => bulky(times, "const from = Array.from({ length: 1000 }, (_, at) => at); for (let at = 0; ; at++) held[at] = [...from];")([]) + "";
    acts["obj " + size] = () => bulky(times, "let last = null; for (let at = 0; ; at++) last = { at, last, a: at, b: at, c: at };")([]) + "";
  }
  const bodies = {
    each: "const held = []; list.forEach((x) => { held.push(Array(1000).fill(x)); }); return held.length;",
    eachplain: "const held = []; list.forEach((x) => { held.push({ x, a: [x, x, x, x], b: [x, x, x, x] }); }); return held.length;",
    map: "return list.map((x) => Array(1000).fill(x)).length;",
    reduce: "return list.reduce((held, x) => { held.push(Array(1000).fill(x)); return held; }, []).length;",
    filter: "const held = []; list.filter((x) => { held.push(Array(1000).fill(x)); return false; }); return held.length;",
    some: "const held = []; list.some((x) => { held.push(Array(1000).fill(x)); return false; }); return held.length;",
    lits: "const held = []; for (let at = 0; at < list.length; at++) held[at] = [at, at, at, at, at, at, at, at]; return held.length;",
    bigs: "const held = []; for (let at = 0; at < list.length; at++) held[at] = new Array(1000); return held.length;",
    each2: "const held = []; const add = (x) => { held.push(Array(1000).fill(x)); }; list.forEach((x) => add(x)); return held.length;",
    eachsmall: "const held = []; list.forEach((x) => { held.push([x, x, x, x, x, x, x, x]); }); return held.length;",
    sort: "const held = []; list.slice().sort((a, b) => { held.push(Array(1000).fill(a)); return b - a; }); return held.length;",
    find: "const held = []; list.find((x) => { held.push(Array(1000).fill(x)); return false; }); return held.length;",
    setforeach: "const held = []; new Set(list).forEach((x) => { held.push(Array(1000).fill(x)); }); return held.length;",
    from: "return Array.from(list, (x) => Array(1000).fill(x)).length;",
    replace: "const held = []; 'a'.repeat(list.length).replace(/a/g, () => { held.push(Array(1000).fill(1)); return ''; }); return held.length;",
    mapstr: "return list.map(String).length;",
    maparr: "return list.map(Array).length;",
    forof: "const held = []; for (const x of list) held.push(Array(1000).fill(x)); return held.length;",
    plain: "const held = []; for (let at = 0; at < list.length; at++) held.push({ at, a: [at, at, at, at], b: [at, at, at, at] }); return held.length;",
    inner: "const held = []; for (let at = 0; at < list.length; at++) { const one = []; for (let n = 0; n < 200; n++) one.push(n); held.push(one); } return held.length;",
  };
  const over = ([name, times, most]) => {
    const run = new Function("list", bodies[name]), one = [1], list = Array.from({ length: Number(most) }, (_, at) => at);
    for (let at = 0; at < Number(times); at++) run(one);
    return run(list) + "";
  };
  const start = ([name, most]) => {
    const run = new Function("list", bodies[name]), list = Array.from({ length: Number(most) }, (_, at) => at);
    new Function("f", "%PrepareFunctionForOptimization(f)")(run);
    for (let at = 0; at < 20; at++) run([1]);
    new Function("f", "%OptimizeMaglevOnNextCall(f, 'concurrent')")(run);
    return run(list) + "";
  };
  dispatchEngine.call = (request) => request.startsWith("start ") ? start(request.slice(6).split(" ")) : request.startsWith("hot ") ? hot(request.slice(4).split(" ").map(Number)) : request.startsWith("over ") ? over(request.slice(5).split(" ")) : (acts[request] ?? (() => call(request)))();
}`

func instancesOfThePeak() int {
	if os.Getenv("ONE") != "" {
		return 1
	}
	return 6
}

func TestPeak(t *testing.T) {
	act := os.Getenv("ACT")
	if act == "" {
		t.Skip()
	}
	engine, err := newEngine(Config{Instances: instancesOfThePeak()}, bundle.Code+peakCode, nil, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
		t.Fatal(err)
	}
	if err := engine.Warm(t.Context()); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	answers, failures := ofEveryInstance(engine, act)
	for index := range answers {
		fmt.Printf("RESULT %d %.60q %v\n", index, answers[index], failures[index])
	}
	fmt.Printf("TOOK %v\n", time.Since(began).Round(time.Millisecond))
	everyInstanceStillAnswers(t, engine)
}

func TestMain(m *testing.M) {
	if flags := strings.Fields(os.Getenv("V8FLAGS")); len(flags) > 0 {
		v8.SetFlags(flags...)
	}
	code := m.Run()
	status, _ := os.ReadFile("/proc/self/status")
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, "VmHWM") {
			fmt.Println(line)
		}
	}
	os.Exit(code)
}
func TestLong(t *testing.T) {
	if os.Getenv("LONG") == "" {
		t.Skip()
	}
	engine, err := New(Config{Instances: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
		t.Fatal(err)
	}
	words := strings.Fields("the server reads each document and writes it again as plain text with its marks lists tables and links kept in order so that two readers see one answer")
	for _, size := range []int{100000, 300000, 1000000} {
		var text strings.Builder
		for at := 0; text.Len() < size; at++ {
			w := func(n int) string { return words[(at*7+n*3)%len(words)] }
			fmt.Fprintf(&text, "## %s %s %d\n\nThe %s **%s %s** and [%s](https://example.com/%d) with `%s` or *%s*.\n%s %s %s %s.\n\n- %s %s\n- %s **%s**\n  - %s\n\n| %s | %s |\n| --- | --- |\n| %s | %d |\n| *%s* | %s |\n\n1. %s\n2. %s\n\n> %s %s %s\n\n", w(1), w(2), at, w(3), w(4), w(5), w(6), at, w(7), w(8), w(9), w(10), w(11), w(12), w(13), w(14), w(15), w(16), w(17), w(18), w(19), w(20), at, w(21), w(22), w(23), w(24), w(25), w(26), w(27))
		}
		read, _ := json.Marshal(map[string]string{"op": "read", "markdown": text.String()})
		var write []byte
		for _, op := range []string{"read", "write"} {
			request := read
			if op == "write" {
				request = write
			}
			fmt.Printf("LONG %s %d:", op, size)
			for range 5 {
				at := time.Now()
				answer, err := engine.Call(t.Context(), request)
				took := time.Since(at).Round(time.Millisecond)
				if err != nil || strings.HasPrefix(answer, `{"error"`) {
					fmt.Printf(" %v %v %.120q", took, err, answer)
					break
				}
				fmt.Printf(" %v", took)
				if op == "read" {
					var given struct{ Doc json.RawMessage }
					if err := json.Unmarshal([]byte(answer), &given); err != nil {
						t.Fatal(err)
					}
					write, _ = json.Marshal(map[string]any{"op": "write", "doc": given.Doc})
				}
			}
			fmt.Println()
			if write == nil {
				break
			}
		}
	}
}
func TestLatency(t *testing.T) {
	if os.Getenv("LATENCY") == "" {
		t.Skip()
	}
	file, err := os.ReadFile("answers/answers.json")
	if err != nil {
		t.Fatal(err)
	}
	var exchanges []exchange
	if err := json.Unmarshal(file, &exchanges); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	engine, err := New(Config{Instances: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("LAT start %v\n", time.Since(began).Round(time.Millisecond))
	var big strings.Builder
	for _, one := range exchanges {
		var read struct{ Op, Markdown string }
		if json.Unmarshal([]byte(one.Request), &read) == nil && read.Op == "read" && big.Len() < 200000 {
			big.WriteString(read.Markdown + "\n\n")
		}
	}
	ask := func(request string) time.Duration {
		at := time.Now()
		if _, err := engine.Call(t.Context(), []byte(request)); err != nil {
			t.Fatal(err)
		}
		return time.Since(at)
	}
	for pass := range 3 {
		var took []time.Duration
		var sum time.Duration
		for _, one := range exchanges {
			d := ask(one.Request)
			took, sum = append(took, d), sum+d
		}
		slices.Sort(took)
		at := func(share float64) time.Duration { return took[int(share*float64(len(took)-1))].Round(time.Microsecond) }
		fmt.Printf("LAT small pass %d: n %d sum %v p50 %v p95 %v p99 %v max %v\n", pass, len(took), sum.Round(time.Millisecond), at(.5), at(.95), at(.99), at(1))
	}
	request, _ := json.Marshal(map[string]string{"op": "read", "markdown": big.String()})
	fmt.Printf("LAT big %d bytes:", big.Len())
	for range 15 {
		fmt.Printf(" %v", ask(string(request)).Round(time.Millisecond))
	}
	fmt.Println()
}

G


cat > "$E/worst_trial_test.go" <<'G'
//go:build editorengine

package editorengine

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/editorengine/bundle"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func filler(size int) string {
	if size < 1 {
		return ""
	}
	return strings.Repeat("words of text ", size/14+1)[:size-1] + "x"
}

var worstKinds = map[string]func(at int, fill string) string{
	"marks":      func(at int, fill string) string { return fmt.Sprintf("**a%s** *b* `c` ~~d~~\n\n", fill) },
	"marksone":   func(at int, fill string) string { return fmt.Sprintf("**a%s** *b* `c` ", fill) },
	"links":      func(at int, fill string) string { return fmt.Sprintf("[a%s](https://e.co/%d)\n\n", fill, at) },
	"linksone":   func(at int, fill string) string { return fmt.Sprintf("[a%s](/%d) ", fill, at) },
	"items":      func(at int, fill string) string { return fmt.Sprintf("- a%s\n", fill) },
	"nested":     func(at int, fill string) string { return fmt.Sprintf("%s- a%s\n", strings.Repeat("  ", at%8), fill) },
	"cells":      func(at int, fill string) string { row := fmt.Sprintf("| a%s | b | c | d | e | f | g | h |\n", fill); if at == 0 { return row + "| - | - | - | - | - | - | - | - |\n" }; return row },
	"tables":     func(at int, fill string) string { return fmt.Sprintf("| a%s | b |\n| - | - |\n| c | d |\n\n", fill) },
	"paragraphs": func(at int, fill string) string { return fmt.Sprintf("a%s\n\n", fill) },
	"headings":   func(at int, fill string) string { return fmt.Sprintf("## a%s\n\n", fill) },
	"breaks":     func(at int, fill string) string { return fmt.Sprintf("a%s\\\n", fill) },
	"escapes":    func(at int, fill string) string { return fmt.Sprintf("a%s\\*\\_\\[", fill) },
	"quotes":     func(at int, fill string) string { return fmt.Sprintf("> a%s\n\n", fill) },
	"code":       func(at int, fill string) string { return fmt.Sprintf("```\na%s\n```\n\n", fill) },
	"callouts":   func(at int, fill string) string { return fmt.Sprintf(":::callout{}\na%s\n:::\n\n", fill) },
	"plain":      func(at int, fill string) string { return fill + " " },
	"mixed": func(at int, fill string) string {
		return fmt.Sprintf("## a%s\n\nThe **b** and [c](/%d) with `d` or *e*.\n\n- f\n- g **h**\n  - i\n\n| j | k |\n| --- | --- |\n| l | *m* |\n\n1. n\n2. o\n\n> p\n\n", fill, at)
	},
}

func worstText(kind string, share float64) (string, pmdoc.DocumentSize) {
	return worstTextOf(kind, float64(pmdoc.MaxDocumentBytes)*share, share*pmdoc.MaxDocumentElements)
}

func TestSix(t *testing.T) {
	kind := os.Getenv("SIX")
	if kind == "" {
		t.Skip()
	}
	kilobytes, err := strconv.Atoi(os.Getenv("KB"))
	if err != nil {
		t.Fatal(err)
	}
	text, size := worstTextOf(kind, float64(kilobytes<<10), pmdoc.MaxDocumentElements)
	ids := make([]string, size.Elements+64)
	for at := range ids {
		ids[at] = fmt.Sprintf("b-%08d-0000-4000-8000-%012d", at, at)
	}
	ask := func(op string, request any) string {
		engine, err := New(Config{Instances: 6, CPULimit: 5 * time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		defer engine.Close()
		if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		answers, failures := ofEveryInstance(engine, string(body))
		good, ends := "", map[string]int{}
		for index, answer := range answers {
			switch {
			case failures[index] != nil:
				ends[failures[index].Error()]++
			case strings.HasPrefix(answer, `{"error"`):
				ends[fmt.Sprintf("%.120s", answer)]++
			default:
				good, ends["ok"] = answer, ends["ok"]+1
			}
		}
		fmt.Printf("SIX %-10s %-5s KB %d bytes %d elements %d answer %d took %v %v\n", kind, op, kilobytes, size.Bytes, size.Elements, len(good), time.Since(began).Round(time.Millisecond), ends)
		return good
	}
	if given := ask("read", map[string]any{"op": "read", "markdown": text, "ids": ids}); given != "" {
		var read struct{ Doc json.RawMessage }
		if err := json.Unmarshal([]byte(given), &read); err != nil {
			t.Fatal(err)
		}
		fmt.Println("SIXWRITE")
		ask("write", map[string]any{"op": "write", "doc": read.Doc})
	}
}

var greedyInputs = []string{"*", "_", "`", "[", "]", "|", "&", "<", "\\", "\n", "a\n", "a\n\n", "- a\n", "- ", "# a\n", "> ", "1. a\n", "| a ", "~", ":", "!", "\t", "https://a.co ", "a*b ", "a  \n", ":::", "\u00e9", "x"}

func TestSeven(t *testing.T) {
	act := os.Getenv("SEVEN")
	if act == "" {
		t.Skip()
	}
	heaps.bytes = 1 << 40
	engines := []*Engine{}
	for _, config := range []Config{{Instances: 6}, {Instances: 1, HeapLimit: 1 << 30}} {
		engine, err := newEngine(config, bundle.Code+peakCode, nil, 2)
		if err != nil {
			t.Fatal(err)
		}
		if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
			t.Fatal(err)
		}
		if err := engine.Warm(t.Context()); err != nil {
			t.Fatal(err)
		}
		engines = append(engines, engine)
	}
	began := time.Now()
	var calls sync.WaitGroup
	ends := make([][]error, len(engines))
	for index, engine := range engines {
		calls.Go(func() { _, ends[index] = ofEveryInstance(engine, act) })
	}
	calls.Wait()
	fmt.Printf("SEVEN %q took %v small %v large %v\n", act, time.Since(began).Round(time.Millisecond), ends[0], ends[1])
	for _, engine := range engines {
		everyInstanceStillAnswers(t, engine)
	}
}

func TestSizeOfTheOlderText(t *testing.T) {
	if os.Getenv("OLDER") == "" {
		t.Skip()
	}
	for _, size := range []int{100000, 300000, 1000000} {
		text := olderText(size)
		fmt.Printf("OLDER %d bytes: %+v, and the most are %d bytes and %d elements\n", size, pmdoc.MeasureDocument(text), pmdoc.MaxDocumentBytes, pmdoc.MaxDocumentElements)
	}
}

func olderText(size int) string {
	words := strings.Fields("the server reads each document and writes it again as plain text with its marks lists tables and links kept in order so that two readers see one answer")
		var text strings.Builder
		for at := 0; text.Len() < size; at++ {
			w := func(n int) string { return words[(at*7+n*3)%len(words)] }
			fmt.Fprintf(&text, "## %s %s %d\n\nThe %s **%s %s** and [%s](https://example.com/%d) with `%s` or *%s*.\n%s %s %s %s.\n\n- %s %s\n- %s **%s**\n  - %s\n\n| %s | %s |\n| --- | --- |\n| %s | %d |\n| *%s* | %s |\n\n1. %s\n2. %s\n\n> %s %s %s\n\n", w(1), w(2), at, w(3), w(4), w(5), w(6), at, w(7), w(8), w(9), w(10), w(11), w(12), w(13), w(14), w(15), w(16), w(17), w(18), w(19), w(20), at, w(21), w(22), w(23), w(24), w(25), w(26), w(27))
		}
	return text.String()
}

func TestGreedy(t *testing.T) {
	op := os.Getenv("GREEDY")
	if op == "" {
		t.Skip()
	}
	number := func(name string) int {
		value, err := strconv.Atoi(os.Getenv(name))
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	input, megabytes, instances := greedyInputs[number("AT")], number("MB"), number("N")
	heaps.bytes = 1 << 40
	engine, err := New(Config{Instances: instances, HeapLimit: uint64(number("HEAP")) << 20, CPULimit: 10 * time.Second, RequestLimit: 64 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat(input, megabytes<<20/len(input))
	request := map[string]any{"op": "read", "markdown": text, "ids": []string{"b-1", "b-2", "b-3"}}
	if op == "write" {
		answer, err := engine.Call(t.Context(), []byte(`{"op":"read","markdown":"xyzzy","ids":["b-1","b-2","b-3"]}`))
		if err != nil {
			t.Fatal(err)
		}
		var read struct{ Doc json.RawMessage }
		if err := json.Unmarshal([]byte(answer), &read); err != nil {
			t.Fatal(err)
		}
		quoted, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		request = map[string]any{"op": "write", "doc": json.RawMessage(strings.Replace(string(read.Doc), `"xyzzy"`, string(quoted), 1))}
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("GREEDYNOW")
	began := time.Now()
	answers, failures := ofEveryInstance(engine, string(body))
	ends := map[string]int{}
	for index, answer := range answers {
		switch {
		case failures[index] != nil:
			ends[failures[index].Error()]++
		case strings.HasPrefix(answer, `{"error"`):
			ends[fmt.Sprintf("%.100s", answer)]++
		default:
			ends["ok"]++
		}
	}
	fmt.Printf("GREEDY %-5s %-16q MB %d request %d in %d took %v %v\n", op, input, megabytes, len(body), instances, time.Since(began).Round(time.Millisecond), ends)
}

func worstTextOf(kind string, most, elements float64) (string, pmdoc.DocumentSize) {
	unit := worstKinds[kind]
	build := func(n int, fill string) string {
		var text strings.Builder
		for at := range n {
			text.WriteString(unit(at, fill))
		}
		return text.String()
	}
	each := float64(pmdoc.MeasureDocument(build(2000, "")).Elements) / 2000
	n := int(elements / max(each, 0.01))
	length := float64(len(build(2000, ""))) / 2000
	fill := ""
	if kind == "plain" {
		fill, n = filler(13), int(most/14)
	} else if float64(n)*length > most {
		n = int(most / length)
	} else {
		fill = filler(int(most/float64(n) - length))
	}
	for {
		text := build(n, fill)
		size := pmdoc.MeasureDocument(text)
		if float64(size.Bytes) <= most && size.Counted && float64(size.Elements) <= elements {
			return text, size
		}
		n -= n/100 + 1
	}
}

func TestWorst(t *testing.T) {
	kind := os.Getenv("WORST")
	if kind == "" {
		t.Skip()
	}
	heaps.bytes = 1 << 40
	limit := uint64(1 << 30)
	shares := []float64{1}
	if os.Getenv("SMALL") != "" {
		limit, shares = DefaultHeapLimit, []float64{0.1, 0.15, 0.2, 0.25, 0.3, 0.35, 0.4, 0.5, 0.6, 0.7, 0.8, 0.9, 1}
	}
	ids := make([]string, 70000)
	for at := range ids {
		ids[at] = fmt.Sprintf("b-%08d-0000-4000-8000-%012d", at, at)
	}
	failed := map[string]bool{}
	for _, share := range shares {
		text, size := worstText(kind, share)
		ask := func(op string, request any) string {
			if failed[op] {
				return ""
			}
			engine, err := New(Config{Instances: 1, HeapLimit: limit, CPULimit: 5 * time.Minute, RequestLimit: 64 << 20})
			if err != nil {
				t.Fatal(err)
			}
			defer engine.Close()
			if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(request)
			began := time.Now()
			answer, err := engine.Call(t.Context(), body)
			end := "ok"
			if err != nil {
				end = err.Error()
			} else if strings.HasPrefix(answer, `{"error"`) {
				end = fmt.Sprintf("%.160s", answer)
			}
			failed[op] = end != "ok"
			fmt.Printf("WORST %-10s %-5s share %.2f bytes %d elements %d request %d answer %d took %v %s\n", kind, op, share, size.Bytes, size.Elements, len(body), len(answer), time.Since(began).Round(time.Millisecond), end)
			return answer
		}
		if given := ask("read", map[string]any{"op": "read", "markdown": text, "ids": ids}); given != "" && !failed["read"] {
			var read struct{ Doc json.RawMessage }
			if err := json.Unmarshal([]byte(given), &read); err != nil {
				t.Fatal(err)
			}
			ask("write", map[string]any{"op": "write", "doc": read.Doc})
		}
	}
}
G
grep -n SetFlags "$E/instance.go"
(cd "$root/packages/envoy" && go test -c -tags editorengine -o "$T/any.test" ./internal/dispatch/editorengine)
cd "$E"
B="--no-concurrent-recompilation --no-concurrent-osr"

declare -A F=(
 [default]="--concurrent-osr"
 [noTF]="--no-turbofan"
 [B]="--no-turbofan --no-maglev-inlining"
 [A]="--no-turboshaft-loop-unrolling --no-turbo-inline-array-builtins --no-maglev-inlining"
 [A-arr]="--no-turboshaft-loop-unrolling --no-maglev-inlining"
 [A-inl]="--no-turboshaft-loop-unrolling --no-turbo-inline-array-builtins"
 [A-unr]="--no-turbo-inline-array-builtins --no-maglev-inlining"
)
V="default noTF B A A-arr A-inl A-unr"
measure() {
  local v=$1 act=$2 out=$T/peak.out status=0 peaks
  ACT=$act V8FLAGS="${F[$v]} --trace-gc" timeout 90 "$T/any.test" -test.v -test.timeout 80s -test.run '^TestPeak$' > "$out" 2>&1 || status=$?
  peaks=$(awk 'match($0,/^ *\[[0-9]+:0x[0-9a-f]+\]/){id=substr($0,RSTART,RLENGTH); if (match($0,/-> [0-9.]+ \([0-9.]+\)/)) {v=substr($0,RSTART,RLENGTH); sub(/.*\(/,"",v); if (v+0>p[id]) p[id]=v+0}} END{for(i in p){s+=p[i]; printf "%d ",p[i]} printf "= %d",s}' "$out")
  printf 'PEAK %-14s %-28s exit=%s %s | MB %s | %s at the limit; %s | %s\n' "$v" "$act" "$status" "$(grep -o 'TOOK.*' "$out" || true)" "$peaks" "$(grep -c 'RESULT.*passed its memory limit' "$out" || true)" "$(grep -o 'RESULT.*' "$out" | grep -v 'memory limit' | head -1 || true)" "$(grep -o 'Fatal JavaScript.*\|VmHWM.*' "$out" | tr -s ' \t' ' ' | sort | uniq -c | tr '\n' ' ' || true)"
}

set +e +o pipefail
greedy() {
  for op in write read; do for at in $(seq 0 27); do
    GREEDY=$op AT=$at MB=$1 N=$2 HEAP=$3 V8FLAGS="${F[B]} --trace-gc" timeout 100 "$T/any.test" -test.v -test.timeout 90s -test.run '^TestGreedy$' > "$T/greedy.out" 2>&1 || echo "GREEDY $op $at $1 exit $?"
    line=$(grep -o 'GREEDY .*\|panic:.*\|Fatal.*\|[a-z_]*_trial_test.go.*' "$T/greedy.out" | cut -c1-210 | sed -n 1,2p)
    echo "$line | MB $(awk 'match($0,/^ *\[[0-9]+:0x[0-9a-f]+\]/){id=substr($0,RSTART,RLENGTH); if (match($0,/-> [0-9.]+ \([0-9.]+\)/)) {v=substr($0,RSTART,RLENGTH); sub(/.*\(/,"",v); if (v+0>p[id]) p[id]=v+0}} END{for(i in p){s+=p[i]; if (p[i]>m) m=p[i]} printf "most %d all %d",m,s}' "$T/greedy.out")"
  done; done
}
N="--allow-natives-syntax"
F=([B]="--no-turbofan --no-maglev-inlining" [B2]="--no-turbofan --no-maglev-inlining --no-concurrent-recompilation --no-concurrent-osr" [B+n]="--no-turbofan --no-maglev-inlining $N" [B2+n]="--no-turbofan --no-maglev-inlining --no-concurrent-recompilation --no-concurrent-osr $N")
OLDER=1 "$T/any.test" -test.v -test.run '^TestSizeOfTheOlderText$' 2>&1 | grep '^OLDER'
echo "== whole texts of 1 MB and blocks of 700 KB in six small instances"
for kb in 1024 700; do for kind in mixed marks marksone links linksone items nested cells tables paragraphs headings breaks escapes quotes code callouts plain; do
  SIX=$kind KB=$kb V8FLAGS="${F[B]} --trace-gc" timeout 300 "$T/any.test" -test.v -test.timeout 290s -test.run '^TestSix$' > "$T/six.out" 2>&1 || echo "SIX $kind $kb exit $?"
  grep -o 'SIX .*\|panic.*\|Fatal.*\|[a-z_]*_trial_test.go.*' "$T/six.out" | cut -c1-300
  echo "SIXPEAKS $kind $kb $(awk '/SIXWRITE/{w=1} match($0,/^ *\[[0-9]+:0x[0-9a-f]+\]/){id=substr($0,RSTART,RLENGTH); if (match($0,/-> [0-9.]+ \([0-9.]+\)/)) {v=substr($0,RSTART,RLENGTH); sub(/.*\(/,"",v); if (v+0>p[w+0]) p[w+0]=v+0}} END{printf "read %d write %d",p[0],p[1]}' "$T/six.out")"
done; done
echo "== seven runaway calls at once"
for round in 1 2; do for act in list pushes double nested objects onebig "over each 20000 2000000" "over bigs 20000 2000000"; do
  SEVEN=$act V8FLAGS="${F[B]} --trace-gc" timeout 100 "$T/any.test" -test.v -test.timeout 90s -test.run '^TestSeven$' > "$T/seven.out" 2>&1 || echo "SEVEN $act exit $?"
  echo "$(grep -o 'SEVEN .*\|panic:.*\|Fatal.*\|[a-z_]*_trial_test.go.*' "$T/seven.out" | sed 's/editorengine: the call //g' | cut -c1-260) | MB $(awk 'match($0,/^ *\[[0-9]+:0x[0-9a-f]+\]/){id=substr($0,RSTART,RLENGTH); if (match($0,/-> [0-9.]+ \([0-9.]+\)/)) {v=substr($0,RSTART,RLENGTH); sub(/.*\(/,"",v); if (v+0>p[id]) p[id]=v+0}} END{for(i in p){s+=p[i]; printf "%d ",p[i]} printf "= %d",s}' "$T/seven.out")"
done; done
echo "== greedy inputs of 8 MB in six small instances"
greedy 8 6 128
case none in aarch64)
echo "== a loop without calls in the call that starts its compile"
for round in 1 2 3; do for v in B+n; do measure "$v" "start bigs 200000"; measure "$v" "start lits 8000000"; done; done
echo "== endless loops without calls"
for v in B; do for act in big lit slice obj; do for size in s m n l p h; do measure "$v" "$act $size"; done; done; done
echo "== the same by warm-up calls alone"
for at in $(seq 396 440); do measure B "over bigs $at 200000"; done
echo "== the tests of the limits"
V8FLAGS="${F[B]}" timeout 900 "$T/any.test" -test.v -test.timeout 880s -test.count 20 -test.run '^TestEachLimitIsNeeded$' > "$T/limits" 2>&1 || true
grep -o -- '--- [A-Z]*: TestEachLimitIsNeeded/memory' "$T/limits" | sort | uniq -c | sed 's/^/LIMITS /'; grep -- '--- [A-Z]*: TestEachLimitIsNeeded/memory' "$T/limits" | grep -o '([0-9.]*s)' | tr '\n' ' ' | sed 's/^/LIMITS /'; echo
grep 'ends with' "$T/limits" | sort | uniq -c | sed 's/^/LIMITS /' || true
V8FLAGS="${F[B]}" timeout 600 "$T/any.test" -test.v -test.timeout 580s -test.count 3 > "$T/limits" 2>&1 || true
grep -- '^--- \|limits_test.go:[0-9]*: ' "$T/limits" | sed 's/ ([0-9.]*s)//' | sort | uniq -c | cut -c1-200 | sed 's/^/TESTS /'
for v in B2 B; do LATENCY=1 V8FLAGS="${F[$v]}" timeout 200 "$T/any.test" -test.v -test.timeout 180s -test.run '^TestLatency$' 2>&1 | grep LAT | sed "s/^/COST $v /" || true; done
echo "== holes"
for round in 1 2 3; do for act in "over each 20000 200000" "over each2 20000 200000" "over map 20000 200000" "over sort 20000 200000" "over find 20000 200000" "over reduce 20000 200000" "over some 20000 200000" "over filter 20000 200000" "over eachsmall 20000 8000000" "over setforeach 20000 200000" "over from 20000 200000" "over replace 20000 200000" "over forof 20000 200000" "over plain 20000 8000000" "over inner 20000 800000" "hot 20000 200000 1"; do measure B "$act"; done; done
for at in 100 400 500 1000 3000 6000; do for act in "over each $at 200000" "over sort $at 200000" "over find $at 200000"; do measure B "$act"; done; done
echo "== the full list"
for act in list list list double longfn hugefn map string objects calls pushes nested match split onebig oneflat "over mapstr 20000 8000000" "over maparr 20000 2000000"; do measure B "$act"; done
for at in 1 2 4 16 50 100 200 300 395 399 400 401 410 440 480 500 530 600 1000 1600 3000 16000 20000 40000; do measure B "hot $at 200000 1"; done
;; esac
echo "== greedy inputs of 16 MB in six small instances"
greedy 16 6 128
echo "== done"
