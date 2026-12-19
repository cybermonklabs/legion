#!/usr/bin/env bash
# The workspace status of a CI leg's stamped test runs whose part holds both a test of the worker
# image and a target that links the daemon API's contract order (daemon-go's merge-order unit):
# bazel/go/contract-order-status.sh's lines first, as that leg stamps the order alone, then the
# image's five keys as packages/daemon/image/status/status-ci.sh prints them, in the order the
# image's release status takes after the shared status command it runs first. status-ci.sh's
# BUILD_HOST and BUILD_USER lines are left out: contract-order-status.sh prints the same two.
# packages/daemon/image/status/status.test.sh tests it.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../../../.."
# Each assignment stands alone so that set -e ends this script when either command fails, before
# it prints a line.
order=$(bash bazel/go/contract-order-status.sh)
image=$(bash packages/daemon/image/status/status-ci.sh)
printf '%s\n' "$order"
sed -n '/^STABLE_/p' <<<"$image"
