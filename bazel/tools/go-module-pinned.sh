#!/usr/bin/env bash
# go-module-pinned.sh <sums> <zips>: exits 0 when every module zip <zips> lists (one download-cache
# path a line, ./<module>/@v/<version>.zip) has an h1: line of its module and version in <sums>
# (the checked-in go.sum and go.work.sum files, concatenated), and 1 otherwise, naming each zip
# that has none on stderr and printing its path, as <zips> gave it, on stdout: a caller that may
# keep some of them (bazel/go/module-proxy.sh over a released commit) drops exactly those paths.
# A <sums> with no h1: line at all refuses too, naming itself and printing no path: an empty list
# of pins pins nothing, and must not read as every zip pinned.
#
# go-module-pinned.sh --pins <sums>...: prints "<module> <version>" of each module zip the sums
# files pin, one a line, by the rule the check above holds the zips to: module-proxy.sh chooses
# what it downloads with it.
#
# bazel/go/module_proxy.bzl's action runs it over the tree it keeps; go-module-pinned.test.sh is
# its test.
set -euo pipefail

# pins <sums>...: the module and version of each h1: line that pins a zip, every one but a go.mod's
# (<version>/go.mod).
pins() {
  awk 'substr($3, 1, 3) == "h1:" && substr($2, length($2) - 6) != "/go.mod" { print $1, $2 }' "$@"
}

if [ "${1:-}" = --pins ]; then
  shift
  pins "${@:?usage: go-module-pinned.sh --pins <sums>...}"
  exit
fi

sums=${1:?usage: go-module-pinned.sh <sums> <zips>}
zips=${2:?usage: go-module-pinned.sh <sums> <zips>}
if ! awk 'substr($3, 1, 3) == "h1:" { found = 1; exit } END { exit !found }' "$sums"; then
  echo "go-module-pinned: $sums holds no h1: line, so it pins no module; refusing rather than call every zip pinned" >&2
  exit 1
fi
# A path of the download cache writes each upper-case letter of a module path or version as ! and
# the letter in lower case.
pins "$sums" | awk '
  function decode(s,   out, i, c) {
    out = ""
    for (i = 1; i <= length(s); i++) {
      c = substr(s, i, 1)
      if (c == "!") { i++; out = out toupper(substr(s, i, 1)) } else out = out c
    }
    return out
  }
  FILENAME == ARGV[1] {
    pinned[$1 " " $2] = 1
    next
  }
  {
    path = substr($0, 1, 2) == "./" ? substr($0, 3) : $0
    at = index(path, "/@v/")
    module = decode(substr(path, 1, at - 1))
    version = decode(substr(path, at + 4, length(path) - at - 7))
    if (!((module " " version) in pinned)) {
      print "go-module-pinned: " module " " version " was downloaded, and no checked-in go.sum or go.work.sum holds its h1: line" > "/dev/stderr"
      print
      bad = 1
    }
  }
  END { exit bad }
' - "$zips"
