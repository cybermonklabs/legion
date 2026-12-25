#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'retro after close' retro-after-close TestTheRetroRunsAfterTheCloseLive \
  "${RETRO_AFTER_CLOSE_EVIDENCE_DIR:-}"
