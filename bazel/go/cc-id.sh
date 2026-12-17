#!/usr/bin/env bash
# cc-id.sh: the identity of the C compiler go compiles cgo packages with, gcc on PATH (go's default
# CC), as two lines: the version line of `gcc -### -x c -c -`, found as go finds it for the key of
# each cgo package (cmd/go/internal/work/buildid.go, gccToolID), and the SHA-256 of the compiler
# proper, cc1, which a rebuild of one release changes. Where gcc names no cc1 file, as Apple's clang
# installed as gcc does, the second line says so and the version line alone keys the cache. Where
# PATH has no gcc it says so, and go builds with cgo off. go_build_cache_repository
# (build_cache.bzl) writes it into the file that keys the shared build cache's action, and the
# action prints it again and refuses to build when the two differ.
set -euo pipefail

if ! gcc=$(command -v gcc); then
  echo "no gcc on PATH"
  exit 0
fi
# The driver's whole output is read before it is parsed: an awk that stops reading at the version
# line leaves gcc a closed pipe for the lines after it, and pipefail turns its SIGPIPE into this
# script's exit 141 with no identity.
out=$(LC_ALL=C "$gcc" -### -x c -c - </dev/null 2>&1) || { echo "cc-id.sh: $gcc -### failed: $out" >&2; exit 1; }
version=$(awk '!found {
  for (i = 1; i < NF; i++) {
    if ($i ~ /:$/) break
    if ($i == "version" && $(i + 1) ~ /^[0-9]/) { print; found = 1; break }
  }
}' <<<"$out")
[ -n "$version" ] || { echo "cc-id.sh: $gcc -### names no version: $out" >&2; exit 1; }
cc1=$(LC_ALL=C "$gcc" -print-prog-name=cc1)
echo "gcc version line: $version"
if [ -f "$cc1" ]; then
  echo "cc1 sha256: $(sha256sum "$cc1" | cut -d ' ' -f 1)"
else
  echo "cc1 sha256: none, gcc -print-prog-name=cc1 names no file ($cc1)"
fi
