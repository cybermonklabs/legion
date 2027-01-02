#!/bin/sh
set -eu

case ${1:-} in
''|--help)
    printf '%s\n' 'usage: sh build.sh OUTPUT_DIRECTORY [EXTRA_CC_FLAGS...]' >&2
    exit 2
    ;;
esac
output=$1
shift
src=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
mkdir -p -- "$output"
"${CC:-cc}" -std=c11 -Wall -Wextra -Werror -O2 -fPIC -fvisibility=hidden -shared \
    -Wl,-z,defs -I "$src/vendor" "$@" "$src/cgcow.c" -o "$output/cgcow.so"
install -m 0444 "$src/preload.cjs" "$output/preload.cjs"
chmod 0444 "$output/cgcow.so"
