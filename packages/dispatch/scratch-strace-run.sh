#!/usr/bin/env bash
# Scratch (INFRA-8856 traced run): the test under strace, every process followed, its file and exec
# calls written into the test's undeclared outputs.
set -euo pipefail
: "${SCRATCH_STRACE:?--test_env=SCRATCH_STRACE names the strace binary}"
exec "$SCRATCH_STRACE" -f --seccomp-bpf -qq -e trace=%file,%process,unshare -o "$TEST_UNDECLARED_OUTPUTS_DIR/strace.log" -- "$@"
