#!/usr/bin/env bash
# Prints the sandbox options that setup-bazel adds to ~/.bazelrc. The /etc/hosts and
# /etc/resolv.conf mount paths include digests of the files' bytes. LEGION_TEST_SANDBOX
# includes a digest of all the printed options above it and goes in every test's cache
# key. Changing either file's bytes changes that key.
#
# The script reads FILE (sandbox.bazelrc beside this script by default), drops comments
# and surrounding space, and keeps the option order. It refuses quotes in options and
# backslashes anywhere in FILE because they can change where Bazel reads a comment or
# line break.
#
# Usage: sandbox-rc.sh [FILE]
set -euo pipefail
script_dir=$(dirname -- "${BASH_SOURCE[0]}")
file=${1:-"$script_dir/sandbox.bazelrc"}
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

mount_dir=${LEGION_NAME_FILES_DIR:-/tmp/legion-name-files}
if [[ $mount_dir != /* ]]; then
  mount_dir=$PWD/$mount_dir
fi
if [[ $mount_dir == *[[:space:]:#\"\'\\]* ]]; then
  printf 'sandbox-rc.sh: cannot represent mount directory %q in a mount option\n' "$mount_dir" >&2
  exit 1
fi
mkdir -p -- "$mount_dir"
tmp=''
trap 'if [[ -n $tmp ]]; then rm -f -- "$tmp"; fi' EXIT
name_digests=()
for name in hosts resolv.conf; do
  tmp=$(mktemp -- "$mount_dir/.$name.XXXXXXXX")
  cp -- "$script_dir/name-files/$name" "$tmp"
  chmod 0444 -- "$tmp"
  file_digest=$(sha256sum < "$tmp" | cut -c1-12)
  installed=$mount_dir/$name-$file_digest
  mv -fT -- "$tmp" "$installed"
  tmp=''
  name_digests+=("$file_digest")
  mount_line=$(printf 'build --sandbox_add_mount_pair=%s:/etc/%s\n' "$installed" "$name")
  options+=$'\n'"$mount_line"
done
name_files_line=$(printf 'build --test_env=LEGION_SANDBOX_NAME_FILES=%s-%s\n' "${name_digests[@]}")
options+=$'\n'"$name_files_line"

digest=$(printf '%s\n' "$options" | sha256sum | cut -c1-12)
if [[ ! $digest =~ ^[0-9a-f]{12}$ ]]; then
  echo "sandbox-rc.sh: no SHA-256 digest of the option lines of $file (got '$digest')" >&2
  exit 1
fi
printf '%s\n' "$options"
printf 'test --test_env=LEGION_TEST_SANDBOX=linux-sandbox-%s\n' "$digest"
