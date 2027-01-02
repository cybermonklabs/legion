#!/usr/bin/env bash
set -euo pipefail

slices=()
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  slices+=("$1")
  shift
done
if [ "$#" -lt 2 ] || [ "${#slices[@]}" -eq 0 ]; then
  echo "usage: test-slices-check.sh <slice's test names>... -- <package directory> [<skipped test>...]" >&2
  exit 2
fi
package=$2
shift 2

awk -v skipped="$*" '
  BEGIN {
    count = split(skipped, names, " ")
    for (i = 1; i <= count; i++) skip[names[i]] = 1
  }
  FNR == 1 { constrained = 0 }
  FILENAME !~ /_test\.go$/ { held[$1]++; total++; next }
  /^\/\/go:build / { constrained = 1 }
  /^func (Test|Fuzz|Example)([^a-z(][A-Za-z0-9_]*)?\(/ {
    name = $2
    sub(/\(.*/, "", name)
    if (name == "TestMain") next
    if (declared[name] != "plain") declared[name] = constrained ? "constrained" : "plain"
  }
  END {
    for (name in declared) {
      wanted = name in skip ? 0 : 1
      found = held[name] + 0
      if (found == wanted || wanted && !found && declared[name] == "constrained") continue
      printf "%s is in %d slices, want %d\n", name, found, wanted
      bad++
    }
    for (name in held) if (!(name in declared)) { printf "%s is in a slice and in no test file\n", name; bad++ }
    if (!total) { print "the slices hold no test"; bad++ }
    if (bad) exit 1
    printf "%d tests, each in one slice\n", total
  }
' "${slices[@]}" "$package"/*_test.go
