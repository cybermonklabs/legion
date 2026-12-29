#!/usr/bin/env bash
set -euo pipefail
script=$1
shift
exec /usr/bin/python3 "$TEST_SRCDIR/$TEST_WORKSPACE/$script" "$@"
