#!/usr/bin/env bash
# Prints the lines setup-bazel adds to ~/.bazelrc for CI's sandbox: the option lines of FILE
# (sandbox.bazelrc beside this script by default), and LEGION_TEST_SANDBOX, which names
# linux-sandbox and the first 12 hex digits of the SHA-256 of those option lines. The variable is
# in every test's key, so a change to an option changes every test's key. The lines are taken as
# Bazel reads them, in their order: a comment, from a `#` at the start of a line or after a space,
# and the spaces around a line are dropped, so a change to a comment or that spacing changes none.
#
# Usage: sandbox-rc.sh [FILE]
set -euo pipefail
file=${1:-"$(dirname "${BASH_SOURCE[0]}")/sandbox.bazelrc"}
if [ ! -r "$file" ]; then
  echo "sandbox-rc.sh: cannot read $file" >&2
  exit 1
fi
options=$(sed -E -e 's/(^|[[:space:]])#.*$//' -e 's/^[[:space:]]+//' -e 's/[[:space:]]+$//' -e '/^$/d' "$file")
if [ -z "$options" ]; then
  echo "sandbox-rc.sh: $file holds no option line" >&2
  exit 1
fi
digest=$(printf '%s\n' "$options" | sha256sum | cut -c1-12)
if [[ ! $digest =~ ^[0-9a-f]{12}$ ]]; then
  echo "sandbox-rc.sh: no SHA-256 digest of the option lines of $file (got '$digest')" >&2
  exit 1
fi
printf '%s\n' "$options"
printf 'test --test_env=LEGION_TEST_SANDBOX=linux-sandbox-%s\n' "$digest"
