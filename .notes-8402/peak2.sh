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
    "map": () => { const held = new Map(); for (let at = 0; ; at++) held.set(at, [at]); },
    "string": () => { const held = []; for (let at = 0; ; at++) held.push("x".repeat(4000) + at); },
    "objects": () => { const held = []; for (let at = 0; ; at++) held.push({ at, next: held[at - 1], list: [at, at] }); },
    "calls": () => { const held = []; const add = (n) => { held.push({ n, list: [n] }); }; for (let at = 0; ; at++) add(at); },
    "match": () => ("ab".repeat(8e6)).match(/ab/g).length + "",
    "split": () => ("ab ".repeat(5.5e6)).split(" ").length + "",
    "onebig": () => Array(60e6).fill(0).length + "",
    "oneflat": () => { const s = "xy".repeat(1.4e8); return s.charCodeAt(7) + "" + /z/.test(s); },
  };
  const hot = (times) => {
    const fill = new Function("n", "const held = []; for (let at = 0; at < n; at++) held.push(Array(1000).fill(at)); return held.length;");
    for (let at = 0; at < times; at++) fill(1);
    return fill(200000) + "";
  };
  dispatchEngine.call = (request) => request.startsWith("hot ") ? hot(Number(request.slice(4))) : (acts[request] ?? (() => call(request)))();
}`

func TestPeak(t *testing.T) {
	act := os.Getenv("ACT")
	if act == "" {
		t.Skip()
	}
	engine, err := newEngine(Config{Instances: 6}, bundle.Code+peakCode, nil, 2)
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

cp "$E/instance.go" "$T/instance.go"
variant() {
  cp "$T/instance.go" "$E/instance.go"
  case $1 in
    none) sed -i 's/v8.SetFlags("--no-concurrent-recompilation", "--no-concurrent-osr")/v8.SetFlags("--concurrent-osr")/' "$E/instance.go";;
    osr) sed -i 's/v8.SetFlags("--no-concurrent-recompilation", "--no-concurrent-osr")/v8.SetFlags("--no-concurrent-osr")/' "$E/instance.go";;
    recomp) sed -i 's/v8.SetFlags("--no-concurrent-recompilation", "--no-concurrent-osr")/v8.SetFlags("--no-concurrent-recompilation")/' "$E/instance.go";;
  esac
  grep -n 'v8.SetFlags' "$E/instance.go"
  (cd "$root/packages/envoy" && go test -c -tags editorengine -o "$T/$1.test" ./internal/dispatch/editorengine)
}
for v in both none osr recomp; do variant $v; done
cp "$T/instance.go" "$E/instance.go"
cd "$E"
echo "== the package's own tests"
for round in 1 2 3 4; do timeout 300 "$T/both.test" -test.v -test.timeout 280s > "$T/own.out" 2>&1 && echo "OWN $round ok" || echo "OWN $round FAILED"; grep -e '^ *--- \|_test.go:[0-9]*:\|VmHWM\|Fatal Java' "$T/own.out" | cut -c1-260 | sed "s/^/OWN $round /"; done
echo "== the same tests without the background switch off"
for v in none osr recomp; do for round in 1 2; do timeout 100 "$T/$v.test" -test.v -test.timeout 90s -test.run '^TestAHeapStaysInItsRoomUntilItsCallEnds$' 2>&1 | grep -e '^ *--- \|_test.go:[0-9]*:\|Fatal Java' | cut -c1-200 | sed "s/^/ONE $v $round /" || true; done; done
measure() {
  v=$1 act=$2 out=$T/peak.out status=0
  ACT=$act V8FLAGS="--trace-gc" timeout 90 "$T/$v.test" -test.v -test.timeout 80s -test.run '^TestPeak$' > "$out" 2>&1 || status=$?
  peaks=$(awk 'match($0,/^ *\[[0-9]+:0x[0-9a-f]+\]/){id=substr($0,RSTART,RLENGTH); if (match($0,/-> [0-9.]+ \([0-9.]+\)/)) {v=substr($0,RSTART,RLENGTH); sub(/.*\(/,"",v); if (v+0>p[id]) p[id]=v+0}} END{for(i in p){s+=p[i]; printf "%d ",p[i]} printf "= %d",s}' "$out")
  printf 'PEAK %-6s %-9s exit=%s %s | MB %s | %s at the limit; %s | %s\n' "$v" "$act" "$status" "$(grep -o 'TOOK.*' "$out" || true)" "$peaks" "$(grep -c 'RESULT.*passed its memory limit' "$out" || true)" "$(grep -o 'RESULT.*' "$out" | grep -v 'memory limit' | head -1 || true)" "$(grep -o 'Fatal JavaScript.*\|VmHWM.*' "$out" | tr -s ' \t' ' ' | sort | uniq -c | tr '\n' ' ' || true)"
}
for round in 1 2 3; do for v in both osr recomp; do measure $v list; done; done
for k in 1 8 100 395 399 400 401 405 450 499 500 501 600 1000 2999 3000 3001 3500 20000; do for v in both osr recomp none; do measure $v "hot $k"; done; done
for act in double longfn map string objects calls match split onebig oneflat; do measure both $act; done
echo "== cost"
for round in 1 2; do for v in both none osr recomp; do LATENCY=1 timeout 200 "$T/$v.test" -test.v -test.timeout 180s -test.run '^TestLatency$' 2>&1 | grep LAT | sed "s/^/COST $v /"; done; done
