#!/usr/bin/env bash
set -euo pipefail
unset GITHUB_WORKSPACE
if [[ -n "${BUN_RUNNER_RUNFILE_ONLY_CHROMIUM_NETLINK:-}" ]]; then
  export DISPATCH_E2E_CHROMIUM_NETLINK="${TEST_SRCDIR:?}/$BUN_RUNNER_RUNFILE_ONLY_CHROMIUM_NETLINK"
  unset DISPATCH_E2E_CHROMIUM_NETLINK_OWNED
fi
if [[ -n "${BUN_RUNNER_RUNFILE_ONLY_PG_STALL_LIBRARY:-}" ]]; then
  export DISPATCH_E2E_PG_STALL_LIBRARY="${TEST_SRCDIR:?}/$BUN_RUNNER_RUNFILE_ONLY_PG_STALL_LIBRARY"
fi
scratch=${TMPDIR:?the Bun runner must supply a short private temporary directory}/browser
mkdir -p "${TEST_TMPDIR:?Bazel must supply a private test directory}/browser"
# Keep PostgreSQL's Unix socket paths short without putting the shard's files outside TEST_TMPDIR.
ln -s -- "$TEST_TMPDIR/browser" "$scratch"
export TMPDIR=$scratch
if [[ -n "${RUNNER_TEMP:-}" ]]; then
  export RUNNER_TEMP=$scratch
fi
if [[ -n ${PLAYWRIGHT_CHROMIUM_DIR:-} ]]; then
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
