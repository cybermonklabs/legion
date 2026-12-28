#!/usr/bin/env bash
# The arguments, CONFIGURED_TAGS of //bazel/go:defs.bzl, are the build tags that .bazelrc's configurations set.
# Envoy's Go tests build without a configuration's tag when CONFIGURED_TAGS lacks it, and Bazel reports nothing.
set -euo pipefail

diff --label CONFIGURED_TAGS --label .bazelrc -u \
  <(printf '%s\n' "$@" | sort) \
  <(sed -n 's/^[^#].*go\/config:tags=//p' .bazelrc | sort)
