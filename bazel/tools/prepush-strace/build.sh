#!/usr/bin/env bash
set -euo pipefail

archive=${1:?expected the pinned strace archive}
output="$PWD/${2:?expected an output path}"
make_bin="$PWD/${3:?expected the pinned make binary}"
make_loader="$PWD/${4:?expected the pinned make loader}"
zig="$PWD/${5:?expected the pinned Zig binary}"
cc="$PWD/${6:?expected the pinned C compiler wrapper}"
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
printf '#!/bin/sh\nexec "%s" "%s" "$@"\n' "$make_loader" "$make_bin" >"$work/make"
chmod +x "$work/make"
tar -xJf "$archive" -C "$work"
src="$work/strace-$version"
while read -r file checksum; do
    [[ -n "$file" && "$file" != */* && "$file" != .* ]] || exit 1
    printf '%s  %s\n' "$checksum" "$recipe/$file" | sha256sum --check --strict --quiet
    patch --directory="$src" -p1 --batch --forward --fuzz=0 < "$recipe/$file"
done <<<"${manifest#*$'\n'}"
(
    cd -- "$src"
    export LEGION_ZIG="$zig" TEST_TMPDIR="$work"
    MAKE="$work/make" CC="$cc" CC_FOR_BUILD="$cc" AR="$zig ar" RANLIB="$zig ranlib" \
        CFLAGS="-O2 -std=gnu17 -ffile-prefix-map=$work=." \
        ./configure --disable-maintainer-mode --enable-mpers=no --enable-stacktrace=no --with-libselinux=no --enable-bundled=yes
    "$work/make" MAKE="$work/make" -j2 SUBDIRS="bundled src"
)
install -D -m 0755 "$src/src/strace" "$output"
