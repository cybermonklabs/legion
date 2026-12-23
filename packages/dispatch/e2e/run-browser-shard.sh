#!/usr/bin/env bash
set -euo pipefail
unset GITHUB_WORKSPACE
if [[ -n "${RUNNER_TEMP:-}" ]]; then
  export RUNNER_TEMP=${TMPDIR:?the Bun runner must supply a private temporary directory}
fi
if [[ -n ${PLAYWRIGHT_CHROMIUM_DIR:-} ]]; then
  # Playwright reads one directory. Link each declared revision, not the engines' private
  # runtime trees. A launcher resolves the link's parent before loading its libraries.
  export PLAYWRIGHT_BROWSERS_PATH
  PLAYWRIGHT_BROWSERS_PATH=$(mktemp -d "${TMPDIR:?}/playwright.XXXXXXXX")
  browsers=("$PLAYWRIGHT_CHROMIUM_DIR"/chromium-* "$PLAYWRIGHT_CHROMIUM_DIR"/chromium_headless_shell-*
    "$PLAYWRIGHT_CHROMIUM_DIR"/ffmpeg-* "${PLAYWRIGHT_FIREFOX_DIR:?}"/firefox-*
    "${PLAYWRIGHT_WEBKIT_DIR:?}"/webkit-*)
  for browser in "${browsers[@]}"; do
    [[ -d $browser ]] || { echo "No declared Playwright revision directory: $browser" >&2; exit 2; }
  done
  ln -s -- "${browsers[@]}" "$PLAYWRIGHT_BROWSERS_PATH/"
fi
if [[ -n ${PGBIN:-} ]]; then
  export DISPATCH_E2E_PG_BIN=$PGBIN
fi
export GIO_USE_NETWORK_MONITOR=base
exec "$@"
