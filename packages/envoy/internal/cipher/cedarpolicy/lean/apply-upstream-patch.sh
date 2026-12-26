#!/usr/bin/env bash
# Apply upstream.patch to the pinned cedar-spec checkout, and refuse when the input moved.
#
# upstream-base.sha256 binds the patch to the bytes it was written against, and
# upstream-patched.sha256 binds the result. The second check is not redundant: from a subdirectory
# of a repository, `git apply` skips a path it takes to be outside that directory and exits 0.
set -euo pipefail

[[ $# == 1 ]] || { echo "usage: apply-upstream-patch.sh CEDAR_LEAN_DIR" >&2; exit 2; }
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
cedar=$(cd -- "$1" && pwd)

check() { # digest file, what a mismatch means
  local want path got n=0
  while read -r want path; do
    [[ -f $cedar/$path ]] || { echo "$2: $path is missing" >&2; exit 3; }
    got=$(sha256sum "$cedar/$path" | cut -d' ' -f1)
    [[ $got == "$want" ]] || { printf '%s: %s\n  recorded %s\n  found    %s\n' "$2" "$path" "$want" "$got" >&2; exit 3; }
    n=$((n + 1))
  done <"$here/$1"
  [[ $n -gt 0 ]] || { echo "$1 records no file" >&2; exit 2; }
}

check upstream-base.sha256 "patched input moved"
root=$(git -C "$cedar" rev-parse --show-toplevel)
prefix=$(git -C "$cedar" rev-parse --show-prefix)
git -C "$root" apply --directory="$prefix" "$here/upstream.patch"
check upstream-patched.sha256 "the patch did not produce the recorded file"
echo "applied upstream.patch to $cedar"
