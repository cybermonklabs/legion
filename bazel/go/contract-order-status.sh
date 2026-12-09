#!/usr/bin/env bash
# The workspace status of daemon-go's merge-order unit (bazel test --stamp
# --workspace_status_command=bazel/go/contract-order-status.sh): STABLE_DAEMON_CONTRACT_ORDER, the
# daemon API's contract entries in main's first-parent merge order as
# scripts/daemon-contract-order.sh --stamp HEAD prints them, which
# //packages/daemon/internal/api:api_merge_order_test links into api.contractOrder (x_defs), as a
# release build links it. In CI, ci.yaml's shard job fetches the history it reads first, in the
# step "Fetch the git history this entry's groups read, and read the contract-order stamp their
# git_reads ask for", for each entry whose groups run this script as their workspace status
# command (the configuration x86-64-stamped); a shallow clone fails here, and Bazel fails the
# build with this script. The order is assigned before it is printed: a failure inside echo's own
# command substitution would leave echo's exit 0, and the unit would link an empty order, which
# reads the entries by id, unstamped.
# scripts/daemon-contract-order.test.sh tests the adapter.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
# The assignment stands alone so that set -e ends this script when the order script fails: inside
# an argument of printf or echo, its failure would leave the key with an empty value and exit 0.
order=$(bash scripts/daemon-contract-order.sh --stamp HEAD)
printf 'STABLE_DAEMON_CONTRACT_ORDER %s\n' "$order"
