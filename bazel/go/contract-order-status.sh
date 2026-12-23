#!/usr/bin/env bash
# The repository's one workspace status command (bazel test --stamp
# --workspace_status_command=bazel/go/contract-order-status.sh, which .github/scripts/ci-leg.sh
# gives a CI leg that holds a target linking the contract order). Bazel takes one status command
# per run, so every key a stamped target's x_defs name is printed here:
#
# STABLE_DAEMON_CONTRACT_ORDER, the daemon API's contract entries in main's first-parent merge
# order as scripts/daemon-contract-order.sh --stamp HEAD prints them, which
# //packages/daemon/internal/api:api_merge_order_test links into api.contractOrder (x_defs), as a
# release build links it. That leg fetches HEAD's whole history first; a shallow clone fails here,
# and Bazel fails the build with this script.
#
# STABLE_LEGION_COMMIT, the checkout's commit (HEAD), which every go_binary that reaches
# github.com/sjawhar/envoy/nativeclient links into
# github.com/sjawhar/envoy/internal/buildversion.commit (x_defs {STABLE_LEGION_COMMIT}), so that a
# stamped build names the commit it was built from in its NATS connection name.
# .github/scripts/stamped_binaries.py holds each such go_binary to this key.
#
# scripts/daemon-contract-order.test.sh tests this script.
#
# It also prints BUILD_HOST and BUILD_USER, each with the fixed value ci. Bazel writes the machine's
# host name and user into stable-status.txt, and rules_go makes that whole file an input of each
# link whose x_defs name a STABLE_ key (go/private/actions/link.bzl), so with Bazel's values the
# link's remote cache key changes whenever the host name or the user does: on a runner image or any
# other machine that gives a different one. A status command's
# BUILD_HOST and BUILD_USER replace Bazel's (BazelWorkspaceStatusModule), and no target links either,
# so the key holds the two STABLE_ keys alone, the contract order and the commit. The commit changes
# at every commit, so each such link, api_merge_order_test's too, links again at every commit.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
# Each assignment stands alone so that set -e ends this script when its command fails: inside an
# argument of printf or echo, the failure would leave the key with an empty value and exit 0.
order=$(bash scripts/daemon-contract-order.sh --stamp HEAD)
commit=$(git rev-parse --verify 'HEAD^{commit}')
printf 'STABLE_DAEMON_CONTRACT_ORDER %s\n' "$order"
printf 'STABLE_LEGION_COMMIT %s\n' "$commit"
printf '%s\n' 'BUILD_HOST ci' 'BUILD_USER ci'
