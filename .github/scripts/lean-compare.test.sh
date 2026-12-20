#!/usr/bin/env bash
# lean-compare.sh, the daily run's lean-compare job, over a stand-in Bazel whose query answers the
# run targets of a case and whose `run` prints each target's leancompare line and exits as the case
# says, so no Lean or Go builds:
#   pass       two cores, every target exits 0: the job passes, keeps each log under its name, and
#              runs each core's two targets with LEANCOMPARE_OUTPUTS at <outputs>/<target>;
#   difference one target exits 1: the job fails, naming that core and target, and the other cores
#              still run;
#   none       the graph answers no target: the job fails as UNKNOWN, since nothing was compared.
set -euo pipefail

source "$(dirname "${BASH_SOURCE[0]}")/test-lib.sh"
script=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lean-compare.sh
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/lean-compare-test.XXXXXX")
mkdir -p "$work/bin"
# The stand-in Bazel: `query` prints $STUB_TARGETS; `run --config=ci <label>` records the label and
# its LEANCOMPARE_OUTPUTS, prints the target's line, and exits 1 for the label $STUB_FAIL names.
cat > "$work/bin/bazel" <<'EOF'
#!/usr/bin/env bash
case $1 in
  query) printf '%s' "$STUB_TARGETS" ;;
  run)
    label=$3
    echo "$label $LEANCOMPARE_OUTPUTS" >> "$STUB_RECORD"
    if [ "$label" = "${STUB_FAIL:-}" ]; then
      echo "difference at seed 7"
      echo "leancompare: target=${label##*:} seeds=10 differences=1 first_seed=1 last_seed=10 seconds=1"
      exit 1
    fi
    echo "leancompare: target=${label##*:} seeds=10 differences=0 first_seed=1 last_seed=10 seconds=1"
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
  output=$(env "PATH=$work/bin:$PATH" "STUB_RECORD=$work/$name/record" "$@" \
    bash "$script" "$work/$name/out" 2>&1) || status=$?
  : >> "$work/$name/record"
}

run pass "STUB_TARGETS=$two"
check "pass: every target passing passes the job" "$(is "$status" 0)"
check "pass: each of the four targets ran once" "$(is "$(cut -d ' ' -f 1 "$work/pass/record" | sort | uniq -c | awk '$1 == 1' | wc -l)" 4)"
check "pass: each target kept its findings under its own name" \
  "$(is "$(awk '{ n = $1; sub(/.*:/, "", n); if ($2 != OUT "/" n) bad++ } END { print bad + 0 }' OUT="$work/pass/out" "$work/pass/record")" 0)"
check "pass: each target's log is kept" "$(is "$(find "$work/pass/out" -name '*_compare.log' | wc -l)" 4)"
check "pass: a core's two targets run before the next core's" \
  "$(is "$(cut -d ' ' -f 1 "$work/pass/record" | sed -E 's/.*:(step_[a-z]+)_.*/\1/' | uniq | paste -sd ' ')" "step_daemon step_workflow")"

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

summary "lean-compare.sh runs every core's run targets, keeps their findings, and fails on a difference or on no target"
