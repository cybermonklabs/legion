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

platform=" $(uname -s | tr '[:upper:]' '[:lower:]') unix gc cgo "
case $(uname -m) in
  x86_64) platform+="amd64 " ;;
  aarch64 | arm64) platform+="arm64 " ;;
esac

holds() {
  local rest=$1 value="" tag
  while [[ $rest =~ [A-Za-z0-9_.]+ ]]; do
    tag=${BASH_REMATCH[0]}
    value+=${rest%%"$tag"*}
    rest=${rest#*"$tag"}
    if [[ $platform == *" $tag "* || $tag == go1.* ]]; then value+=1; else value+=0; fi
  done
  (($value$rest))
}

excluded=""
while read -r file constraint; do
  holds "$constraint" || excluded+=" $file"
done < <(awk '
  FNR == 1 { head = 1 }
  /^package / { head = 0 }
  head && /^\/\/go:build / { print FILENAME, substr($0, length("//go:build ") + 1) }
' "$package"/*_test.go)

awk -v skipped="$*" -v excluded="$excluded" '
  BEGIN {
    count = split(skipped, names, " ")
    for (i = 1; i <= count; i++) skip[names[i]] = 1
    count = split(excluded, names, " ")
    for (i = 1; i <= count; i++) off[names[i]] = 1
  }
  FILENAME !~ /_test\.go$/ { held[$1]++; total++; next }
  /^func (Test|Fuzz|Example)([^a-z(][A-Za-z0-9_]*)?\(/ {
    name = $2
    sub(/\(.*/, "", name)
    if (name == "TestMain") next
    if (declared[name] != "built") declared[name] = FILENAME in off ? "excluded" : "built"
  }
  END {
    for (name in declared) {
      wanted = name in skip ? 0 : 1
      found = held[name] + 0
      if (found == wanted || wanted && !found && declared[name] == "excluded") continue
      printf "%s is in %d slices, want %d\n", name, found, wanted
      bad++
    }
    for (name in held) if (!(name in declared)) { printf "%s is in a slice and in no test file\n", name; bad++ }
    if (!total) { print "the slices hold no test"; bad++ }
    if (bad) exit 1
    printf "%d tests, each in one slice\n", total
  }
' "${slices[@]}" "$package"/*_test.go
