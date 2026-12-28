#!/usr/bin/env bash
# Sourced by a release browser launcher. The shim is a declared, read-only Bazel input.
unset DISPATCH_E2E_CHROMIUM_NETLINK_OWNED
export DISPATCH_E2E_CHROMIUM_NETLINK="${TEST_SRCDIR:?}/${BUN_RUNNER_RUNFILE_ONLY_CHROMIUM_NETLINK:?the target must declare its Chromium network shim}"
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
        sys.exit(f"{sys.argv[1]} does not block Chromium's route notifications")
except (OSError, AttributeError) as error:
    sys.exit(f"cannot load Chromium network shim {sys.argv[1]}: {error}")
PY
printf 'startup phase %s Chromium network shim checked\n' "$EPOCHREALTIME" >&2
