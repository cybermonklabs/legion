#!/usr/bin/env bash
# Apply this project's patch to the pinned cedar-spec checkout, and refuse when the input moved.
#
# cedar-spec pins Lean 4.36.0 and this project pins 4.37.0, Perennial's toolchain, so that the
# Cedar semantics and the Goose translation are checked in one project. Under 4.37.0 one upstream
# proof script fails; upstream.patch repairs that script and nothing else. The digests below bind
# the patch to the exact bytes it was written against: a cedar-spec revision bump, or any other
# edit to a patched file, fails this script instead of silently applying to different code.
set -euo pipefail

usage() { echo "usage: apply-upstream-patch.sh CEDAR_LEAN_DIR" >&2; exit 2; }
[[ $# == 1 ]] || usage
cedar=$1
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)

[[ -d $cedar ]] || { echo "no directory at $cedar" >&2; exit 2; }

# Each line: <sha256 of the file before the patch>  <path under CEDAR_LEAN_DIR>
digests=$here/upstream-base.sha256
[[ -f $digests ]] || { echo "no $digests" >&2; exit 2; }

while read -r want path; do
  [[ -n ${want:-} && -n ${path:-} ]] || continue
  [[ -f $cedar/$path ]] || { echo "patched input missing: $path" >&2; exit 3; }
  got=$(sha256sum "$cedar/$path" | cut -d' ' -f1)
  if [[ $got != "$want" ]]; then
    echo "patched input moved: $path" >&2
    echo "  recorded $want" >&2
    echo "  found    $got" >&2
    echo "Re-read the upstream file, redo the patch against it, and record the new digest." >&2
    exit 3
  fi
done <"$digests"

git -C "$cedar" apply --check "$here/upstream.patch"
git -C "$cedar" apply "$here/upstream.patch"
echo "applied upstream.patch to $cedar"
