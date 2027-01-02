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

base64 -d <<'TARB' | tar -xzf - -C "$E"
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
8AAA
TARB

set +e +o pipefail
build() { (cd "$root/packages/envoy" && go test -c -tags editorengine -o "$T/$1.test" ./internal/dispatch/editorengine); }
cd "$E"; (cd "$root/packages/envoy" && go vet -tags editorengine ./internal/dispatch/editorengine) 2>&1 | tail -5
build any || exit 9
grep -m1 "model name\|CPU part" /proc/cpuinfo
echo "== large, 20 rounds"
for round in $(seq 1 20); do "$T/any.test" -test.v -test.timeout 60s -test.run '^TestASmallCallDoesNotWaitForLargeOnes$|^TestALargeCallThatWaitsEndsWithTheEngine$|^TestACallThatPanicsGivesItsInstanceAndItsPlaceBack$' > "$T/o" 2>&1; echo "LARGE exit $? $(grep -o 'large_test.go:[0-9]*: .*\|^panic.*\|^SIG[A-Z]*' "$T/o" | sort -u | cut -c1-150 | tr '\n' ' ')"; done | sort | uniq -c
grep -- '--- ' "$T/o"
cp engine_v8.go "$T/keep.go"; sed -i 's#max(1, config.Instances/2)#config.Instances#' engine_v8.go; cmp -s engine_v8.go "$T/keep.go" && echo "no fault made"; build fault; cp "$T/keep.go" engine_v8.go
for round in $(seq 1 20); do "$T/fault.test" -test.v -test.timeout 60s -test.run '^TestASmallCallDoesNotWaitForLargeOnes$' > "$T/o" 2>&1; echo "FAULT exit $? $(grep -o 'large_test.go:[0-9]*: .*\|^panic.*' "$T/o" | sort -u | cut -c1-150 | tr '\n' ' ')"; done | sort | uniq -c
echo "== sizes"
SIZES_TEXT=$root/packages/envoy/ARCHITECTURE.md "$T/any.test" -test.timeout 1500s -test.run '^TestSizes$' 2>&1 | grep "^SIZE\|FAIL\|panic\|sizes_test"
echo "== the whole package on 4 processors"
taskset -c 0-3 env GOMAXPROCS=4 "$T/any.test" -test.v -test.timeout 170s -test.skip '^TestWithoutALimit$|^TestSizes$' > "$T/all.out" 2>&1; echo "ALL exit $?"
grep -- '^--- [A-Z]*: \|_test.go:[0-9]*: \|^panic' "$T/all.out" | grep -v 'without its limit' | cut -c1-200
cp instance.go "$T/instance.go"
for v in both turbofan-on maglev-inlining-on; do
  cp "$T/instance.go" instance.go; case $v in turbofan-on) sed -i 's/"--no-turbofan", //' instance.go;; maglev-inlining-on) sed -i 's/, "--no-maglev-inlining"//' instance.go;; neither) sed -i 's/keepTheStopCheckOfEachLoop()$//' engine_v8.go;; esac
  build flag || { echo "FLAG $v does not build"; continue; }
  for act in '^TestAHeapStaysInItsRoomUntilItsCallEnds$/^a_list_of_800_MB$' '^TestAHeapStaysInItsRoomUntilItsCallEnds$/^a_list_of_800_MB_in_a_hot_forEach$' '^TestAHeapStaysInItsRoomUntilItsCallEnds$/^a_list_of_800_MB_in_a_hot_loop_that_calls_nothing$' '^TestAHeapStaysInItsRoomInTheCallThatStartsACompile$'; do
    for round in $(seq 1 12); do "$T/flag.test" -test.v -test.timeout 60s -test.run "$act" 2>&1 | grep -o 'holds [0-9]* MiB\|^PASS\|^panic\|Fatal [A-Za-z ]*\|answers "[^"]*", [^ ]*' | sort -u | tr '\n' ' '; echo; done | sort | uniq -c | sed "s#^#FLAG $v ${act//[\^\$]/} #"
  done
done
echo "== done"
