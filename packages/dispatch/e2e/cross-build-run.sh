#!/usr/bin/env bash
set -euo pipefail

printf 'startup phase %s cross-build launcher entered\n' "$EPOCHREALTIME" >&2
export DISPATCH_E2E_OBSERVER=1
read -r observer_boot _ </proc/uptime || observer_boot=unavailable
printf 'probe28 wall=%s boot_s=%s pid=%s phase=wrapper-enter\n' "$EPOCHREALTIME" "$observer_boot" "$$"

: "${TEST_SRCDIR:?}" "${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE:?the target must declare the earlier Dispatch release}"
: "${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must supply a test output directory}"
: "${PGBIN:?the postgresql_server tool must supply PGBIN}"
if [[ ${DISPATCH_E2E_REUSE_SERVERS:-} == 1 || ${DISPATCH_E2E_LAYOUT_SHARD:-} == 1 ]]; then
  echo "cross-build-run: the previous Dispatch PostgreSQL archive requires starting a private stack" >&2
  exit 1
fi
dir="$TEST_SRCDIR/$BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_RELEASE"
commit=$(<"$dir/COMMIT")
if [[ "$commit" != "${DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE:?the target must name its earlier commit}" ]]; then
  echo "cross-build-run: Dispatch B is $commit, expected $DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE" >&2
  exit 1
fi
export DISPATCH_PREVIOUS_BUILD="$dir"
export DISPATCH_E2E_PG_BIN="$PGBIN"
export DISPATCH_E2E_BINARY_B="$dir/envoy-dispatch"
export DISPATCH_E2E_WEB_DIST_B="$dir/web"
unset DISPATCH_E2E_CHROMIUM_NETLINK_OWNED
export DISPATCH_E2E_CHROMIUM_NETLINK="$TEST_SRCDIR/${BUN_RUNNER_RUNFILE_ONLY_CHROMIUM_NETLINK:?the target must declare its Chromium network shim}"
python3 -IS - "$DISPATCH_E2E_CHROMIUM_NETLINK" <<'PY'
import ctypes
import errno
import socket
import sys

try:
    shim = ctypes.CDLL(sys.argv[1], use_errno=True)
    if (
        shim.socket(socket.AF_NETLINK, socket.SOCK_RAW, socket.NETLINK_ROUTE) != -1
        or ctypes.get_errno() != errno.EACCES
    ):
        sys.exit(f"cross-build-run: {sys.argv[1]} does not block Chromium's route notifications")
except (OSError, AttributeError) as error:
    sys.exit(f"cross-build-run: cannot load Chromium network shim {sys.argv[1]}: {error}")
PY
printf 'startup phase %s Chromium network shim checked\n' "$EPOCHREALTIME" >&2
export DISPATCH_E2E_PREVIOUS_PG_TEMPLATE="$TEST_SRCDIR/${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_PG_TEMPLATE:?the target must declare its previous PostgreSQL archive}"
export DISPATCH_E2E_PREVIOUS_PG_KEY="$TEST_SRCDIR/${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_PG_KEY:?the target must declare its previous PostgreSQL key}"
export DISPATCH_E2E_PREVIOUS_PG_DIGEST="$TEST_SRCDIR/${BUN_RUNNER_RUNFILE_ONLY_PREVIOUS_PG_DIGEST:?the target must declare its previous PostgreSQL digest}"
export DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_EMBEDDER=1
export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--require \"$PWD/e2e/tools/module-timing-preload.cjs\""
read -r observer_boot _ </proc/uptime || observer_boot=unavailable
printf 'probe28 wall=%s boot_s=%s pid=%s phase=wrapper-exec-driver\n' "$EPOCHREALTIME" "$observer_boot" "$$"
exec bun e2e/cross-build-driver.ts --config e2e/playwright.config.ts \
  --project=chromium --output "$TEST_UNDECLARED_OUTPUTS_DIR/test-results" \
  e2e/cross-build.multiprocess.e2e.ts "$@"
