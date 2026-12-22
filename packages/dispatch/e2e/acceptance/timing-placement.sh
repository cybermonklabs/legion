#!/usr/bin/env bash
# The placement of one timing Job (inbox-open-press.md, "The timing launch path"): where the Job
# ran and with what, as one object that every record of the Job holds the same, and one line that
# its log and its report print. At the repository root of a build Job's checkout:
#
#   bash packages/dispatch/e2e/acceptance/timing-placement.sh run <command>
#   bash packages/dispatch/e2e/acceptance/timing-placement.sh end <record.json>
#
# The object:
#   {"job": <the Job's name>, "runId": <the legion-remote-test run>,
#    "label": {"key": <the timing label's key>, "value": <the pod's value of it>},
#    "node": <spec.nodeName>, "cpuRequestMillis": <requests.cpu in 1m, a number>,
#    "instanceType": <the machine type the Job's node selector names, null for an untimed Job>,
#    "cpuModel": <the "model name" of /proc/cpuinfo's first processor, or null>,
#    "builtCommit": <the checkout's HEAD>, "side": "candidate" | "base",
#    "timed": <whether the Job was launched timed>,
#    "calibration": {"before": <unit>, "after": <unit, or null until the command ends>}, or null
#      for an untimed Job,
#    "startedAt": <RFC 3339>, "endedAt": <RFC 3339, or null until the command ends>,
#    "pressure": {"start": <reading>, "end": <reading>}}
# A unit is timing-calibration.mjs's answer ({"ms", "runs", "check"}), or null where node gave
# none: the fixed CPU work run before the command, so before the browser starts, and again when
# the placement ends, so after the last press of a record that ends it with `end`.
# A reading is run.json's (e2e/inbox-open-press-record.ts, PressureReading): the node's and the
# container's processor and disk stall files at one moment.
#
# timing-job-launch.sh makes every Job of the issue run its command through `run`, with the values
# the downward API and the launch give the pod exported (NODE_NAME, TIMING_CPU_REQUEST_MILLIS,
# TIMING_LABEL_KEY, TIMING_LABEL_VALUE, TIMING_SIDE, TIMING_TIMED, TIMING_INSTANCE_TYPE,
# TIMING_RUN_ID, TIMING_PLACEMENT_FILE) beside the runner's PROOF_JOB_NAME and RT_ROOT. `run` starts the
# placement, writes {"placement": <the started object>} to TIMING_PLACEMENT_FILE and prints
# `placement-start: <object>` before the command, so a Job killed before its end still records its
# node and its start. It then runs the command with bash, ends the placement unless the command
# ended it, writes the ended object to TIMING_PLACEMENT_FILE, prints `placement: <object>` and
# exits with the command's code.
# `end`, which a Job script with a record of its own runs once that record is written, ends the
# placement, writes it into <record.json> as its "placement", prints the line and leaves the ended
# object for `run`, so every file of one Job holds one object; the placement's pressure is the
# record's own "pressure" where the record holds one. Outside `run` (no TIMING_PLACEMENT_STATE)
# `end` writes nothing: a record with no placement was not launched through the launch path.
set -uo pipefail

# The stall files and /proc/cpuinfo are read under TIMING_PRESSURE_ROOT, unset in a Job, so a test
# can hand it files.
root=${TIMING_PRESSURE_ROOT:-}

# The fixed CPU work unit, as one JSON object, or null where node does not answer one.
calibrate() {
  local unit
  unit=$(node "${RT_ROOT:-.}/packages/dispatch/e2e/acceptance/timing-calibration.mjs" 2>/dev/null) &&
    jq -e 'type == "object" and (.ms | type == "number")' <<<"$unit" >/dev/null 2>&1 &&
    printf '%s' "$unit" || printf 'null'
}

now() { date -u +%Y-%m-%dT%H:%M:%SZ; }

# A reading of the stall files now, as e2e/inbox-open-press-record.ts's readPressure makes it.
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

# Ends the placement in TIMING_PLACEMENT_STATE, or takes the one ended there already, writes it
# into the record $1 and prints the line.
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

case ${1:-} in
  run)
    (($# == 2)) || { sed -n '6,7p' "$0" >&2; exit 64; }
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
    (($# == 2)) && [[ -f $2 ]] || { sed -n '7p' "$0" >&2; exit 64; }
    [[ -n ${TIMING_PLACEMENT_STATE:-} ]] || exit 0
    end_placement "$2"
    ;;
  *)
    sed -n '6,7p' "$0" >&2
    exit 64
    ;;
esac
