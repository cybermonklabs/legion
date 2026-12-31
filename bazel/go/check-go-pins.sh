#!/usr/bin/env bash
# check-go-pins.sh <go.mod or Dockerfile>...
#
# Fails when a file names another Go than go.work does: a go.mod whose Go a release workflow builds
# with (go-version-file), or a Dockerfile's `FROM golang:` or `ARG GO_VERSION=`. The tests run on the
# Go of go.work, so a build with another Go ships what no test ran.
set -euo pipefail

go_of() {
  awk '$1 == "go" { go = $2 } $1 == "toolchain" { chain = substr($2, 3) } END { print chain ? chain : go }' "$1"
}

want=$(go_of go.work)
if [[ ! $want =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  printf 'go.work names the Go "%s", not a release such as 1.27.5\n' "$want" >&2
  exit 1
fi
status=0 images=0
for path in "$@"; do
  if [[ $path == */go.mod ]]; then
    pins=$(go_of "$path")
  else
    pins=$(sed -nE -e 's/^FROM (.*[ /])?golang[:@]([^-@ ]*).*$/\2/p' -e 's/^ARG GO_VERSION=(.*)$/\1/p' "$path")
    [[ -z $pins ]] || images=$((images + 1))
  fi
  while read -r pin; do
    [[ -z $pin || $pin == "$want" ]] && continue
    printf '%s: names Go %s, and go.work names Go %s\n' "$path" "$pin" "$want" >&2
    status=1
  done <<<"$pins"
done
if ((images == 0)); then
  echo 'check-go-pins: no Dockerfile names a Go, so no image was compared' >&2
  status=1
fi
printf 'Go %s: compared %d files, of which %d are Dockerfiles that name a Go\n' "$want" "$#" "$images"
exit "$status"
