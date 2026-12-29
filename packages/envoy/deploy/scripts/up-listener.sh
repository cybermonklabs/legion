#!/bin/bash
set -euo pipefail

cd "$(dirname "$0")/.."
export ENVOY_IMAGE_TAG="${ENVOY_IMAGE_TAG:-local}"
docker compose -f compose/listener.compose.yml up -d --build
