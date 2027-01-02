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
  const bodies = {
    each: "const held = []; list.forEach((x) => { held.push(Array(1000).fill(x)); }); return held.length;",
    eachplain: "const held = []; list.forEach((x) => { held.push({ x, a: [x, x, x, x], b: [x, x, x, x] }); }); return held.length;",
    map: "return list.map((x) => Array(1000).fill(x)).length;",
    reduce: "return list.reduce((held, x) => { held.push(Array(1000).fill(x)); return held; }, []).length;",
    filter: "const held = []; list.filter((x) => { held.push(Array(1000).fill(x)); return false; }); return held.length;",
    some: "const held = []; list.some((x) => { held.push(Array(1000).fill(x)); return false; }); return held.length;",
    forof: "const held = []; for (const x of list) held.push(Array(1000).fill(x)); return held.length;",
    plain: "const held = []; for (let at = 0; at < list.length; at++) held.push({ at, a: [at, at, at, at], b: [at, at, at, at] }); return held.length;",
    inner: "const held = []; for (let at = 0; at < list.length; at++) { const one = []; for (let n = 0; n < 200; n++) one.push(n); held.push(one); } return held.length;",
  };
  const over = ([name, times, most]) => {
    const run = new Function("list", bodies[name]), one = [1], list = Array.from({ length: Number(most) }, (_, at) => at);
    for (let at = 0; at < Number(times); at++) run(one);
    return run(list) + "";
  };
  dispatchEngine.call = (request) => request.startsWith("hot ") ? hot(request.slice(4).split(" ").map(Number)) : request.startsWith("over ") ? over(request.slice(5).split(" ")) : (acts[request] ?? (() => call(request)))();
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


sed -i 's/v8.SetFlags("--no-turbofan")/v8.SetFlags("--concurrent-osr")/' "$E/instance.go"; grep -n SetFlags "$E/instance.go"
(cd "$root/packages/envoy" && go test -c -tags editorengine -o "$T/any.test" ./internal/dispatch/editorengine)
cd "$E"
B="--no-concurrent-recompilation --no-concurrent-osr"

declare -A F=(
 [default]="--concurrent-osr"
 [noTF]="--no-turbofan"
 [noTF+noinl]="--no-turbofan --no-maglev-inlining"
 [noUnroll]="--no-turboshaft-loop-unrolling"
 [noUnroll+noarr]="--no-turboshaft-loop-unrolling --no-turbo-inline-array-builtins --no-maglev-inlining"
 [noUnroll+noinl]="--no-turboshaft-loop-unrolling --no-turbo-inlining --no-maglev-inlining"
)
V="default noTF noTF+noinl noUnroll noUnroll+noarr noUnroll+noinl"
measure() {
  v=$1 act=$2 out=$T/peak.out status=0
  ACT=$act V8FLAGS="${F[$v]} --trace-gc" timeout 90 "$T/any.test" -test.v -test.timeout 80s -test.run '^TestPeak$' > "$out" 2>&1 || status=$?
  peaks=$(awk 'match($0,/^ *\[[0-9]+:0x[0-9a-f]+\]/){id=substr($0,RSTART,RLENGTH); if (match($0,/-> [0-9.]+ \([0-9.]+\)/)) {v=substr($0,RSTART,RLENGTH); sub(/.*\(/,"",v); if (v+0>p[id]) p[id]=v+0}} END{for(i in p){s+=p[i]; printf "%d ",p[i]} printf "= %d",s}' "$out")
  printf 'PEAK %-14s %-28s exit=%s %s | MB %s | %s at the limit; %s | %s\n' "$v" "$act" "$status" "$(grep -o 'TOOK.*' "$out" || true)" "$peaks" "$(grep -c 'RESULT.*passed its memory limit' "$out" || true)" "$(grep -o 'RESULT.*' "$out" | grep -v 'memory limit' | head -1 || true)" "$(grep -o 'Fatal JavaScript.*\|VmHWM.*' "$out" | tr -s ' \t' ' ' | sort | uniq -c | tr '\n' ' ' || true)"
}

echo "== maglev with turbofan off"
ONE=1 ACT=list V8FLAGS="--no-turbofan --trace-opt --trace-osr" timeout 90 "$T/any.test" -test.v -test.run '^TestPeak$' 2>&1 | grep -i maglev | grep -i osr | head -8 | cut -c1-220 | sed 's/^/OSR /' || true
echo "== holes"
for act in "over each 20000 200000" "over map 20000 200000" "over reduce 20000 200000" "over some 20000 200000" "over filter 20000 200000" "over eachplain 20000 3000000" "over forof 20000 200000" "over plain 20000 8000000" "over inner 20000 800000" "hot 20000 200000 1"; do for round in 1 2; do for v in $V; do measure "$v" "$act"; done; done; done
for act in "over each 1000 200000" "over each 3000 200000" "over map 1000 200000" "over map 3000 200000"; do for v in noTF noTF+noinl noUnroll noUnroll+noarr; do measure "$v" "$act"; done; done
echo "== long calls"
for round in 1 2 3; do for v in $V; do LONG=1 V8FLAGS="${F[$v]}" timeout 300 "$T/any.test" -test.v -test.timeout 280s -test.run '^TestLong$' 2>&1 | grep 'LONG\|FAIL\|panic' | sed "s/^/COST $v $round /" || true; done; done
echo "== small calls"
for round in 1 2; do for v in $V; do LATENCY=1 V8FLAGS="${F[$v]}" timeout 200 "$T/any.test" -test.v -test.timeout 180s -test.run '^TestLatency$' 2>&1 | grep LAT | sed "s/^/COST $v $round /" || true; done; done
echo "== the full list"
for v in noUnroll noUnroll+noarr noTF+noinl; do for act in list list list double longfn hugefn map string objects calls pushes nested onebig; do measure "$v" "$act"; done; for at in 1 2 4 16 50 200 300 395 399 400 401 410 440 480 500 530 600 1000 1600 3000 16000 40000; do measure "$v" "hot $at 200000 1"; done; done
