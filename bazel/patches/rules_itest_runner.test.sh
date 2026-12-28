#!/usr/bin/env bash
set -euo pipefail

"$TEST_SRCDIR/$1" -test.v
