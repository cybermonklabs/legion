#!/usr/bin/env bash
set -euo pipefail
exec python3 -B "$TEST_SRCDIR/_main/.github/scripts/pi_netns_protocol.py" --spawn-canary
