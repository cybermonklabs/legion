#!/usr/bin/env bash
# Fetch the history used by the standalone comparison checks without downloading old file contents.
set -euo pipefail

args=(--quiet --no-tags --filter=blob:none)
if [ "$(git rev-parse --is-shallow-repository)" = true ]; then
  args+=(--unshallow)
fi
exec timeout --kill-after=5s 30s git fetch "${args[@]}" origin "$(git rev-parse HEAD)" \
  '+refs/heads/main:refs/remotes/origin/main' \
  '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'
