#!/usr/bin/env bash
# check-go-pins.sh <Dockerfile>...
#
# Fails when a Dockerfile's `FROM golang:` or `ARG GO_VERSION=` names another Go than the root go.mod
# does. The tests and the release workflows run on the Go of the root go.mod, so an image built with
# another Go ships what no test ran.
set -euo pipefail

want=$(bash .github/actions/setup-bazel/go-version.sh go.mod)
status=0 images=0
for path in "$@"; do
  pins=$(sed -nE -e 's/^FROM (.*[ /])?golang[:@]([^-@ ]*).*$/\2/p' -e 's/^ARG GO_VERSION=(.*)$/\1/p' "$path")
  [[ -z $pins ]] || images=$((images + 1))
  while read -r pin; do
    [[ -z $pin || $pin == "$want" ]] && continue
    printf '%s: names Go %s, and the root go.mod names Go %s\n' "$path" "$pin" "$want" >&2
    status=1
  done <<<"$pins"
done
if ((images == 0)); then
  echo 'check-go-pins: no Dockerfile names a Go, so no image was compared' >&2
  status=1
fi
printf 'Go %s: compared %d Dockerfiles, of which %d name a Go\n' "$want" "$#" "$images"
exit "$status"
