#!/usr/bin/env bash
# The packed tarball of a plugin that carries the Go dispatch, read back before its job uploads it:
# it must not hold package/dist/dispatch.js, the TypeScript dispatch. The release's carry puts the
# Legion CLI launcher at bin/dispatch, and legion-cli-release check-packed requires that launcher.
#
#   .github/scripts/release-check-packed-dispatch.sh <tarball>
#
# CI runs it in release.yaml's pi_envoy_build, pi_dispatch_build, claude_envoy_build and
# codex_envoy_build jobs, after the pack step and before the upload.
set -euo pipefail

if [ $# -ne 1 ]; then
  echo "::error::release-check-packed-dispatch.sh takes one tarball; usage: release-check-packed-dispatch.sh <tarball>" >&2
  exit 2
fi
members=$(tar -tzf "$1")
if grep -qxF package/dist/dispatch.js <<<"$members"; then
  echo "::error::$1 holds package/dist/dispatch.js, the TypeScript dispatch, which the Legion CLI launcher at bin/dispatch replaces" >&2
  exit 1
fi
