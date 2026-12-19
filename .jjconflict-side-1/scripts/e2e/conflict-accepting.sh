#!/usr/bin/env bash
# Exercise a forward merge in accepting after the reviewer's approval.
# The daemon asks the reviewer for nothing and tells the architect the merged head at CI settlement.
# The proof signs off, completes retro and reads the merger's task naming that head.
# Run on Linux with go, git, jj, awk, python3 and a loopback LEGION_TEST_PG_DSN. The shared harness
# starts its own nats-server, boots the whole daemon and keeps its transcript and daemon log in
# CONFLICT_ACCEPTING_EVIDENCE_DIR (a fresh temporary directory by default). No agent or production
# credentials are needed; external services use the same stand-ins as conflict-merger.sh.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'conflict accepting' conflict-accepting TestAForwardMergeInAcceptingAsksNoReviewLive \
  "${CONFLICT_ACCEPTING_EVIDENCE_DIR:-}"
