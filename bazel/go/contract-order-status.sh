#!/usr/bin/env bash
# The workspace status of the test runs that link the daemon API's contract order (bazel test
# --stamp --workspace_status_command=bazel/go/contract-order-status.sh, which
# .github/scripts/ci-leg.sh gives a CI leg that holds such a target):
# STABLE_DAEMON_CONTRACT_ORDER, the daemon API's contract entries in main's first-parent merge
# order as scripts/daemon-contract-order.sh --stamp HEAD prints them, which
# //packages/daemon/internal/api:api_merge_order_test links into api.contractOrder (x_defs), as a
# release build links it. That leg fetches HEAD's whole history first; a shallow clone fails here,
# and Bazel fails the build with this script. scripts/daemon-contract-order.test.sh tests it.
#
# It also prints BUILD_HOST and BUILD_USER, each with the fixed value ci. Bazel writes the machine's
# host name and user into stable-status.txt, and rules_go makes that whole file an input of each
# link whose x_defs name a STABLE_ key (go/private/actions/link.bzl), so with Bazel's values the
# link's remote cache key changes whenever the host name or the user does: on a runner image or any
# other machine that gives a different one. A status command's
# BUILD_HOST and BUILD_USER replace Bazel's (BazelWorkspaceStatusModule), and no target links either,
# so the key holds the contract order alone.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
# The assignment stands alone so that set -e ends this script when the order script fails: inside
# an argument of printf or echo, its failure would leave the key with an empty value and exit 0.
order=$(bash scripts/daemon-contract-order.sh --stamp HEAD)
printf 'STABLE_DAEMON_CONTRACT_ORDER %s\n' "$order"
printf '%s\n' 'BUILD_HOST ci' 'BUILD_USER ci'
