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
	"fmt"
	"os"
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
  dispatchEngine.call = (request) => (acts[request] ?? (() => call(request)))();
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
G
go test -c -tags editorengine -o "$T/engine.test" ./internal/dispatch/editorengine
cd "$E"
sync="--no-concurrent-recompilation --no-concurrent-osr"
measure() {
  name=$1 flags=$2 act=$3 out=$T/peak.out status=0
  ACT=$act V8FLAGS="--trace-gc $flags" timeout 90 "$T/engine.test" -test.v -test.timeout 80s -test.run '^TestPeak$' > "$out" 2>&1 || status=$?
  peaks=$(awk 'match($0,/^ *\[[0-9]+:0x[0-9a-f]+\]/){id=substr($0,RSTART,RLENGTH); if (match($0,/-> [0-9.]+ \([0-9.]+\)/)) {v=substr($0,RSTART,RLENGTH); sub(/.*\(/,"",v); if (v+0>p[id]) p[id]=v+0}} END{for(i in p){s+=p[i]; printf "%d ",p[i]} printf "= %d",s}' "$out")
  printf 'PEAK %-5s %-8s exit=%s %s | MB %s | %s | %s\n' "$name" "$act" "$status" "$(grep -o 'TOOK.*' "$out" || true)" "$peaks" "$(grep -c 'RESULT.*passed its memory limit' "$out" || true) ended at the limit; $(grep RESULT "$out" | grep -v 'memory limit' | head -1 || true)" "$(grep -o 'Fatal JavaScript.*\|VmHWM.*' "$out" | tr -s ' \t' ' ' | tr '\n' ' ' || true)"
}
for round in 1 2 3 4; do measure async "" list; measure sync "$sync" list; done
for act in double longfn map string objects calls match split onebig oneflat; do for round in 1 2; do measure async "" $act; measure sync "$sync" $act; done; done
echo "== why: the first stop request, and what V8 compiles then"
ACT=list V8FLAGS="--trace-opt --trace-osr --trace-gc" timeout 90 "$T/engine.test" -test.v -test.timeout 80s -test.run '^TestPeak$' > "$T/why.out" 2>&1 || true
grep -n "acts.list\|<JSFunction list\|Mark-Compact" "$T/why.out" | cut -c1-260 | head -80 || true
echo "== speed"
for round in 1 2 3; do for f in "" "$sync"; do V8FLAGS="$f" timeout 200 "$T/engine.test" -test.v -test.timeout 180s -test.run '^(TestV8AnswersTheFixturesAsBunDoes|TestTheEngineStartsAndAnswersItsFixedTextAsBunDoes)$' 2>&1 | grep -e '--- \|VmHWM' | sed "s/^/SPEED [$f] /"; done; done
