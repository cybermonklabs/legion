#!/usr/bin/env bash
# The workspace status of the worker image's release build (bazel build --stamp
# --workspace_status_command=packages/daemon/image/status/status-release.sh, in worker-image.yaml):
# bazel/image/status-release.sh's STABLE_LEGION_COMMIT line first, then the image's own keys with
# the release's values:
#   STABLE_IMAGE_REVISION        the same commit;
#   STABLE_IMAGE_CONTRACT_ORDER  the daemon API's contract entries in main's merge order, as
#                                scripts/daemon-contract-order.sh --stamp HEAD prints them; it reads
#                                the history of HEAD and of main, so the job fetches both first;
#   STABLE_PI_LEGION_VERSION and STABLE_PI_ENVOY_VERSION, from PI_LEGION_VERSION and
#                                PI_ENVOY_VERSION, the plugin pair the release resolved, empty
#                                where it resolved none;
#   STABLE_IMAGE_VERSION_LABEL   from IMAGE_VERSION_LABEL, the image's version label, which it
#                                refuses unset or empty.
# The worker's keys are written here, not by bazel/image/status-release.sh, which every release
# runs as it is, so the listener's release needs no worker variable. A CI leg stamps the image with
# packages/daemon/image/status/status-ci.sh instead.
# packages/daemon/image/status/status.test.sh tests it.
set -euo pipefail

readonly name=packages/daemon/image/status/status-release.sh
if [[ -z ${IMAGE_VERSION_LABEL:-} ]]; then
  echo "${name}: IMAGE_VERSION_LABEL is unset or empty, and it is STABLE_IMAGE_VERSION_LABEL, the release image's org.opencontainers.image.version label: set it to the version the release decided" >&2
  exit 1
fi

cd "$(dirname "${BASH_SOURCE[0]}")/../../../.."
# Each assignment stands alone so that set -e ends this script when either command fails, before
# it prints a line.
commit=$(bash bazel/image/status-release.sh)
order=$(bash scripts/daemon-contract-order.sh --stamp HEAD)
printf '%s\n' "$commit"
printf 'STABLE_IMAGE_REVISION %s\n' "${commit#STABLE_LEGION_COMMIT }"
printf 'STABLE_IMAGE_CONTRACT_ORDER %s\n' "$order"
# Bazel reads a status line as its key, a space and its value, and drops a line that holds no space,
# so an empty version keeps its space: a key Bazel dropped would leave its x_def unresolved.
printf 'STABLE_PI_LEGION_VERSION %s\n' "${PI_LEGION_VERSION:-}"
printf 'STABLE_PI_ENVOY_VERSION %s\n' "${PI_ENVOY_VERSION:-}"
printf 'STABLE_IMAGE_VERSION_LABEL %s\n' "$IMAGE_VERSION_LABEL"
