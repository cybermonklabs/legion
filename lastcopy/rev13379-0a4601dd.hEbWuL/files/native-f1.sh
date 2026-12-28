#!/usr/bin/env bash
set -euo pipefail
worktree=/work/src/legion-wt/cap-stack-13379-sparse-X6LKC1GY
variant=$1
expected=$2
root=/work/.tmp/rev13379-0a4601dd.hEbWuL
out=$(mktemp -d "$root/native-f1.XXXXXX")
export GOTOOLCHAIN=local GOWORK=off GOTMPDIR=$root/gotmp
printf 'inputs: legion=%s converter=%s out=%s\n' "$(git -C "$worktree" rev-parse HEAD)" "$variant" "$out"
mkdir -p "$out/envoy" "$out/runfiles" "$out/records" "$out/fx"
git -C "$worktree" archive HEAD packages/envoy/testwait | tar -x -C "$out/envoy" --strip-components=2
(cd "$out/envoy" && go mod init github.com/sjawhar/envoy >/dev/null 2>&1)
(cd "$worktree/bazel/casecap" && env GO111MODULE=off go build -o "$out/runfiles/check" .)
(cd "$variant" && go build -o "$out/runfiles/caprunner" ./go/tools/bzltestutil/caprunner)
cp "$root/f1-probe/f1_test.go" "$out/fx/"
(cd "$out/fx" && go mod init fx >/dev/null 2>&1 && go mod edit -require=github.com/sjawhar/envoy@v0.0.0 -replace=github.com/sjawhar/envoy="$out/envoy" && go test -c -o "$out/probe.test" .)
printf '["TestQueuedAfterSlotWait"]\t1\n' > "$out/runfiles/caps.tsv"
actual=0
env TEST_TMPDIR="$out" TEST_UNDECLARED_OUTPUTS_DIR="$out/records" XML_OUTPUT_FILE="$out/records/test.xml" \
  LEGION_CASE_CAP_TARGET=//fx:probe LEGION_CASE_CAPS=caps.tsv LEGION_CASE_CAP_CHECK=check \
  LEGION_GO_CASE_RUNFILES="$out/runfiles" LEGION_GO_CASE_ADAPTER=caprunner \
  bash "$worktree/bazel/go/wrapper.sh" "$out/probe.test" -test.parallel 2 > "$out/wrapper.log" 2>&1 || actual=$?
printf 'wrapper expected exit %s, got %s\n' "$expected" "$actual"
grep -F -e ' took ' -e 'framed' -e 'unfinished' "$out/wrapper.log" || true
shopt -s nullglob
records=("$out"/records/casecap/go-*.jsonl)
if [[ ${#records[@]} != 1 ]]; then printf 'UNKNOWN: expected one record, found %s\n' "${#records[@]}"; exit 1; fi
cat "${records[0]}"
jq -es 'any(.[]; .case == "TestQueuedAfterSlotWait" and .status == "pass")' "${records[0]}"
[[ $actual == "$expected" ]]
