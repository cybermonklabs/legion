#!/usr/bin/env bash
# Build the recorder from the pinned archive and its ordered patches. Bazel fetches the archive.
set -euo pipefail

archive=${1:?expected the pinned strace archive}
output=${2:?expected an output path}
recipe=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
manifest=$(python3 -B - "$recipe/source.json" <<'PY'
import json
import sys

with open(sys.argv[1]) as source:
    pin = json.load(source)
print(pin["version"], pin["archive_size"], pin["archive_sha256"])
for patch in pin["patches"]:
    print(patch["file"], patch["sha256"])
PY
)
read -r version size digest <<<"$manifest"
if [[ $(stat -Lc %s -- "$archive") != "$size" ]]; then
    printf 'Expected a %s-byte strace archive\n' "$size" >&2
    exit 1
fi
printf '%s  %s\n' "$digest" "$archive" | sha256sum --check --strict --quiet

work=$(mktemp -d "${TMPDIR:-/tmp}/prepush-strace.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
tar -xJf "$archive" -C "$work"
src="$work/strace-$version"
while read -r file checksum; do
    [[ -n "$file" && "$file" != */* && "$file" != .* ]] || exit 1
    printf '%s  %s\n' "$checksum" "$recipe/$file" | sha256sum --check --strict --quiet
    patch --directory="$src" -p1 --batch --forward --fuzz=0 < "$recipe/$file"
done <<<"${manifest#*$'\n'}"
(
    cd -- "$src"
    # Bundled Linux headers keep the host's headers out of the build. No debug info means the
    # compiler does not embed the temporary source path in the recorder.
    CC=gcc CFLAGS=-O2 ./configure --enable-mpers=no --enable-stacktrace=no --with-libselinux=no --enable-bundled=yes
    make -j2 SUBDIRS="bundled src"
)
install -D -m 0755 "$src/src/strace" "$output"
