#!/bin/bash
set -euo pipefail

host="${1:?usage: sync-host.sh user@host}"
root="$(cd "$(dirname "$0")/../../../.." && pwd)"
# The image builds from the whole checkout with Bazel (//packages/envoy/image:listener), so a
# remote host cannot build it from a partial sync. Remote hosts run a pinned
# ghcr.io/cybermonklabs/legion/envoy tag (ENVOY_IMAGE_TAG); sync only the
# compose files and scripts they need to pull and run it.
# rsync creates only the final path component, so make the parent tree first.
ssh "$host" 'mkdir -p ~/legion/default/packages/envoy'
rsync -az --delete "$root/packages/envoy/deploy/" "$host:~/legion/default/packages/envoy/deploy/"
