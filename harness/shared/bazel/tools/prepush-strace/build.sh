#!/bin/sh
set -euo pipefail

archive="$PWD/$1"
manifest="$PWD/$2"
patches="$PWD/$3"
output="$PWD/$4"
busybox="$PWD/$5"
loader="$PWD/$6"
make_bin="$PWD/$7"
patch_bin="$PWD/$8"
zig="$PWD/$9"
target=${10}

work=$("$busybox" mktemp -d "$PWD/prepush-strace.XXXXXXXX")
trap '"$busybox" rm -rf -- "$work"' EXIT
"$busybox" mkdir -p "$work/bin" "$work/home" "$work/tmp"
"$busybox" --install -s "$work/bin"
export PATH="$work/bin" HOME="$work/home" TMPDIR="$work/tmp"
export CONFIG_SHELL="$work/bin/sh" CONFIG_SITE=/dev/null SHELL="$work/bin/sh"
export ZIG_GLOBAL_CACHE_DIR="$work/zig-global" ZIG_LOCAL_CACHE_DIR="$work/zig-local"

read -r version size digest < "$manifest"
if [ "$(stat -Lc %s -- "$archive")" != "$size" ]; then
    printf 'Expected a %s-byte strace archive\n' "$size" >&2
    exit 1
fi
printf '%s  %s\n' "$digest" "$archive" | sha256sum -cs
xzcat "$archive" | tar -xf - -C "$work"
src="$work/strace-$version"
{
    read -r header
    while read -r file checksum; do
        case "$file" in ''|*/*|.*) exit 1;; esac
        printf '%s  %s\n' "$checksum" "$patches/$file" | sha256sum -cs
        "$loader" "$patch_bin" --directory="$src" -p1 --batch --forward --fuzz=0 < "$patches/$file"
    done
} < "$manifest"

printf '#!%s\nexec "%s" "%s" "$@"\n' "$SHELL" "$loader" "$make_bin" > "$work/bin/make"
chmod +x "$work/bin/make"
cd "$src"
# These release helpers run directly from Makefile recipes rather than through $(SHELL).
for helper in src/generate_sen.sh src/gen_bpf_attr_check.sh src/xlat/gen.sh; do
    sed -i "1c\\#!$SHELL" "$helper"
done
machine=${target%%-*}
if [ "$(uname -m)" != "$machine" ]; then
    printf 'prepush_strace: %s requires a native %s build worker\n' "$target" "$machine" >&2
    exit 1
fi
cc="$zig cc -target $target"
MAKE="$work/bin/make" CC="$cc" CC_FOR_BUILD="$cc" AR="$zig ar" RANLIB="$zig ranlib" \
    CFLAGS="-O2 -g0 -ffile-prefix-map=$work=." LDFLAGS=-s \
    "$SHELL" ./configure --build="$machine-unknown-linux-gnu" --disable-maintainer-mode --enable-mpers=no \
        --enable-stacktrace=no --with-libselinux=no --enable-bundled=yes
make SHELL="$SHELL" MAKE="$work/bin/make" -j2 SUBDIRS="bundled src"
install -D -m 0755 "$src/src/strace" "$output"
