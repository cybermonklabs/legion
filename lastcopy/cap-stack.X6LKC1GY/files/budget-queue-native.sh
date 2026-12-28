#!/usr/bin/env bash
set -euo pipefail
root=/work/.tmp/cap-stack.X6LKC1GY
legion=/work/src/legion-wt/cap-stack-13379-sparse-X6LKC1GY
scratch=$(mktemp -d "$root/budget-queue.XXXXXXXX")
export GOWORK=off GOTOOLCHAIN=local GOTMPDIR=$root/gotmp
printf 'Evidence: %s\n' "$scratch"
mkdir -p "$scratch/envoy" "$scratch/probe" "$scratch/runfiles"
git -C "$legion" archive 0a4601dd2ebbf89c69ef628c6d7b8b1f5104494f packages/envoy/testwait | tar -x -C "$scratch/envoy" --strip-components=2
(cd "$scratch/envoy" && go mod init github.com/sjawhar/envoy)
cp "$root/budget-queue-probe_test.go" "$scratch/probe/"
(cd "$scratch/probe" && go mod init budgetqueue && go mod edit -require=github.com/sjawhar/envoy@v0.0.0 -replace=github.com/sjawhar/envoy="$scratch/envoy" && go test -c -o "$scratch/probe.test" .)
(cd "$legion/bazel/casecap" && env GO111MODULE=off go build -o "$scratch/runfiles/check" .)
printf '["TestBudgetWithQueuedChild"]\t1\n' > "$scratch/runfiles/caps.tsv"
run() {
  local name=$1 source=$2 expected=$3 rc=0
  local out=$scratch/$name
  mkdir "$out"
  (cd "$source" && go build -o "$scratch/runfiles/$name" ./go/tools/bzltestutil/caprunner)
  env TEST_TMPDIR="$out" TEST_UNDECLARED_OUTPUTS_DIR="$out" XML_OUTPUT_FILE="$out/test.xml" \
    LEGION_CASE_CAP_TARGET=//fixture:budget_queue LEGION_CASE_CAPS=caps.tsv LEGION_CASE_CAP_CHECK=check \
    LEGION_GO_CASE_RUNFILES="$scratch/runfiles" LEGION_GO_CASE_ADAPTER="$name" \
    bash "$legion/bazel/go/wrapper.sh" "$scratch/probe.test" -test.parallel=2 -test.timeout=30s > "$out/wrapper.log" 2>&1 || rc=$?
  printf '%s expected exit=%s actual exit=%s\n' "$name" "$expected" "$rc"
  if [[ $rc != "$expected" ]]; then cat "$out/wrapper.log"; return 1; fi
  if [[ $expected != 0 ]]; then grep -F '["TestBudgetWithQueuedChild"] took ' "$out/wrapper.log"; fi
  shopt -s nullglob
  local records=("$out"/casecap/go-*.jsonl)
  [[ ${#records[@]} == 1 ]] || { echo 'UNKNOWN: no unique case report'; return 1; }
  jq -ces --arg expected "$expected" '
    if length == 3 and last == {complete:true} then
      .[] | select(.case == "TestBudgetWithQueuedChild" and .status == "pass" and .wait > 1)
      | . + {own: (.seconds - .wait)}
      | select(if $expected == "1" then .own > 1 else .own > 0.1 and .own < 0.5 end)
    else empty end
  ' "${records[0]}"
  grep -F 'external slot wait:' "$out/wrapper.log"
}
run before /work/.tmp/cap-dispatch.HLROZbl7/sources/generate 1
run after "$root/budget-v2" 0
