#!/usr/bin/env bash
set -euo pipefail

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname -- "${BASH_SOURCE[0]}")/lib.sh"
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/dispatch-access-log.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT

cat >"$work/log" <<'JSON'
[
  {"jsonPayload":{"time":"2026-12-18T10:00:01Z","message":"dispatch: request","method":"GET","route":"/api/v1/issues","user_agent":"probe/build/page","status":200,"elapsed_ms":17}},
  {"textPayload":"time=2026-12-18T10:00:02Z level=INFO msg=\"dispatch: request\" method=GET route=/api/v1/issues user_agent=probe/build/page status=503 elapsed_ms=31"},
  {"jsonPayload":{"message":"dispatch: request authenticated with a previous shared agent token","method":"GET","route":"/api/v1/issues","user_agent":"probe/build/page","status":500,"elapsed_ms":9000}},
  {"textPayload":"msg=\"dispatch: request authenticated with a previous shared agent token\" method=GET route=/api/v1/issues user_agent=probe/build/page status=500 elapsed_ms=9000"},
  {"textPayload":"msg=\"dispatch: request\" method=GET route=/api/v1/issues user_agent=\"x user_agent=probe/build/page status=500 elapsed_ms=9000\" status=200 elapsed_ms=8"},
  {"jsonPayload":{"message":"dispatch: request","method":"GET","route":"/api/v1/issues","user_agent":"x user_agent=probe/build/page status=500 elapsed_ms=9000","status":200,"elapsed_ms":8}},
  {"jsonPayload":{"message":"dispatch: request","method":"POST","route":"/api/v1/issues","user_agent":"probe/build/page","status":500,"elapsed_ms":9000}}
]
JSON

access_fields user_agent status elapsed_ms
mapfile -t members <"$work/fields"
[[ ${#members[@]} -eq 5 && ${members[2]} == $'x user_agent=probe/build/page status=500 elapsed_ms=9000\x1f200\x1f8' &&
  ${members[3]} == "${members[2]}" ]] || {
  printf 'FAIL: access_fields did not keep each quoted user agent whole\n' >&2
  exit 1
}
printf 'PASS: access_fields keeps JSON numbers and quoted legacy fields\n'

access_log() { :; }
# shellcheck disable=SC2034 # read_probe_log reads these caller-owned settings
forms=(page)
agent_prefix=probe probe_id=build probe_route=/api/v1/issues bound_ms=200
read_probe_log
[[ ${held[page]} -eq 2 && ${over[page]} -eq 0 && ${failed_status[page]} -eq 1 &&
  ${statuses[page]} == 503 && ${values[page]} == $'17\n31\n' ]] || {
  printf 'FAIL: read_probe_log counted a warning, another method or a quoted user-agent field\n' >&2
  exit 1
}
printf 'PASS: read_probe_log counts the probe in both encodings and rejects forged fields\n'

refused=0
reason=$(request_numbers 'the probe at 2026-12-18T10:00:03Z' 200 '' 2>&1) || refused=$?
[[ $refused -eq 2 && $reason == *'holds no elapsed_ms'* ]] || {
  printf 'FAIL: a missing elapsed_ms did not stop measurement: %s\n' "$reason" >&2
  exit 1
}
printf 'PASS: a probe without elapsed_ms cannot be measured\n'

metric_series() { cp "$work/made" "$work/series"; }
made_series() {
  jq -n --argjson bounds "$1" '
    def point($started; $at; $counts): {
      interval: {startTime: "2026-12-18T\($started)Z", endTime: "2026-12-18T\($at)Z"},
      value: {distributionValue: ({bucketOptions: {explicitBuckets: {bounds: $bounds}}}
        + if $counts == [] then {} else {count: ($counts | add | tostring), bucketCounts: ($counts | map(tostring))} end)}
    };
    def series($form; $points): {metric: {labels: {api: "v2", code: "3xx", form: $form}}, points: $points};
    {timeSeries: [
      series("full"; [
        point("11:00:10"; "13:00:20.250"; [70, 0, 9]), point("11:00:10"; "12:59:20.250"; [12, 1, 1, 1]),
        point("11:00:10"; "11:01:10"; []), point("09:00:05.500"; "10:59:20.250"; [40, 5, 4, 1]),
        point("09:00:05.500"; "10:00:20.250"; [12, 1, 1]), point("09:00:05.500"; "09:59:20.250"; [8, 1, 1])
      ]),
      series("full"; [point("12:59:50"; "13:01:00"; [90])]),
      series("summary"; [point("09:00:05"; "12:00:00"; [9]), point("09:00:05"; "09:58:00"; [4])])
    ]}' >"$work/made"
}
readonly from_s=1797588000 to_s=1797598800
[[ "$(stamp "$from_s") $(stamp "$to_s")" == '2026-12-18T10:00:00Z 2026-12-18T13:00:00Z' ]]

made_series '[0.1, 0.2, 0.3]'
unchanged_forms "$from_s" "$to_s"
[[ "$unchanged_full $unchanged_slow $unchanged_summaries" == '55 6 5' ]] || {
  printf 'FAIL: unchanged_forms counted %s full reads, %s slow, and %s summaries, not 55, 6 and 5\n' \
    "$unchanged_full" "$unchanged_slow" "$unchanged_summaries" >&2
  exit 1
}
printf 'PASS: unchanged_forms counts the reads of the window alone, over a restart, by form\n'

made_series '[0.1, 0.25, 0.3]'
refused=0
reason=$(unchanged_forms "$from_s" "$to_s" 2>&1) || refused=$?
[[ $refused -eq 2 && $reason == *'no bucket of the series ends at 200 ms'* ]] || {
  printf 'FAIL: a series with no bucket at the bound did not stop measurement: %s\n' "$reason" >&2
  exit 1
}
printf 'PASS: a series with no bucket at the bound cannot be measured\n'

if p90_over 10 1 || ! p90_over 10 2 || p90_over 200 20 || ! p90_over 200 21; then
  printf 'FAIL: p90_over does not follow the rank that p90 reads\n' >&2
  exit 1
fi
printf 'PASS: p90_over is true once more reads are slow than the rank of p90 leaves\n'
