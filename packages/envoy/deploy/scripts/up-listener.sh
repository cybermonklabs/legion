#!/bin/bash
set -euo pipefail

cd "$(dirname "$0")/.."
# ENVOY_IMAGE_TAG is required by the compose file; a local build doesn't care
# about its value, so default it here.
export ENVOY_IMAGE_TAG="${ENVOY_IMAGE_TAG:-local}"
# The compose file's context is the repository, not the caller's working directory.
DISPATCH_BUILD=$(git -C ../../.. rev-parse HEAD)
SOURCE_DATE_EPOCH=$(git -C ../../.. log -1 --format=%ct "$DISPATCH_BUILD")
export DISPATCH_BUILD SOURCE_DATE_EPOCH
docker compose -f compose/listener.compose.yml up -d --build
