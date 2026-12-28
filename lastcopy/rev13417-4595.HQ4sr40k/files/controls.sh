#!/usr/bin/env bash
# controls.sh <variant: head|plant> <scenario: busy|idle|own62> <expected exit>
set -euo pipefail
root=/work/.tmp/rev13417-4595.HQ4sr40k
worktree=/work/src/legion-wt/cap-stack-13417-sparse-X6LKC1GY
variant=$1 scenario=$2 expected=$3
[[ $(git -C "$worktree" rev-parse HEAD) == 459594208370b26f5612a66b392cef2b341a69d7 ]]
rg=$root/rulesgo-$variant
out=$(mktemp -d "$root/run-$variant-$scenario.XXXXXXXX")
mkdir -p "$root/gotmp"
export GOTOOLCHAIN=local GOWORK=off GOTMPDIR=$root/gotmp
printf 'inputs: legion=%s rules_go=%s variant=%s scenario=%s out=%s\n' "$(git -C "$worktree" rev-parse HEAD)" "$rg" "$variant" "$scenario" "$out"
printf 'casecap.go sha256 %s\n' "$(sha256sum "$rg/go/tools/bzltestutil/casecap.go" | cut -d' ' -f1)"
mkdir -p "$out/envoy" "$out/runfiles" "$out/records" "$out/fx"
git -C "$worktree" archive HEAD packages/envoy/testwait | tar -x -C "$out/envoy" --strip-components=2
(cd "$out/envoy" && go mod init github.com/sjawhar/envoy >/dev/null 2>&1)
mkdir -p "$out/casecap" && git -C "$worktree" archive HEAD bazel/casecap/check.go | tar -x -C "$out/casecap" --strip-components=2
(cd "$out/casecap" && env GO111MODULE=off go build -o "$out/runfiles/check" .)
(cd "$rg" && go build -o "$out/runfiles/caprunner" ./go/tools/bzltestutil/caprunner)
cp /work/infra9347/reviews/rev13417-3d98dc47/q/queue_test.go "$out/fx/"
(cd "$out/fx" && env GO111MODULE=off go test -c -o "$out/probe.test" .)
caps=default
case $scenario in
  busy) caps=caps.tsv; printf '["TestCase"]\t1\n' > "$out/runfiles/caps.tsv"; export BUSY=1s; args=(-test.parallel 2);;
  idle) caps=caps.tsv; printf '["TestCase"]\t1\n' > "$out/runfiles/caps.tsv"; args=(-test.parallel 2);;
  own62) export LEAF=31s LEAVES=2; args=(-test.parallel 1 -test.run '^TestCase$');;
  *) exit 2;;
esac
actual=0
start=$(date -u +%s.%N)
env TEST_TMPDIR="$out" TEST_UNDECLARED_OUTPUTS_DIR="$out/records" XML_OUTPUT_FILE="$out/records/test.xml" \
  LEGION_CASE_CAP_TARGET=//q:q_test LEGION_CASE_CAPS="$caps" LEGION_CASE_CAP_CHECK=check \
  LEGION_GO_CASE_RUNFILES="$out/runfiles" LEGION_GO_CASE_ADAPTER=caprunner \
  bash "$worktree/bazel/go/wrapper.sh" "$out/probe.test" "${args[@]}" > "$out/wrapper.log" 2>&1 || actual=$?
end=$(date -u +%s.%N)
printf 'wrapper wall %.3f s; expected exit %s, got %s\n' "$(echo "$end - $start" | bc)" "$expected" "$actual"
grep -F -- '["TestCase"] took ' "$out/wrapper.log" || echo 'no cap refusal line in wrapper.log'
shopt -s nullglob
records=("$out"/records/casecap/go-*.jsonl)
if [[ ${#records[@]} != 1 ]]; then printf 'UNKNOWN: expected one case record, found %s\n' "${#records[@]}"; cat "$out/wrapper.log"; exit 1; fi
jq -c 'select(.case == "TestCase" or has("complete"))' "${records[0]}"
jq -es 'any(.[]; .case == "TestCase" and .status == "pass")' "${records[0]}" >/dev/null || { echo 'UNKNOWN: no passing TestCase row: the Go test itself did not pass'; exit 1; }
[[ $actual == "$expected" ]] || { cat "$out/wrapper.log"; exit 1; }
echo "RESULT: $variant/$scenario as expected (exit $actual)"
