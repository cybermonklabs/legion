#!/bin/sh
set -u
LC_ALL=C
export LC_ALL
umask 022

usage() {
  echo "usage: tar-check.sh TAR kernel|enosys|any LABEL | tar-check.sh --imports TAR" >&2
  exit 2
}

imports() {
  tar_file=$1
  if ! command -v readelf > /dev/null 2>&1 || ! command -v nm > /dev/null 2>&1; then
    echo "tar-check (imports): readelf and nm are needed, and this host lacks one of them" >&2
    exit 2
  fi
  if ! program_headers=$(readelf -lW "$tar_file" 2>&1); then
    printf 'tar-check (imports): readelf -l %s:\n%s\n' "$tar_file" "$program_headers"
    exit 2
  fi
  interp=$(printf '%s\n' "$program_headers" | grep -E '^[[:space:]]*INTERP[[:space:]]|Requesting program interpreter')
  if [ -n "$interp" ]; then
    printf 'tar-check (imports): readelf -l %s: PT_INTERP:\n%s\n' "$tar_file" "$interp"
  else
    printf 'tar-check (imports): readelf -l %s: no PT_INTERP\n' "$tar_file"
  fi
  if ! undefined=$(nm -D --undefined-only "$tar_file" 2>&1); then
    printf 'tar-check (imports): nm -D --undefined-only %s:\n%s\n' "$tar_file" "$undefined"
    exit 2
  fi
  openat2=$(printf '%s\n' "$undefined" | grep -E '[[:space:]]openat2(@|$)')
  if [ -n "$openat2" ]; then
    printf 'tar-check (imports): nm -D --undefined-only %s: openat2 is imported:\n%s\n' "$tar_file" "$openat2"
  else
    printf 'tar-check (imports): nm -D --undefined-only %s: no openat2 among %s line(s):\n%s\n' \
      "$tar_file" "$(printf '%s\n' "$undefined" | grep -c .)" "$(printf '%s\n' "$undefined" | sed -n '1,3p')"
  fi
  if [ -z "$interp" ] || [ -z "$openat2" ]; then
    echo "tar-check: imports PASS"
    exit 0
  fi
  echo "tar-check (imports): $tar_file has a PT_INTERP and imports openat2, so a C library's openat2 answers in place of gnulib's"
  echo "tar-check: imports FAIL"
  exit 1
}

if [ "$#" -eq 2 ] && [ "$1" = --imports ]; then
  imports "$2"
fi
[ "$#" -eq 3 ] || usage
tar_bin=$1
path=$2
label=$3
case $path in kernel | enosys | any) ;; *) usage ;; esac
case $label in '' | *[!A-Za-z0-9._-]*) usage ;; esac

note() { printf 'tar-check (%s): %s\n' "$label" "$*"; }
result() { printf 'tar-check: %s %s %s\n' "$label" "$1" "$2"; }

note "id: $(id)"
note "tar: $tar_bin: $("$tar_bin" --version 2>&1 | sed -n 1p)"

if [ -z "${OPENAT2_ENOSYS:-}" ] || [ ! -x "$OPENAT2_ENOSYS" ]; then
  note "OPENAT2_ENOSYS names no program (${OPENAT2_ENOSYS:-unset}), so there is no probe: this run proves nothing"
  exit 3
fi
answer=$("$OPENAT2_ENOSYS" probe 2>&1)
note "probe: $answer"
case $answer in
  *"= a file descriptor") answered=kernel ;;
  *"= -1 errno 38 "*) answered=enosys ;;
  *) answered=other ;;
esac
if [ "$answered" = other ] || { [ "$path" != any ] && [ "$path" != "$answered" ]; }; then
  note "the probe's answer does not match PATH $path: this run proves nothing"
  exit 3
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/tar-check.XXXXXX") || exit 2
trap 'cd / && rm -rf "$work"' EXIT
cd "$work" || exit 2
mkdir -p src/a/b/c out1 out2
head -c 4096 /dev/urandom > src/a/b/c/f1
head -c 4096 /dev/urandom > src/a/b/f2
chmod 0755 src/a/b/f2
head -c 4096 /dev/urandom > src/a/f3

