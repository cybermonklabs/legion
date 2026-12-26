#!/usr/bin/env bash
set -euo pipefail

dist=${1:?expected web dist runfiles path}
project=${2:?expected stub project}
shift 2
(( $# > 0 )) || { echo 'stub-browser-run: expected at least one spec' >&2; exit 2; }

out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}
export DISPATCH_E2E_WEB_DIST="${TEST_SRCDIR:?}/$dist"
export PLAYWRIGHT_BLOB_OUTPUT_DIR="$out/blob-report"
export PLAYWRIGHT_BLOB_OUTPUT_NAME="report-alone-$project.zip"
mkdir -p "$out/rows"
# The stub server's fixed default port collides when Bazel runs two stub engine targets at once.
coproc STUB_PORTS { exec python3 e2e/dispatch-browser-ports.py; }
port_keeper=${STUB_PORTS_PID:-}
port_fd=${STUB_PORTS[0]:-}
ports=
if [[ -z $port_keeper || -z $port_fd ]] || ! IFS= read -r ports <&"$port_fd"; then
  echo 'stub-browser-run: the loopback port keeper did not publish its ports' >&2
  exit 1
fi
trap 'kill -TERM "$port_keeper" 2>/dev/null || :' EXIT
read -r -a held <<< "$ports"
(( ${#held[@]} == 9 )) || { echo "stub-browser-run: the port keeper published ${#held[@]} ports, not 9" >&2; exit 1; }
export DISPATCH_E2E_STUB_PORT=${held[8]}
echo "stub-browser-run: the stub server holds 127.0.0.1:$DISPATCH_E2E_STUB_PORT"
status=0
bunx playwright test --config=e2e/playwright.config.ts --project="$project" --workers=1 \
  --output="$out/test-results" "$@" |& tee "$out/playwright.log" || status=$?
sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$out/playwright.log" > "$out/rows/alone-$project.txt"
if ((status != 0)); then exit "$status"; fi
[[ $(cat "$out/rows/alone-$project.txt") =~ ^[1-9][0-9]*$ ]]
