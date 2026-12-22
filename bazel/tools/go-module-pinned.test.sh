#!/usr/bin/env bash
# Tests for go-module-pinned.sh: a red case for each refusal and a green case beside them. Run by
# //bazel/tools:go_module_pinned_test from the harness's copy of the runfiles' main tree.
set -uo pipefail

script=bazel/tools/go-module-pinned.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/go-module-pinned.XXXXXX")
failures=0

# run <name> <want exit> <want text or ""> <sums content> <zips content>
run() {
  local name=$1 want=$2 text=$3 status=0 out
  printf '%s' "$4" > "$work/sums"
  printf '%s' "$5" > "$work/zips"
  out=$(bash "$script" "$work/sums" "$work/zips" 2>&1) || status=$?
  if [ "$status" != "$want" ]; then
    echo "FAIL: $name: exit $status, want $want; output: $out"
    failures=$((failures + 1))
  elif [ -n "$text" ] && [[ $out != *"$text"* ]]; then
    echo "FAIL: $name: exit $status as wanted, but the output does not name '$text': $out"
    failures=$((failures + 1))
  else
    echo "ok: $name (exit $status)"
  fi
}

zip=$'./github.com/!burnt!sushi/toml/@v/v1.2.0.zip\n'
run "an empty sums file pins nothing and refuses" 1 "holds no h1: line" "" "$zip"
run "a zip whose h1: line is present passes, its upper-case path decoded" 0 "" \
  $'github.com/BurntSushi/toml v1.2.0 h1:abc=\ngithub.com/BurntSushi/toml v1.2.0/go.mod h1:def=\n' "$zip"
run "a zip whose module has only a go.mod line refuses, naming it" 1 \
  "github.com/BurntSushi/toml v1.2.0 was downloaded" \
  $'github.com/BurntSushi/toml v1.2.0/go.mod h1:def=\n' "$zip"
run "a zip of another version than the one pinned refuses, naming it" 1 \
  "github.com/BurntSushi/toml v1.2.0 was downloaded" \
  $'github.com/BurntSushi/toml v1.1.0 h1:abc=\n' "$zip"

# The path on stdout, for a caller that drops exactly those zips: an unpinned zip's own line, as
# the zips file gave it, and nothing from a run where every zip is pinned or the sums pin nothing.
out_of() {
  printf '%s' "$1" > "$work/sums"
  printf '%s' "$2" > "$work/zips"
  bash "$script" "$work/sums" "$work/zips" 2> /dev/null
}
for case in \
  "an unpinned zip|$(printf 'github.com/BurntSushi/toml v1.1.0 h1:abc=\n')|${zip%$'\n'}" \
  "a pinned zip|$(printf 'github.com/BurntSushi/toml v1.2.0 h1:abc=\n')|" \
  "a sums file that pins nothing||"; do
  name=${case%%|*}
  rest=${case#*|}
  got=$(out_of "${rest%%|*}" "$zip")
  want=${rest#*|}
  if [ "$got" = "$want" ]; then
    echo "ok: $name: stdout holds $(if [ -n "$want" ]; then echo "its path"; else echo "nothing"; fi)"
  else
    echo "FAIL: $name: stdout is '$got', want '$want'"
    failures=$((failures + 1))
  fi
done
[ "$failures" = 0 ] || { echo "go-module-pinned.test.sh: $failures case(s) failed"; exit 1; }
echo "go-module-pinned.test.sh: every case passed"
