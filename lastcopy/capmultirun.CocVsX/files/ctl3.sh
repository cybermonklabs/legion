#!/bin/sh
# ctl3.sh <test binary> <label> [test args...]: one wrapper.sh run on the rules_go test-main path
# (GO_TEST_WRAP=1, framing by environment), with the real checker and the default cap.
set -u
S=/work/.tmp/capmultirun.CocVsX
bin=$1 label=$2
shift 2
work=$(mktemp -d "$S/ctl.$label.XXXXXX")
mkdir -p "$work/runfiles" "$work/out"
cp "$S/bin/check" "$work/runfiles/check"
start=$(date +%s.%N)
cd "${CTL_CWD:-$work}"
LEGION_CASE_CAP_TARGET="//plant:$label" LEGION_CASE_CAPS=default LEGION_CASE_CAP_CHECK=check \
  LEGION_GO_CASE_RUNFILES="$work/runfiles" TEST_UNDECLARED_OUTPUTS_DIR="$work/out" TEST_TMPDIR="$work" \
  XML_OUTPUT_FILE="$work/out/test.xml" \
  sh "${CTL_WRAPPER:-/work/src/legion-wt/case-cap-reexec/bazel/go/wrapper.sh}" "$bin" "$@" > "$work/log" 2>&1
status=$?
end=$(date +%s.%N)
echo "== $label: wrapper exit $status in $(echo "$end - $start" | bc) s; work $work"
grep -E 'case cap|took|cap instrumentation|helper' "$work/log" | sed 's/^/   log: /'
for r in "$work"/out/casecap/*.jsonl; do [ -e "$r" ] && sed 's/^/   record: /' "$r"; done
exit 0
