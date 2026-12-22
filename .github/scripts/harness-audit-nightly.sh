#!/usr/bin/env bash
set -euo pipefail
: "${EVIDENCE_DIR:?set EVIDENCE_DIR to the nightly artifact directory}"
mkdir -p "$EVIDENCE_DIR"
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/harness-controls.XXXXXXXX")
output_base=$work/output
run_bazel() {
  bazel --output_base="$output_base" --max_idle_secs=120 "$@"
}
run_bazel query --output=label 'attr(tags, "\bnightly-harness-control\b", tests(//...))' > "$EVIDENCE_DIR/targets.txt"
mapfile -t targets < "$EVIDENCE_DIR/targets.txt"
if (( ${#targets[@]} == 0 )); then
  echo 'UNKNOWN: no nightly harness controls were enumerated' >&2
  exit 1
fi
printf 'Nightly harness controls: %d\n' "${#targets[@]}"
result=0
for i in "${!targets[@]}"; do
  label=${targets[i]}
  # Two packages can have tests with the same target name.
  name="$i-${label##*:}"
  status=0
  /usr/bin/time -o "$EVIDENCE_DIR/$name.time" -f "$name elapsed=%e s user=%U s sys=%S s" \
    bazel --output_base="$output_base" --max_idle_secs=120 test --config=ci \
      --experimental_output_paths=strip --nocache_test_results --test_output=all \
      --build_event_json_file="$EVIDENCE_DIR/$name.jsonl" "$label" \
    > "$EVIDENCE_DIR/$name.log" 2>&1 || status=$?
  if [[ -s $EVIDENCE_DIR/$name.time ]]; then
    cat "$EVIDENCE_DIR/$name.time"
  fi
  report="$EVIDENCE_DIR/$name.jsonl"
  if [[ ! -s $report ]] || ! jq -es --arg label "$label" '
    [.[] | select(.id.testSummary.label? == $label)]
      | length == 1 and .[0].testSummary.overallStatus == "PASSED"
  ' "$report"; then
    printf 'UNKNOWN or failed: no passing result for %s\n' "$label" >&2
    status=1
  fi
  printf '%s: exit %d\n' "$label" "$status"
  du -xs -B1 -- "$output_base"
  df -B1 "$work"
  if (( status != 0 )); then
    cat "$EVIDENCE_DIR/$name.log"
    result=1
  fi
  if ! run_bazel clean --expunge || [[ -e $output_base ]]; then
    printf 'Cannot remove output base after %s: %s\n' "$label" "$output_base" >&2
    exit 1
  fi
done
rmdir "$work"
exit "$result"
