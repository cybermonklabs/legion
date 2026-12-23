#!/usr/bin/env bash
set -euo pipefail

if ! gcc=$(command -v gcc); then
  echo 'no gcc on PATH'
  exit 0
fi

# Read the whole response so a verbose driver does not get SIGPIPE after its version line.
out=$(LC_ALL=C "$gcc" -### -x c -c - </dev/null 2>&1) || { echo "cc-id.sh: $gcc -### failed: $out" >&2; exit 1; }
version=$(awk '!found {
  for (i = 1; i < NF; i++) {
    if ($i ~ /:$/) break
    if ($i == "version" && $(i + 1) ~ /^[0-9]/) { print; found = 1; break }
  }
}' <<<"$out")
[ -n "$version" ] || { echo "cc-id.sh: $gcc -### names no version: $out" >&2; exit 1; }
cc1=$(LC_ALL=C "$gcc" -print-prog-name=cc1)
printf 'gcc version line: %s\n' "$version"
if [[ $cc1 == /* && -f $cc1 ]]; then
  digest=$(sha256sum "$cc1")
  printf 'cc1 sha256: %s\n' "${digest%% *}"
else
  printf 'cc1 sha256: none, gcc -print-prog-name=cc1 names no file (%s)\n' "$cc1"
fi
