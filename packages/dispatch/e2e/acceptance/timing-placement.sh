#!/usr/bin/env bash
set -uo pipefail

root=${TIMING_PRESSURE_ROOT:-}

calibrate() {
  local unit
  unit=$(node "${RT_ROOT:-.}/packages/dispatch/e2e/acceptance/timing-calibration.mjs" 2>/dev/null) &&
    jq -e 'type == "object" and (.ms | type == "number")' <<<"$unit" >/dev/null 2>&1 &&
    printf '%s' "$unit" || printf 'null'
}

now() { date -u +%Y-%m-%dT%H:%M:%SZ; }

reading() {
  jq -cn --arg at "$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)" \
    --arg nodeIo "$(cat "$root/proc/pressure/io" 2>/dev/null)" \
    --arg nodeCpu "$(cat "$root/proc/pressure/cpu" 2>/dev/null)" \
    --arg cgroupIo "$(cat "$root/sys/fs/cgroup/io.pressure" 2>/dev/null)" \
    --arg cgroupCpu "$(cat "$root/sys/fs/cgroup/cpu.pressure" 2>/dev/null)" '
    def stall_file:
      [splits("\n")
        | capture("^\\s*(?<k>some|full) avg10=(?<a>[0-9.]+) avg60=(?<b>[0-9.]+) avg300=(?<c>[0-9.]+) total=(?<t>[0-9]+)\\s*$")
        | {key: .k, value: {avg10: (.a | tonumber), avg60: (.b | tonumber),
            avg300: (.c | tonumber), total: (.t | tonumber)}}]
      | from_entries
      | if .some == null then null else {some: .some, full: (.full // null)} end;
    {at: $at, node: {io: ($nodeIo | stall_file), cpu: ($nodeCpu | stall_file)},
      cgroup: {io: ($cgroupIo | stall_file), cpu: ($cgroupCpu | stall_file)}}'
}

end_placement() {
  local record=$1 placement after=null
  if jq -e '.endedAt == null and .timed == true' "$TIMING_PLACEMENT_STATE" >/dev/null 2>&1; then
    after=$(calibrate)
  fi
  placement=$(jq -c --arg at "$(now)" --argjson end "$(reading)" --argjson after "$after" \
    --slurpfile record "$record" '
    if .endedAt != null then . else
      .endedAt = $at
      | (if .calibration != null then .calibration.after = $after else . end)
      | ($record[0].pressure // null) as $own
      | .pressure = (if $own.start? != null then $own else {start: .pressure.start, end: $end} end)
    end' "$TIMING_PLACEMENT_STATE") || return 1
  printf '%s\n' "$placement" >"$TIMING_PLACEMENT_STATE" &&
    jq --argjson placement "$placement" '.placement = $placement' "$record" >"$record.placement" &&
    mv "$record.placement" "$record" || return 1
  printf 'placement: %s\n' "$placement"
}

usage() {
  printf '%s\n' "Usage: timing-placement.sh run '<command>' | end <record.json>" >&2
  exit 64
}

case ${1:-} in
  run)
    (($# == 2)) || usage
    TIMING_PLACEMENT_STATE=$(mktemp "${TMPDIR:-/tmp}/timing-placement.XXXXXX") || exit 3
    export TIMING_PLACEMENT_STATE
    commit=$(git -C "${RT_ROOT:-.}" rev-parse HEAD 2>/dev/null)
    model=$(sed -n 's/^model name[[:space:]]*:[[:space:]]*//p' "$root/proc/cpuinfo" 2>/dev/null | head -n 1)
    before=null
    [[ ${TIMING_TIMED:-} == 1 ]] && before=$(calibrate)
    jq -cn --arg job "${PROOF_JOB_NAME:-}" --arg run "${TIMING_RUN_ID:-}" \
      --arg key "${TIMING_LABEL_KEY:-}" --arg value "${TIMING_LABEL_VALUE:-}" \
      --arg node "${NODE_NAME:-}" --arg cpu "${TIMING_CPU_REQUEST_MILLIS:-}" \
      --arg type "${TIMING_INSTANCE_TYPE:-}" --arg model "$model" --argjson before "$before" \
      --arg commit "$commit" --arg side "${TIMING_SIDE:-}" --arg timed "${TIMING_TIMED:-}" \
      --arg at "$(now)" --argjson start "$(reading)" '
      def text_or_null: if . == "" then null else . end;
      {job: $job, runId: $run, label: {key: $key, value: $value}, node: $node,
        cpuRequestMillis: ($cpu | tonumber? // null), instanceType: ($type | text_or_null),
        cpuModel: ($model | text_or_null), builtCommit: $commit, side: $side,
        timed: ({"1": true, "0": false}[$timed]),
        calibration: (if $timed == "1" then {before: $before, after: null} else null end),
        startedAt: $at, endedAt: null, pressure: {start: $start, end: null}}' \
      >"$TIMING_PLACEMENT_STATE" || exit 3
    file=${TIMING_PLACEMENT_FILE:-}
    if [[ -z $file ]]; then
      echo "timing-placement: TIMING_PLACEMENT_FILE is unset, so the Job's placement is written nowhere" >&2
    elif ! { mkdir -p "$(dirname "$file")" && jq -c '{placement: .}' "$TIMING_PLACEMENT_STATE" >"$file"; }; then
      echo "timing-placement: the start of the Job's placement was not written to $file" >&2
    fi
    printf 'placement-start: %s\n' "$(cat "$TIMING_PLACEMENT_STATE")"
    bash -c "$2"
    status=$?
    if [[ -n $file ]] && ! end_placement "$file"; then
      echo "timing-placement: the Job's placement was not written to $file" >&2
    fi
    rm -f "$TIMING_PLACEMENT_STATE"
    exit "$status"
    ;;
  end)
    (($# == 2)) && [[ -f $2 ]] || usage
    [[ -n ${TIMING_PLACEMENT_STATE:-} ]] || exit 0
    end_placement "$2"
    ;;
  *)
    usage
    ;;
esac
