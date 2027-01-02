set -euo pipefail
file=packages/envoy/docker/Dockerfile tests=./internal/dispatch/editorengine
build=(docker buildx build --load --provenance=false -f "$file" --build-arg LEGION_COMMIT="$GITHUB_SHA")
"${build[@]}" --target web -t engine-web .
"${build[@]}" --target build -t engine-build .
mkdir -p out/answers; chmod -R a+rwX out
docker run --rm -v "$PWD/packages/envoy/internal/dispatch/pmdoc/testdata:/texts:ro" -v "$PWD/out:/out" -w /repo/packages/proof-editor --entrypoint bun engine-web \
  scripts/engine-answers.ts --engine /engine/engine.js --out /out/answers/answers.json /texts/fixtures.json /texts/splices.json
compile() {
  docker run --rm -v "$PWD/out:/out" -v "$1:/engine:ro" -w /src --entrypoint sh engine-build -euc \
    "cp /engine/*.go $tests/; CGO_ENABLED=1 CC=zig-cc CXX=zig-c++ CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -nostdlib++ -lunwind' go test -c -tags editorengine,netgo,osusergo -o /out/$2 $tests; chmod a+rx /out/$2"
}
engine=$PWD/packages/envoy/internal/dispatch/editorengine
compile "$engine" engine.test
run() { docker run --rm --memory 24g -e GOMAXPROCS=9 -v "$PWD/out:/out:ro" -w /out --entrypoint "/out/$1" engine-trial -test.v -test.timeout 300s -test.skip '^TestWithoutALimit$' "${@:2}"; }
run engine.test
echo "== the negative control: a passed memory limit that the engine does not report"
git apply "$engine/faults/passed-memory-limit-not-reported.patch"
compile "$engine" fault.test
if run fault.test -test.run '^TestEveryInstancePassesItsMemoryLimitAtOneTime$/^parses$'; then
  echo "the test of the memory limit passes without the report"; exit 1
fi
