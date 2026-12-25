#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
: "${TMPDIR:?set TMPDIR to a scratch directory for this run}"
: "${LEGION_E2E_SIZE_V16_BINARY:?name the Dispatch build of 6cece6d2631c}"
: "${LEGION_E2E_SIZE_READER_BINARY:?name the ordinary Dispatch build}"
: "${LEGION_E2E_SIZE_WRITER_BINARY:?name the candidate-writer Dispatch build}"
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'plan task size' plan-task-size TestPlanTaskSizeLive \
  "${PLAN_TASK_SIZE_EVIDENCE_DIR:-}" 20m "${LEGION_E2E_SIZE_DRIVER:-}"
