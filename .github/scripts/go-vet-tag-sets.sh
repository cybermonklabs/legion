#!/usr/bin/env bash
# Vets the Go module whose root is the current directory for one platform: one go vet of ./...
# under each tag set go_build_tags.py reads off the module's own build constraints, each printed
# first as "Vetting for <GOOS> with <flag>", and with --race then one go vet -race for each line
# go_build_tags.py --race prints, with CGO_ENABLED=1, which a linux -race build needs. Each go vet
# runs inside a block of ci-log-guard.sh, so no text of a module or of go becomes a workflow
# command; the first that fails ends the script with its exit status, as under bash -e.
#
#   go-vet-tag-sets.sh [--race] <GOOS> [<GOARCH>]
#
# With no <GOARCH> it vets for the host go's own, read with go env GOARCH before anything else
# runs. The vets build into the caller's GOCACHE.
#
# .github/workflows/ci-caches.yaml runs it from packages/envoy, with the GOCACHE of the entry each
# job saves: envoy-darwin-vet with the arguments darwin arm64, the loop of envoy-go-build's darwin
# vet (the go_vet_darwin targets of bazel/go/defs.bzl) with each go vet guarded, and
# envoy-linux-vet with --race linux. envoy-infra's fill keeps its own darwin loop, since it reads
# the tag sets before its first go vet and prints no line per set.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$script_dir/ci-log-guard.sh"

race=false
if [ "${1-}" = --race ]; then
  race=true
  shift
fi
if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
  echo "usage: go-vet-tag-sets.sh [--race] <GOOS> [<GOARCH>]" >&2
  exit 2
fi
goos=$1
# Each assignment is a line of its own, so that under set -e a failed read ends the script.
if [ "$#" -eq 2 ]; then
  goarch=$2
else
  goarch=$(go env GOARCH)
fi

flags=$(python3 "$script_dir/go_build_tags.py" . "$goos" "$goarch")
while IFS= read -r flag; do
  echo "Vetting for $goos with $flag"
  GOOS=$goos GOARCH=$goarch ci_log_guard go vet "$flag" ./...
done <<<"$flags"

if [ "$race" = true ]; then
  races=$(python3 "$script_dir/go_build_tags.py" --race . "$goos" "$goarch")
  if [ -n "$races" ]; then
    while read -ra line; do
      echo "Vetting for $goos under -race with ${line[*]}"
      CGO_ENABLED=1 GOOS=$goos GOARCH=$goarch ci_log_guard go vet -race "${line[@]}"
    done <<<"$races"
  fi
fi
