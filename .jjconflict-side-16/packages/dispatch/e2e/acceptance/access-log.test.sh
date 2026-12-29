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
