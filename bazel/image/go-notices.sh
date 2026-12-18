#!/usr/bin/env bash
# go_notices's action (bazel/image/go_notices.bzl): writes <out>, the third-party notices of the Go
# packages named, by running scripts/go-third-party-notices.sh as a build of them reads it: from
# <module>, the directory of their Go module, in a copy of the files <manifest> lists (one line a
# file, its path and its path in the copy: the packages' sources, the workspace's module files, the
# notices script and the go-licenses module it holds GO_LICENSES to). go is <go>, the SDK's own,
# with that SDK as GOROOT; go-licenses is <go-licenses>; every module comes from <proxy>, a
# GOPROXY=file:// tree, with no checksum database, toolchain switch or go env file, and the caches
# in a directory of the action's own, so the notices read no network. The script fails, and with
# it this action, when a module's license is missing, unknown or not allowed.
#
# Usage: go-notices.sh <go> <go-licenses> <proxy> <manifest> <module> <out> <package>...
set -euo pipefail

abs() { case $1 in /*) printf '%s' "$1" ;; *) printf '%s/%s' "$PWD" "$1" ;; esac; }
go=$(abs "$1") go_licenses=$(abs "$2") proxy=$(abs "$3") manifest=$4 module=$5 out=$(abs "$6")
shift 6
work=$(mktemp -d "${TMPDIR:-/tmp}/go-notices.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
while IFS=$'\t' read -r from to; do
  mkdir -p "$work/src/$(dirname "$to")"
  cp -- "$from" "$work/src/$to"
done < "$manifest"

goroot=$(cd "$(dirname "$go")/.." && pwd)
export HOME=$work/home GOROOT=$goroot GOCACHE=$work/cache GOMODCACHE=$work/mod GOPATH=$work/path \
  GOENV=off GOFLAGS='-mod=readonly -modcacherw' GOTOOLCHAIN=local GOPROXY=file://$proxy GOSUMDB=off \
  GO_LICENSES=$go_licenses PATH=$goroot/bin:/usr/bin:/bin
mkdir -p "$HOME"
cd "$work/src/$module"
sh "$work/src/scripts/go-third-party-notices.sh" "$out" "$@"
