#!/usr/bin/env bash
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
printf 'test --test_env=LEGION_TEST_SANDBOX=linux-sandbox-%s\n' "$digest"
