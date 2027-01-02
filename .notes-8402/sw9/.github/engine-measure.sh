set -euo pipefail; SET=${SET:-}
root=$PWD; A=$(uname -m); nproc; go version; bun --version
T=$(mktemp -d "$RUNNER_TEMP/engine.XXXX")
case $A in x86_64) S=3581863e3cbcfd0fce0efc682ce7e9e93da96668a977791d356a26d2a7e9b17a;; aarch64) S=a1546d5646eb184437918d6635ca6b762a0e889eac09cef720ee7a1ed3fe7795;; esac
(curl -fsSL --retry 3 -o "$T/zig.tar.xz" "https://ziglang.org/download/0.17.1/zig-$A-linux-0.17.1.tar.xz"
echo "$S  $T/zig.tar.xz" | sha256sum -c -
mkdir "$T/zig"; tar -xJf "$T/zig.tar.xz" -C "$T/zig" --strip-components=1) &
bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -2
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

sizes=$root/.github/sizes_test.go; cp "$sizes" "$E/sizes_test.go"
set +e +o pipefail
build() { (cd "$root/packages/envoy" && go test -c -tags editorengine -o "$T/$1.test" ./internal/dispatch/editorengine); }
cd "$E"; (cd "$root/packages/envoy" && go vet -tags editorengine ./internal/dispatch/editorengine) 2>&1 | tail -5
build any || exit 9
grep -m1 "model name\|CPU part" /proc/cpuinfo
if [ "$PART" = sizes ]; then
echo "== times"; lscpu | grep "Model name\|^CPU(s)"
if [ "$SET" = beside ]; then "$T/any.test" -test.timeout 4000s -test.run '^TestBeside$' 2>&1 | grep "^TIME\|FAIL\|panic\|_test.go"; exit; fi
if [ "$SET" = accepted ]; then "$T/any.test" -test.timeout 3000s -test.run '^TestAccepted$' 2>&1 | grep "^TIME\|FAIL\|panic\|_test.go"; exit; fi
cp bundle/engine.js "$T/new.js"
(cd "$root" && rm "patches/micromark-extension-gfm-strikethrough@2.1.0.patch" && cp -r .github/before/. . && bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1)
(cd "$root/packages/proof-editor" && bun scripts/build-engine-bundle.ts --out "$E/bundle/engine.js" && bun scripts/engine-answers.ts --engine "$E/bundle/engine.js" --out "$E/bundle/start.json"); cmp bundle/engine.js "$T/new.js" | head -1
build before || exit 9
for round in ${ROUNDS:-1 2 3}; do for v in ${SIDES:-before any}; do echo "== $v, round $round"; "$T/$v.test" -test.timeout 3000s -test.run "^${TEST:-TestTimes}$" 2>&1 | grep "^TIME\|FAIL\|panic\|_test.go"; done; done
exit
fi
echo "== large, 20 rounds"
for round in $(seq 1 20); do "$T/any.test" -test.v -test.timeout 60s -test.run '^TestASmallCallDoesNotWaitForLargeOnes$|^TestALargeCallThatWaitsEndsWithTheEngine$|^TestACallThatPanicsGivesItsInstanceAndItsPlaceBack$' > "$T/o" 2>&1; echo "LARGE exit $? $(grep -o 'large_test.go:[0-9]*: .*\|^panic.*\|^SIG[A-Z]*' "$T/o" | sort -u | cut -c1-150 | tr '\n' ' ')"; done | sort | uniq -c
grep -- '--- ' "$T/o"
cp engine_v8.go "$T/keep.go"; sed -i 's#max(1, config.Instances/2)#config.Instances#' engine_v8.go; cmp -s engine_v8.go "$T/keep.go" && echo "no fault made"; build fault; cp "$T/keep.go" engine_v8.go
for round in $(seq 1 20); do "$T/fault.test" -test.v -test.timeout 60s -test.run '^TestASmallCallDoesNotWaitForLargeOnes$' > "$T/o" 2>&1; echo "FAULT exit $? $(grep -o 'large_test.go:[0-9]*: .*\|^panic.*' "$T/o" | sort -u | cut -c1-150 | tr '\n' ' ')"; done | sort | uniq -c
echo "== the whole package on 4 processors"
taskset -c 0-3 env GOMAXPROCS=4 "$T/any.test" -test.v -test.timeout 170s -test.skip '^TestWithoutALimit$|^TestSizes$|^TestEscapes$' > "$T/all.out" 2>&1; echo "ALL exit $?"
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
