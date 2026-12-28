#!/usr/bin/env bash
set -u
case_dir=/work/.tmp/review-lastseq.iH5rRKPu/case
runfiles=$case_dir/runfiles
name=$1
pattern=$2
out=$case_dir/out-$name
tmp=$case_dir/tmp-$name
mkdir -p "$out" "$tmp"
start=$(date -u +%s.%N)
env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$tmp" \
  TEST_SRCDIR="$runfiles" TEST_TMPDIR="$tmp" TEST_UNDECLARED_OUTPUTS_DIR="$out" \
  LEGION_CASE_CAPS=default \
  LEGION_CASE_CAP_TARGET=//packages/envoy/scripts:planted_go_case_test \
  LEGION_CASE_CAP_CHECK=check \
  LEGION_GO_CASE_ADAPTER=caprunner \
  sh "$runfiles/wrapper.sh" "$runfiles/planted.test" -test.run "$pattern" \
  > "$case_dir/$name.stdout" 2> "$case_dir/$name.stderr"
status=$?
end=$(date -u +%s.%N)
printf '%s\n' "$status" > "$case_dir/$name.exit"
printf '%s %s\n' "$start" "$end" > "$case_dir/$name.clock"
echo "$name exit=$status"
