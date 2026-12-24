#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
export LEGION_E2E_REPO_ROOT="$root"
live_daemon_proof 'missed merge report' missed-merge-report \
  TestAMergersReportRecoversADroppedMergeDelivery "${MISSED_MERGE_REPORT_EVIDENCE_DIR:-}"
