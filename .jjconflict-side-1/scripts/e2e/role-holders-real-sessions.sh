#!/usr/bin/env bash



set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
if [ -z "${LEGION_OMP_PATH:-}" ]; then
  echo "FAIL setup: LEGION_OMP_PATH is required: it names the Oh My Pi every pane of this proof runs (an absolute executable path). This proof launches real agents and guesses no build." >&2
  exit 1
fi
if [ ! -x "$LEGION_OMP_PATH" ]; then
  echo "FAIL setup: LEGION_OMP_PATH ($LEGION_OMP_PATH) is not an executable file" >&2
  exit 1
fi
case "${RH_MODE:-}" in
  '' | owed | r4 | landed | stale) ;;
  *)
    echo "FAIL setup: RH_MODE ($RH_MODE) is none of \"\", owed, r4, landed, stale" >&2
    exit 2
    ;;
esac
for tool in bun jj git; do
  command -v "$tool" >/dev/null || {
    echo "FAIL setup: $tool is not on PATH" >&2
    exit 1
  }
done
[ -d "$root/node_modules" ] || {
  echo "FAIL setup: $root/node_modules is missing; run \`bun install\` at the checkout's root first" >&2
  exit 1
}
export LEGION_E2E_REPO_ROOT="$root"
export RH_MODE="${RH_MODE:-}"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof "role holders real sessions${RH_MODE:+ ($RH_MODE)}" role-holders-real-sessions \
  TestRoleHoldersRealSessionsLive \
  "${ROLE_HOLDERS_REAL_SESSIONS_EVIDENCE_DIR:-}" 40m "${1:-}"
