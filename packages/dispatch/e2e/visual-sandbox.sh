#!/usr/bin/env bash
set -euo pipefail

: "${DISPATCH_E2E_PG_CONNECTIONS:?dispatch-browser-built-inputs.sh must set the connection limit}"
: "${PGBIN:?the Bazel postgresql_server tool must provide PGBIN}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must provide a test outputs directory}"
export DISPATCH_E2E_PG_BIN=$PGBIN

real_work=$(mktemp -d "${TEST_TMPDIR:?Bazel must provide a private test directory}/dispatch-visual.XXXXXX")
work=${TMPDIR:?the Bun runner must supply a short private temporary directory}/s
trap 'rm -f -- "$work" || :; rm -rf -- "$real_work"' EXIT
ln -s -- "$real_work" "$work"
export TMPDIR="$work"

runtime=${TEST_SRCDIR:?Bazel must provide the runfiles directory}/${1:?missing visual runtime archive}
export DISPATCH_E2E_VISUAL_RUNTIME="$work/browser"
mkdir -p "$DISPATCH_E2E_VISUAL_RUNTIME"
tar -xf "$runtime" -C "$DISPATCH_E2E_VISUAL_RUNTIME"
export PLAYWRIGHT_BROWSERS_PATH="$DISPATCH_E2E_VISUAL_RUNTIME/ms-playwright"
export PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS=1

results=e2e/test-results/e2e_visual
started="$work/started"
touch "$started"
status=0
e2e/visual-run.sh --bazel --output "$results" || status=$?
if [ -d "$results" ]; then
  mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR/test-results"
  cp -R "$results/." "$TEST_UNDECLARED_OUTPUTS_DIR/test-results/"
fi
if [ -d e2e/__screenshots__ ]; then
  (cd e2e/__screenshots__ && find . -type f -newer "$started" -print0) | while IFS= read -r -d '' shot; do
    mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR/__screenshots__/$(dirname "$shot")"
    cp "e2e/__screenshots__/$shot" "$TEST_UNDECLARED_OUTPUTS_DIR/__screenshots__/$shot"
  done
fi
for log in "$work"/dispatch-e2e-run-*/worker-*/log/*.log; do
  [ -f "$log" ] || continue
  worker=$(basename "$(dirname "$(dirname "$log")")")
  mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR/logs/$worker"
  cp "$log" "$TEST_UNDECLARED_OUTPUTS_DIR/logs/$worker/"
done
{ find "$results" -type f -name '*-actual.png' 2>/dev/null || :; find e2e/__screenshots__ -type f -name '*.png' -newer "$started" 2>/dev/null || :; } | sort | while IFS= read -r shot; do
  printf 'PROBE-PNG-BEGIN %s\n' "$shot"
  node -e 'process.stdout.write(require("fs").readFileSync(process.argv[1]).toString("base64"))' "$shot" || base64 -w0 "$shot" || :
  printf '\nPROBE-PNG-END %s\n' "$shot"
done || :
exit "$status"