run() {
  "$@" > run.out 2>&1
  status=$?
  note "\$ $* -> exit $status"
  if [ -s run.out ]; then sed 's/^/    /' run.out; fi
}

failed=0
case_result() {
  if [ "$2" -eq 0 ]; then
    result "$1" pass
  else
    result "$1" fail
    failed=1
  fi
}

modes() {
  (cd "$1" && find . -exec stat -c '%n %a' {} + | sort)
}

same_tree() {
  if ! diff -r src "$1" > diff.out 2>&1; then
    note "diff -r src $1:"
    sed 's/^/    /' diff.out
    return 1
  fi
  modes "$1" > modes.got
  if ! cmp -s modes.src modes.got; then
    note "the modes under $1 differ from src's:"
    diff modes.src modes.got | sed 's/^/    /'
    return 1
  fi
  note "$1 has the names, contents and modes of src"
}

run "$tar_bin" -cf t.tar -C src .
case_result create "$status"
run "$tar_bin" -xf t.tar -C out1
case_result extract "$status"
run "$tar_bin" -czf t.tgz -C src .
case_result create-gzip "$status"
run "$tar_bin" -xzf t.tgz -C out2
case_result extract-gzip "$status"
run "$tar_bin" -cf n.tar -C src a/b/c/f1
case_result create-nested "$status"
run "$tar_bin" -tf n.tar
listed=$(cat run.out)
if [ "$status" -eq 0 ] && [ "$listed" = a/b/c/f1 ]; then case_result list-nested 0; else case_result list-nested 1; fi
modes src > modes.src
same_tree out1
case_result tree-plain "$?"
same_tree out2
case_result tree-gzip "$?"

jail() {
  kind=$1
  target=$2
  if ! mkdir -p "$kind/outside" "$kind/ext" "$kind/src1" "$kind/src2/x"; then
    note "jail-$kind: mkdir failed to create the fixture directories"
    case_result "jail-$kind" 1
    return
  fi
  if ! ln -s "$target" "$kind/src1/x"; then
    note "jail-$kind: ln failed to plant $kind/src1/x"
    case_result "jail-$kind" 1
    return
  fi
  if ! echo planted > "$kind/src2/x/f"; then
    note "jail-$kind: failed to write $kind/src2/x/f"
    case_result "jail-$kind" 1
    return
  fi
  run "$tar_bin" -cf "$kind/a1.tar" -C "$kind/src1" x
  made1=$status
  run "$tar_bin" -cf "$kind/a2.tar" -C "$kind/src2" x/f
  made2=$status
  run "$tar_bin" -xf "$kind/a1.tar" -C "$kind/ext"
  first=$status
  link=$(readlink "$kind/ext/x")
  note "jail-$kind: x reads back as '$link', and its archived target is '$target'"
  if [ ! -d "$kind/outside" ]; then
    note "jail-$kind: $kind/outside is not a directory before the second extraction"
    case_result "jail-$kind" 1
    return
  fi
  if [ ! -L "$kind/ext/x" ]; then
    note "jail-$kind: $kind/ext/x is not a link before the second extraction"
    case_result "jail-$kind" 1
    return
  fi
  run "$tar_bin" -xf "$kind/a2.tar" -C "$kind/ext"
  second=$status
  if [ -e "$kind/outside/f" ] || [ -L "$kind/outside/f" ]; then
    note "jail-$kind: $kind/outside/f exists: the second extraction wrote outside the extraction folder"
    result "jail-$kind" escaped
    failed=1
  elif [ "$made1" -eq 0 ] && [ "$made2" -eq 0 ] && [ "$first" -eq 0 ] && [ "$link" = "$target" ] && [ "$second" -eq 2 ]; then
    result "jail-$kind" pass
  else
    note "jail-$kind: archives made with exit $made1 and $made2, first extraction exit $first, second extraction exit $second"
    result "jail-$kind" fail
    failed=1
  fi
}
jail rel ../outside
jail abs "$work/abs/outside"

if [ "$failed" -eq 0 ]; then
  echo "tar-check: $label PASS"
else
  echo "tar-check: $label FAIL"
fi
exit "$failed"
