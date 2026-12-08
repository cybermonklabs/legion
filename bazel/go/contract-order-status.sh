#!/usr/bin/env bash
# The workspace status of a manual stamped run of the shape gate in main's merge order (bazel test
# --stamp --workspace_status_command=bazel/go/contract-order-status.sh
# //packages/daemon/internal/api:api_merge_order_test): STABLE_DAEMON_CONTRACT_ORDER, the daemon
# API's contract entries in main's first-parent merge order as scripts/daemon-contract-order.sh
# --stamp HEAD prints them, which that target links into api.contractOrder (x_defs), as a release
# build links it. No workflow runs it as a status command; scripts/daemon-contract-order.test.sh
# tests it. The clone must hold HEAD's history back to main's first-parent line and main's own at
# refs/remotes/origin/main (commits and trees: a blobless fetch is enough); a shallow clone fails
# here, and Bazel fails the build with this script.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
# The assignment stands alone so that set -e ends this script when the order script fails: inside
# an argument of printf or echo, its failure would leave the key with an empty value and exit 0.
order=$(bash scripts/daemon-contract-order.sh --stamp HEAD)
printf 'STABLE_DAEMON_CONTRACT_ORDER %s\n' "$order"
