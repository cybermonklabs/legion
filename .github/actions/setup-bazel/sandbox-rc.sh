#!/usr/bin/env bash
# Prints the lines setup-bazel adds to ~/.bazelrc for CI's sandbox: the option lines of FILE
# (sandbox.bazelrc beside this script by default), and LEGION_TEST_SANDBOX, which names
# linux-sandbox and the first 12 hex digits of the SHA-256 of those option lines. The variable is
# in every test's key, so a change to an option changes every test's key. Each line is cut at its
# first `#`, where Bazel starts a comment unless the `#` is quoted or escaped, and the spaces around
# it are dropped, in the lines' order; so a change to a comment or that spacing changes no key. A
# quote or a backslash would make Bazel read the file otherwise (a quoted or escaped `#` starts no
# comment, and a line that ends in `\` joins the next, the printed LEGION_TEST_SANDBOX line among
# them), so the script refuses an option line with a quote and any line with a backslash.
#
# Usage: sandbox-rc.sh [FILE]
set -euo pipefail
file=${1:-"$(dirname "${BASH_SOURCE[0]}")/sandbox.bazelrc"}
if [ ! -r "$file" ]; then
  echo "sandbox-rc.sh: cannot read $file" >&2
  exit 1
fi
if refused=$(grep -n -F -e "\\" "$file"); then
  printf 'sandbox-rc.sh: %s has a backslash, which Bazel reads as an escape or a line join:\n%s\n' "$file" "$refused" >&2
  exit 1
fi
if refused=$(sed -e 's/#.*$//' "$file" | grep -n "[\"']"); then
  printf 'sandbox-rc.sh: %s has a quote in an option line, which Bazel reads as quoting:\n%s\n' "$file" "$refused" >&2
  exit 1
fi
options=$(sed -E -e 's/#.*$//' -e 's/^[[:space:]]+//' -e 's/[[:space:]]+$//' -e '/^$/d' "$file")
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
printf 'build:test-env --test_env=LEGION_TEST_SANDBOX=linux-sandbox-%s\n' "$digest"
