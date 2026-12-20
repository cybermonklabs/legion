#!/usr/bin/env bash
# lean-compare.sh, the daily run's lean-compare job, over a stand-in Bazel whose query answers the
# run targets of a case and whose `run` prints each target's leancompare line and exits as the case
# says, so no Lean or Go builds:
#   pass       two cores, every target exits 0: the job passes, keeps each target's stdout and
#              stderr under its name, runs each core's two targets with LEANCOMPARE_OUTPUTS at
#              <outputs>/<target>, and runs a core's two at once: their runs overlap in time;
#   difference one target exits 1: the job fails, naming that core and target, and the other cores
#              still run;
#   none       the graph answers no target: the job fails as UNKNOWN, since nothing was compared;
#   silent     one target exits 0 and prints no leancompare line: the job fails, naming it, since
#              that run shows no seed compared;
#   trailing   one target exits 0 with a line after its leancompare line: the job fails, naming it;
#   wrongname  one target exits 0 with another target's leancompare line: the job fails, naming it;
#   half       a core has its seeded target and no fuzz target: the job fails as UNKNOWN, naming it;
#   no query   the graph query fails: the job fails as UNKNOWN and runs nothing.
# In every case that runs, one `bazel build --config=ci` of every target comes before the first run.
set -euo pipefail

# shellcheck source=.github/scripts/test-lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/test-lib.sh"
script=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lean-compare.sh
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/lean-compare-test.XXXXXX")
mkdir -p "$work/bin"
# The stand-in Bazel: `query` prints $STUB_TARGETS, or fails where STUB_QUERY_FAILS is set; `build`
# records its arguments; `run --config=ci <label>` records the label and its LEANCOMPARE_OUTPUTS,
# writes a line of its own to stderr as Bazel does, takes half a second, recording its start and
# end in STUB_TIMES, then prints the target's line and exits 0, or 1 for the label $STUB_FAIL
# names; for $STUB_SILENT it prints no line, for $STUB_TRAILING a line after its own, and for
# $STUB_WRONGNAME another target's line.
cat > "$work/bin/bazel" <<'EOF'
#!/usr/bin/env bash
case $1 in
  query) [ -z "${STUB_QUERY_FAILS:-}" ] || exit 7; printf '%s' "$STUB_TARGETS" ;;
  build) echo "build $*" >> "$STUB_RECORD" ;;
  run)
    label=$3 name=${3##*:} code=0
    echo "$label $LEANCOMPARE_OUTPUTS" >> "$STUB_RECORD"
    echo "start $label $(date +%s%N)" >> "$STUB_TIMES"
    echo "INFO: Running command line: bazel-bin/$name" >&2
    sleep 0.5
    echo "end $label $(date +%s%N)" >> "$STUB_TIMES"
    line="leancompare: target=$name seeds=10 differences=0 first_seed=1 last_seed=10 seconds=1"
    case $label in
      "${STUB_SILENT:-}") exit 0 ;;
      "${STUB_FAIL:-}")
        echo "difference at seed 7"
        line="leancompare: target=$name seeds=10 differences=1 first_seed=1 last_seed=10 seconds=1" code=1 ;;
      "${STUB_TRAILING:-}") echo "$line"; line="a line after the result" ;;
      "${STUB_WRONGNAME:-}") line="leancompare: target=other_compare seeds=10 differences=0 first_seed=1 last_seed=10 seconds=1" ;;
    esac
    echo "$line"
    exit "$code"
    ;;
  *) exit 2 ;;
