#!/usr/bin/env bash
set -euo pipefail

diff --label CONFIGURED_TAGS --label .bazelrc -u \
  <(printf '%s\n' "$@" | sort) \
  <(sed -n 's/^[^#].*go\/config:tags=//p' .bazelrc | sort)
