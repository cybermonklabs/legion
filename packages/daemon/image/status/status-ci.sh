#!/usr/bin/env bash
# The workspace status of a CI leg's stamped test runs whose part holds a test of the worker image
# (bazel test --stamp --workspace_status_command=packages/daemon/image/status/status-ci.sh, which
# .github/scripts/ci-leg.sh gives such a leg): the image's own stamp keys, each with a value that
# changes only with a byte of the tree, so the image's cache key does too:
#   STABLE_IMAGE_REVISION        40 zeros, the revision packages/daemon/docker/release-revision-check.sh
#                                refuses in a release build;
#   STABLE_IMAGE_CONTRACT_ORDER  v1: and the ids of the daemon API's contract entries in id order,
#                                the order an unstamped build gives them, read from the tree, not
#                                from the history scripts/daemon-contract-order.sh reads;
#   STABLE_PI_LEGION_VERSION and STABLE_PI_ENVOY_VERSION, empty: no plugin version is linked;
#   STABLE_IMAGE_VERSION_LABEL   ci.
# Then BUILD_HOST ci and BUILD_USER ci, for the reason bazel/go/contract-order-status.sh gives.
# A release stamps the image with packages/daemon/image/status/status-release.sh instead.
# packages/daemon/image/status/status.test.sh tests it.
set -euo pipefail
export LC_ALL=C
shopt -s nullglob

cd "$(dirname "${BASH_SOURCE[0]}")/../../../.."
readonly api=packages/daemon/internal/api
if [[ ! -d $api ]]; then
  echo "status-ci.sh: $(pwd) holds no $api, so the contract entries are unknown" >&2
  exit 1
fi
# An entry is contract_<14-digit id>_<slug>.go, as scripts/daemon-contract-order.sh reads it; its
# _test.go rows match no slug. The glob expands in byte order, which is id order, every name
# starting with the same prefix and a fixed-width id.
ids=()
for file in "$api"/contract_*.go; do
  if [[ ${file##*/} =~ ^contract_([0-9]{14})_[a-z0-9]+(-[a-z0-9]+)*[.]go$ ]]; then
    ids+=("${BASH_REMATCH[1]}")
  fi
done
order=$(IFS=,; printf 'v1:%s' "${ids[*]}")

printf 'STABLE_IMAGE_REVISION %s\n' 0000000000000000000000000000000000000000
printf 'STABLE_IMAGE_CONTRACT_ORDER %s\n' "$order"
# Bazel reads a status line as its key, a space and its value, and drops a line that holds no space,
# so each empty value keeps its space: a key Bazel dropped would leave its x_def unresolved.
printf '%s\n' 'STABLE_PI_LEGION_VERSION ' 'STABLE_PI_ENVOY_VERSION ' 'STABLE_IMAGE_VERSION_LABEL ci'
printf '%s\n' 'BUILD_HOST ci' 'BUILD_USER ci'
