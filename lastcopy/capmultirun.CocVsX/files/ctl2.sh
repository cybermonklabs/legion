#!/bin/sh
# ctl2.sh <caprunner> <test binary> <label> <case> <cap seconds> [test args...]: one wrapper.sh --native
# run with the real checker and a one-row cap fragment.
set -u
S=/work/.tmp/capmultirun.CocVsX
runner=$1 bin=$2 label=$3 case=$4 cap=$5
shift 5
work=$(mktemp -d "$S/ctl.$label.XXXXXX")
mkdir -p "$work/runfiles" "$work/out"
cp "$S/bin/check" "$work/runfiles/check"
cp "$runner" "$work/runfiles/caprunner"
printf '["%s"]\t%s\n' "$case" "$cap" > "$work/runfiles/cap.tsv"
start=$(date +%s.%N)
LEGION_CASE_CAP_TARGET="//plant:$label" LEGION_CASE_CAPS=cap.tsv LEGION_CASE_CAP_CHECK=check \
  LEGION_GO_CASE_RUNFILES="$work/runfiles" TEST_UNDECLARED_OUTPUTS_DIR="$work/out" TEST_TMPDIR="$work" \
  sh /work/src/legion-wt/case-cap-multirun/bazel/go/wrapper.sh --native caprunner "$bin" "$@" > "$work/log" 2>&1
status=$?
end=$(date +%s.%N)
echo "== $label: wrapper exit $status in $(echo "$end - $start" | bc) s; work $work"
grep -E 'case cap|took|cap instrumentation' "$work/log" | sed 's/^/   log: /'
for r in "$work"/out/casecap/*.jsonl; do [ -e "$r" ] && sed 's/^/   record: /' "$r"; done
exit 0