esac
EOF
chmod +x "$work/bin/bazel"
two=$(printf '%s\n' //packages/daemon/internal/core/lean:step_daemon_fuzz_compare \
  //packages/daemon/internal/core/lean:step_daemon_seeded_compare \
  //packages/daemon/internal/core/lean:step_workflow_fuzz_compare \
  //packages/daemon/internal/core/lean:step_workflow_seeded_compare)

# run <case> [VAR=value...]: lean-compare.sh into <work>/<case>/out; sets status and output.
run() {
  local name=$1
  shift
  mkdir -p "$work/$name"
  status=0
  output=$(env "PATH=$work/bin:$PATH" "STUB_RECORD=$work/$name/record" "STUB_TIMES=$work/$name/times" "$@" \
    bash "$script" "$work/$name/out" 2>&1) || status=$?
  : >> "$work/$name/record"
}

run pass "STUB_TARGETS=$two"
check "pass: every target passing passes the job" "$(is "$status" 0)"
check "pass: one build of every target comes first" \
  "$(is "$(head -n 1 "$work/pass/record" | tr ' ' '\n' | grep -c ':step_.*_compare$')" 4)"
grep -v '^build ' "$work/pass/record" > "$work/pass/runs"
check "pass: each of the four targets ran once" "$(is "$(cut -d ' ' -f 1 "$work/pass/runs" | sort | uniq -c | awk '$1 == 1' | wc -l)" 4)"
check "pass: each target kept its findings under its own name" \
  "$(is "$(awk '{ n = $1; sub(/.*:/, "", n); if ($2 != OUT "/" n) bad++ } END { print bad + 0 }' OUT="$work/pass/out" "$work/pass/runs")" 0)"
check "pass: each target's stdout and stderr are kept" \
  "$(is "$(find "$work/pass/out" -name '*_compare.log' -o -name '*_compare.out' | wc -l)" 8)"
# overlap <times file> <label a> <label b>: yes where the two runs' spans overlap in time.
overlap() {
  awk -v a="$2" -v b="$3" '$2 == a { s[a "/" $1] = $3 } $2 == b { s[b "/" $1] = $3 }
    END { print (s[a "/start"] && s[b "/start"] && s[b "/start"] < s[a "/end"] && s[a "/start"] < s[b "/end"]) ? "yes" : "no" }' "$1"
}
for core in step_daemon step_workflow; do
  check "pass: $core's two targets run at once" \
    "$(is "$(overlap "$work/pass/times" "//packages/daemon/internal/core/lean:${core}_seeded_compare" \
      "//packages/daemon/internal/core/lean:${core}_fuzz_compare")" yes)"
done
check "pass: the two cores do not run at once" \
  "$(is "$(overlap "$work/pass/times" //packages/daemon/internal/core/lean:step_daemon_seeded_compare \
    //packages/daemon/internal/core/lean:step_workflow_seeded_compare)" no)"
check "pass: a core's two targets run before the next core's" \
  "$(is "$(cut -d ' ' -f 1 "$work/pass/runs" | sed -E 's/.*:(step_[a-z]+)_.*/\1/' | uniq | paste -sd ' ')" "step_daemon step_workflow")"

run difference "STUB_TARGETS=$two" STUB_FAIL=//packages/daemon/internal/core/lean:step_daemon_seeded_compare
check "difference: a target's difference fails the job" "$(is "$status" 1)"
check "difference: the error names the core and the target" \
  "$(contains "$output" '::error::lean-compare: core step_daemon: step_daemon_seeded_compare exited 1')"
check "difference: the error carries the target's leancompare line" "$(contains "$output" 'differences=1 first_seed=1')"
check "difference: the other core still ran" "$(contains "$(cat "$work/difference/record")" 'step_workflow_seeded_compare')"
check "difference: no passing target is named failed" "$(is "$(grep -c '::error::' <<< "$output")" 1)"

run none STUB_TARGETS=
check "none: no target fails the job" "$(is "$status" 1)"
check "none: as UNKNOWN" "$(contains "$output" '::error::lean-compare: UNKNOWN')"
check "none: nothing ran" "$(is "$(wc -l < "$work/none/record")" 0)"

run silent "STUB_TARGETS=$two" STUB_SILENT=//packages/daemon/internal/core/lean:step_workflow_fuzz_compare
check "silent: a target that exits 0 with no leancompare line fails the job" "$(is "$status" 1)"
check "silent: the error names the core and the target" \
  "$(contains "$output" '::error::lean-compare: core step_workflow: step_workflow_fuzz_compare exited 0 (no leancompare line last on stdout)')"
check "silent: no other target is named failed" "$(is "$(grep -c '::error::' <<< "$output")" 1)"

run trailing "STUB_TARGETS=$two" STUB_TRAILING=//packages/daemon/internal/core/lean:step_daemon_fuzz_compare
check "trailing: a line after the result line fails the job" "$(is "$status" 1)"
check "trailing: the error names the core and the target" \
  "$(contains "$output" '::error::lean-compare: core step_daemon: step_daemon_fuzz_compare exited 0')"
check "trailing: no other target is named failed" "$(is "$(grep -c '::error::' <<< "$output")" 1)"

run wrongname "STUB_TARGETS=$two" STUB_WRONGNAME=//packages/daemon/internal/core/lean:step_workflow_seeded_compare
check "wrongname: another target's result line fails the job" "$(is "$status" 1)"
check "wrongname: the error names the core and the target" \
  "$(contains "$output" '::error::lean-compare: core step_workflow: step_workflow_seeded_compare exited 0')"

run half "STUB_TARGETS=$(grep -v step_workflow_fuzz_compare <<< "$two")"
check "half: a core with one of its two targets fails the job" "$(is "$status" 1)"
check "half: as UNKNOWN, naming the core" "$(contains "$output" '::error::lean-compare: UNKNOWN: core step_workflow has one of')"
check "half: nothing ran" "$(is "$(wc -l < "$work/half/record")" 0)"

run noquery "STUB_TARGETS=$two" STUB_QUERY_FAILS=1
check "no query: a failed query fails the job" "$(is "$status" 1)"
check "no query: as UNKNOWN" "$(contains "$output" '::error::lean-compare: UNKNOWN: the query for the run targets failed')"
check "no query: nothing ran" "$(is "$(wc -l < "$work/noquery/record")" 0)"

summary "lean-compare.sh builds and runs every core's run targets, a core's two at once, keeps their findings, and fails on a difference, on a run whose last line is not its own result line, on a core with one target, on a failed query, or on no target"
