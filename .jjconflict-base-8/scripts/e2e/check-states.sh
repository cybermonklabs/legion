#!/usr/bin/env bash



set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
command -v git >/dev/null || {
  echo "FAIL setup: git is not on PATH; the daemon's boot refuses to start without it" >&2
  exit 1
}
check_jj
export LEGION_E2E_REPO_ROOT="$root"
driver_timeout_flag=-states.bound
live_daemon_proof 'check states' check-states TestCheckStatesLive "${CHECK_STATES_EVIDENCE_DIR:-}" "" "${CHECK_STATES_DRIVER:-}"
