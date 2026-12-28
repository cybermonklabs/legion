#!/usr/bin/env bash
set -euo pipefail
root=/work/.tmp/cap-stack.X6LKC1GY
prior=$root/budget-handle.vktp3rzp
legion=/work/src/legion-wt/cap-stack-13379-sparse-X6LKC1GY
out=$(mktemp -d "$root/budget-handle-safe.XXXXXXXX")
printf 'Evidence: %s\n' "$out"
mkdir "$out/runfiles"
cp "$prior/runfiles/check" "$prior/runfiles/caps.tsv" "$out/runfiles/"
(cd "$root/budget-safe" && env GOWORK=off GOTOOLCHAIN=local GOTMPDIR="$root/gotmp" go build -o "$out/runfiles/caprunner" ./go/tools/bzltestutil/caprunner)
rc=0
env TEST_TMPDIR="$out" TEST_UNDECLARED_OUTPUTS_DIR="$out" XML_OUTPUT_FILE="$out/test.xml" \
  LEGION_CASE_CAP_TARGET=//fixture:budget_queue LEGION_CASE_CAPS=caps.tsv LEGION_CASE_CAP_CHECK=check \
  LEGION_GO_CASE_RUNFILES="$out/runfiles" LEGION_GO_CASE_ADAPTER=caprunner \
  bash "$legion/bazel/go/wrapper.sh" "$prior/probe.test" -test.parallel=2 -test.timeout=30s > "$out/wrapper.log" 2>&1 || rc=$?
[[ $rc == 1 ]] || { cat "$out/wrapper.log"; exit 1; }
grep -F '["TestParentHandleWait"] took ' "$out/wrapper.log"
shopt -s nullglob
records=("$out"/casecap/go-*.jsonl)
[[ ${#records[@]} == 1 ]] || { echo 'UNKNOWN: no unique case report'; exit 1; }
jq -ces 'if length == 2 and last == {complete:true} then .[0] | select(.case == "TestParentHandleWait" and .status == "pass" and (.wait // 0) == 0 and .seconds > 1.25) else empty end' "${records[0]}"
