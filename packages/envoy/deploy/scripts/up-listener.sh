#!/bin/bash
set -euo pipefail

cd "$(dirname "$0")/.."
# ENVOY_IMAGE_TAG is required by the compose file; a local start does not care about its value, so
# default it here.
export ENVOY_IMAGE_TAG="${ENVOY_IMAGE_TAG:-local}"
# The checkout's listener image: Bazel builds it and loads it under its built tag, and it is tagged
# as the compose file names it, read from Compose's own resolution, so Compose runs the checkout's
# code and builds nothing.
image=$(docker compose -f compose/listener.compose.yml config --format json |
  python3 -c 'import json, sys; print(json.load(sys.stdin)["services"]["listener"]["image"])')
bazel run //packages/envoy/image:listener_built_load
docker tag legion-built/packages/envoy/image:listener "$image"
docker compose -f compose/listener.compose.yml up -d
