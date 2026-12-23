#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cc_id=$script_dir/cc-id.sh
work=$(mktemp -d "${TEST_TMPDIR:?}/cc-id-test.XXXXXX")
trap 'rm -rf "$work"' EXIT

stand_in() {
  local dir=$1 version=$2 cc1=$3
  mkdir -p "$dir"
  cat >"$dir/gcc" <<EOF
#!$BASH
case "\$*" in
  "-print-prog-name=cc1") echo "$cc1" ;;
  *)
    echo "Using built-in specs."
    echo "Configured with: ../src/configure version 9.9 --enable-languages=c"
    [ -z "$version" ] || echo "$version"
    printf -v line '%0200d' 0
    for ((i = 0; i < 5000; i++)); do printf ' %s\\n' "\$line"; done
    ;;
esac
EOF
  chmod +x "$dir/gcc"
}

check() {
  local directory=$1 want_status=$2 want=$3 got status=0
  got=$(PATH="$directory:$PATH" bash "$cc_id" 2>&1) || status=$?
  if [[ $status != "$want_status" || $got != $want ]]; then
    printf 'compiler %s exited %s, want %s; got: %.300s\n' "$directory" "$status" "$want_status" "$got" >&2
    exit 1
  fi
}
printf abc >"$work/cc1"
stand_in "$work/verbose" 'gcc version 99.1.0 (stand-in)' "$work/cc1"
check "$work/verbose" 0 $'gcc version line: gcc version 99.1.0 (stand-in)\ncc1 sha256: ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad'

stand_in "$work/silent" '' "$work/cc1"
check "$work/silent" 1 'cc-id.sh: * -### names no version: Using built-in specs.*'

stand_in "$work/clang" 'Apple clang version 99.0.0 (clang-9900.0.1)' cc1
check "$work/clang" 0 $'gcc version line: Apple clang version 99.0.0 (clang-9900.0.1)\ncc1 sha256: none, gcc -print-prog-name=cc1 names no file (cc1)'

mkdir "$work/empty"
[[ $(PATH="$work/empty" "$BASH" "$cc_id") == 'no gcc on PATH' ]]
