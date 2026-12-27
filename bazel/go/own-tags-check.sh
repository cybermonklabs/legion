#!/usr/bin/env bash
# own-tags-check.sh scan <report> <tag|tag...> <list>: write to report the count of the source files that
#   list names, one a line, and then each line of theirs that names a tag in a build constraint. Go
#   reads constraints of Go, assembly and C files, after a byte order mark and blanks too.
# own-tags-check.sh judge <report>: fail where a line does, or where no file was read.
# Go takes only operating systems and architectures from a file's name, and no tag is one
# (bazel/go/go_build_tags.py, is_tag), so a name such as x_e2e.go is no constraint.
set -euo pipefail

case ${1:?usage: own-tags-check.sh scan|judge ...} in
scan)
  report=$2 tags=$3 list=$4
  constraint="^("$'\xef\xbb\xbf'")?[[:space:]]*//(go:build|[[:space:]]*\\+build)[[:space:]](.*[^[:alnum:]_.])?($tags)([^[:alnum:]_.]|\$)"
  wc -l < "$list" > "$report"
  # shellcheck disable=SC2016
  tr '\n' '\0' < "$list" | LC_ALL=C xargs -0 bash -c 'grep -aHnE "$0" -- "$@" || [ "$?" -eq 1 ]' "$constraint" >> "$report"
  ;;
judge)
  { read -r files && named=$(cat); } < "$2"
  if ((files == 0)); then
    echo "own-tags-check: UNKNOWN: no source file of another module was read" >&2
    exit 1
  fi
  if [[ -n "$named" ]]; then
    {
      echo "own-tags-check: a build constraint in another module names one of this repository's own tags,"
      echo "and that module is built without them (bazel/go/tags.bzl):"
      printf '%s\n' "$named"
      echo "Rename this repository's tag."
    } >&2
    exit 1
  fi
  echo "own-tags-check: no build constraint in $files source files of other modules names one of this repository's own tags"
  ;;
*)
  echo "own-tags-check: unknown command $1" >&2
  exit 2
  ;;
esac
