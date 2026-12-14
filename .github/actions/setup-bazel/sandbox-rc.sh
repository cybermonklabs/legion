#!/usr/bin/env bash
# Prints the lines setup-bazel adds to ~/.bazelrc for CI's sandbox: the option lines of FILE
# (sandbox.bazelrc beside this script by default), and LEGION_TEST_SANDBOX, which names
# linux-sandbox and the first 12 hex digits of the SHA-256 of those option lines. The variable is
# in every test's key, so a change to an option changes every test's key; comments and blank lines
# are left out of the digest, so a change to one changes none.
#
# Usage: sandbox-rc.sh [FILE]
set -euo pipefail
file=${1:-"$(dirname "${BASH_SOURCE[0]}")/sandbox.bazelrc"}
options=$(grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' "$file" || true)
if [ -z "$options" ]; then
  echo "sandbox-rc.sh: $file holds no option line" >&2
  exit 1
fi
printf '%s\n' "$options"
printf 'test --test_env=LEGION_TEST_SANDBOX=linux-sandbox-%s\n' "$(printf '%s\n' "$options" | sha256sum | cut -c1-12)"
