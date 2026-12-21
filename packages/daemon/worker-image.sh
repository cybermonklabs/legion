#!/usr/bin/env bash
# Build the worker as a requires-docker test. Bazel supplies the contract order and the
# paths of its module, Bun and release-archive inputs. The image is not published.
set -euo pipefail

fail() { printf 'worker-image.sh: %s\n' "$*" >&2; exit 1; }
[ "$#" -gt 0 ] || { echo 'usage: worker-image.sh <docker buildx build arguments> <context>' >&2; exit 2; }

stamp=${TEST_SRCDIR:?}/${WORKER_CONTRACT_ORDER_FILE:?}
order=$(cat "$stamp") || fail "cannot read the contract order at $stamp"
[[ $order =~ ^v1:([A-Za-z0-9_-]+(,[A-Za-z0-9_-]+)*)?$ ]] ||
  fail 'expected LEGION_CONTRACT_ORDER from --workspace_status_command=bazel/go/contract-order-status.sh'
export LEGION_CONTRACT_ORDER=$order
export PI_LEGION_VERSION=${PI_LEGION_VERSION-} PI_ENVOY_VERSION=${PI_ENVOY_VERSION-}
export WORKER_BUN_INSTALL_DIR=${WORKER_BUN_INSTALL%/*}
export WORKER_CODEGRAPH_PLUGIN_INSTALL_DIR=${WORKER_CODEGRAPH_PLUGIN_INSTALL%/*}
export WORKER_CODEGRAPH_CLI_INSTALL_DIR=${WORKER_CODEGRAPH_CLI_INSTALL%/*}
export WORKER_VENDOR_DIR=${WORKER_VENDOR_MARKER%/*/*}

scratch=$(mktemp -d "${TEST_TMPDIR:?}/worker-image.XXXXXXXX")
tag="legion-worker:test-${scratch##*.}"
cleanup() {
  local status=$?
  if docker image inspect "$tag" >/dev/null 2>&1 && ! docker image rm "$tag" >/dev/null; then
    printf 'worker-image.sh: could not remove %s\n' "$tag" >&2
    [ "$status" -ne 0 ] || status=1
  fi
  rm -rf "$scratch"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
export DOCKER_CONFIG="$scratch/docker"
mkdir "$DOCKER_CONFIG"
unset BUILDX_BUILDER DOCKER_CONTEXT
printf 'worker-image.sh: %s; LEGION_CONTRACT_ORDER=%s\n' "$tag" "$LEGION_CONTRACT_ORDER"
bash bazel/images/build-offline.sh --tag "$tag" "$@"
