#!/usr/bin/env bash
# The workspace status of daemon-go's merge-order unit (bazel test --stamp
# --workspace_status_command=bazel/go/contract-order-status.sh): STABLE_DAEMON_CONTRACT_ORDER, the
# daemon API's contract entries in main's first-parent merge order as
# scripts/daemon-contract-order.sh --stamp HEAD prints them, which
# //packages/daemon/internal/api:api_merge_order_test links into api.contractOrder (x_defs), as a
# release build links it. The unit's job fetches main's history first; a shallow clone fails here,
# and Bazel fails the build with this script.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
echo "STABLE_DAEMON_CONTRACT_ORDER $(bash scripts/daemon-contract-order.sh --stamp HEAD)"
