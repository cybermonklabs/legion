#!/usr/bin/env bash
# stamp-version.sh, the stamped half of bun_output (bazel/bun/defs.bzl), over status files of its
# own: `read` writes the value of a key of Bazel's stable status file, empty where the key's line
# has no value or the file has no such line, and refuses a status file it cannot read; `run` runs
# the real output.sh with that value as the command's last argument, so the command gets the value
# just before its output directory, an empty value as an empty argument.
#
#   bash bazel/bun/stamp-version.test.sh
# Bazel runs it as //bazel/bun:stamp_version_test, with the declared tar output.sh copies with.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
stamp=$here/stamp-version.sh
output_sh=$here/output.sh
work=$(mktemp -d)
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT

failed=0
check() {
  if [ "$2" = "$3" ]; then
    echo "PASS: $1"
  else
    printf 'FAIL: %s\n  want: %q\n  got:  %q\n' "$1" "$3" "$2"
    failed=1
  fi
}

# reads <status lines> <key>: the value file `read` writes for the key, with its status.
reads() {
  local status_file=$work/stable-status.txt value_file=$work/value status=0
  printf '%s' "$1" >"$status_file"
  rm -f "$value_file"
  bash "$stamp" read "$status_file" "$2" "$value_file" 2>"$work/read.stderr" || status=$?
  printf '%s [%s]' "$status" "$(cat "$value_file" 2>/dev/null || echo none)"
}

status_lines='BUILD_HOST ci
STABLE_FIXTURE_VERSION_LABEL ci
STABLE_FIXTURE_VERSION 1.2.3
STABLE_EMPTY_VERSION 
BUILD_USER ci
'
check "a key's value is written" "$(reads "$status_lines" STABLE_FIXTURE_VERSION)" "0 [1.2.3]"
check "a key whose line holds no value gives an empty value" "$(reads "$status_lines" STABLE_EMPTY_VERSION)" "0 []"
check "a key the file holds no line of gives an empty value" "$(reads "$status_lines" STABLE_ABSENT_VERSION)" "0 []"
check "a key is matched whole, not as the start of a longer key" \
  "$(reads 'STABLE_FIXTURE_VERSION_LABEL ci
' STABLE_FIXTURE_VERSION)" "0 []"
check "a value keeps its inner spaces" "$(reads 'STABLE_FIXTURE_VERSION a b
' STABLE_FIXTURE_VERSION)" "0 [a b]"

status=0
bash "$stamp" read "$work/missing-status.txt" STABLE_FIXTURE_VERSION "$work/value" 2>"$work/read.stderr" || status=$?
check "a status file it cannot read is refused by name" "$status $(cat "$work/read.stderr")" \
  "2 stamp-version.sh: cannot read the stable status file $work/missing-status.txt"

# The command output.sh runs: it records each argument it gets, one a line, in its output
# directory, its last argument.
mkdir -p "$work/root/bin"
cat >"$work/root/record.sh" <<'EOF'
out=${*: -1}
printf '%s\n' "$@" >"$out/args"
EOF
printf '#!/bin/sh\nexit 0\n' >"$work/root/bin/bun"
printf 'publish() { :; }\n"$@"\n' >"$work/root/publisher.sh"
: >"$work/root/install.tar"
printf '%s\n' record.sh >"$work/root/files"
chmod +x "$work/root/bin/bun"

# runs <name> <value>: the arguments the command got when `run` passed it the value.
runs() {
  local status=0
  printf '%s\n' "$2" >"$work/root/$1.value"
  (cd "$work/root" && PATH=/usr/bin:/bin:$PATH bash "$stamp" run "$1.value" "$output_sh" \
    bin/bun publisher.sh install.tar files "out/$1" bash record.sh) 2>"$work/$1.stderr" || status=$?
  if [ "$status" != 0 ]; then
    printf 'exit %s: %s' "$status" "$(cat "$work/$1.stderr")"
    return
  fi
  cat "$work/root/out/$1/args"
}

check "the value is the command's argument just before its output directory" \
  "$(runs given 1.2.3)" "1.2.3
$work/root/out/given"
check "an empty value is an empty argument just before the output directory" \
  "$(runs empty "")" "
$work/root/out/empty"

exit "$failed"
