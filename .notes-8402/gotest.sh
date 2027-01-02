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
go vet -tags editorengine ./internal/dispatch/editorengine ./cmd/dispatch || true
go test -c -tags editorengine -o "$T/engine.test" ./internal/dispatch/editorengine
cd "$E"
status=0
/usr/bin/env time -v "$T/engine.test" -test.v -test.timeout 300s ${ENGINE_TEST_ARGS:-} 2>&1 || status=$?
cd "$root/packages/envoy"; go test -count=1 -run 'EditorsCode|InstancesFit|Setting' ./cmd/dispatch || status=$?
exit $status
