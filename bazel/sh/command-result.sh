#!/usr/bin/env bash

command_result_start() {
  command_result_start_ns=$(python3 -c 'import time; print(time.monotonic_ns())') || command_result_start_ns=''
}

command_result_finish() {
  local status=$1 report_status=0
  if [[ ! -e "$XML_OUTPUT_FILE" ]]; then
    if [[ -z "$command_result_start_ns" ]]; then
      echo 'command-result.sh: could not start the monotonic timer' >&2
      report_status=2
    else
      python3 - "$XML_OUTPUT_FILE" "$command_result_start_ns" "$status" "${command_result_deadline:-}" <<'PY' || report_status=$?
import re
import sys
import time

path, start, status, deadline = sys.argv[1:]
if deadline and not re.fullmatch(r"[1-9][0-9]*", deadline):
    sys.exit(f"command-result.sh: the deadline {deadline!r} is not a whole number of seconds above 0")
elapsed = time.monotonic_ns() - int(start)
if elapsed < 0:
    sys.exit("command-result.sh: monotonic timer moved backwards")
seconds, micros = divmod(elapsed // 1000, 1000000)
duration = f"{seconds}.{micros:06d}"
failures = int(status != "0")
failure = f'<failure message="command exited {status}"/>' if failures else ""
# The deadline deadline.sh sent TERM at, in whole seconds: the command case's declared limit.
limit = f'<properties><property name="legion.command-deadline" value="{deadline}"/></properties>' if deadline else ""
try:
    with open(path, "x", encoding="utf-8") as report:
        report.write(
            f'<testsuites name="command" tests="1" failures="{failures}" time="{duration}">'
            f'<testsuite name="command" tests="1" failures="{failures}" time="{duration}">'
            f'<testcase name="command" time="{duration}">{limit}{failure}</testcase>'
            '</testsuite></testsuites>\n'
        )
except FileExistsError:
    pass
except OSError as error:
    sys.exit(f"command-result.sh: {error}")
PY
    fi
  fi
  if ((status != 0)); then
    return "$status"
  fi
  return "$report_status"
}

if [[ ${BASH_SOURCE[0]} != "$0" ]]; then
  return
fi

set -euo pipefail
runner=${TEST_SRCDIR:?}/${1:?missing command runfile}
shift
if [[ -z ${XML_OUTPUT_FILE:-} ]]; then
  exec "$runner" "$@"
fi

command_result_start
env --default-signal=INT,QUIT "$runner" "$@" <&0 &
pid=$!
for signal in TERM INT HUP; do
  # shellcheck disable=SC2064
  trap "kill -$signal $pid 2>/dev/null || :" "$signal"
done
while kill -0 "$pid" 2>/dev/null; do
  wait "$pid" || :
done
status=0
wait "$pid" || status=$?
command_result_finish "$status"
