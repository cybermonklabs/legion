#!/usr/bin/env bash
# The build of the commands of the composite actions .github/actions/architecture-check and
# .github/actions/spec-check. Their standalone builds, the paired CI build and its cache fill run it as
#
#   bash .github/scripts/build-envoy-command.sh \
#     <binary directory> <module cache> <build cache> <package>...
#
# The runner fetches this whole repository for an action that another repository calls, so this
# script is there beside the action, and it finds packages/envoy from its own path.
#
# It builds the packages of packages/envoy, such as ./cmd/architecture-check ./cmd/spec-check,
# into <binary directory> in one go build invocation, with the named module and build caches.
# Relative directories are read against the directory the script runs in, before it changes to
# packages/envoy. It fetches the modules the packages load first, retried, and exits with the
# retry's status when every attempt failed, with go build's otherwise, and with 2 and the usage
# when no package or fewer than three directories are given.
set -euo pipefail

if [ "$#" -lt 4 ]; then
  echo 'usage: build-envoy-command.sh <binary directory> <module cache> <build cache> <package>...' >&2
  exit 2
fi
absolute() {
  case $1 in
    /*) printf '%s\n' "$1" ;;
    *) printf '%s\n' "$PWD/$1" ;;
  esac
}
binary_directory=$(absolute "$1") module_cache=$(absolute "$2") build_cache=$(absolute "$3")
shift 3
module="$(dirname "${BASH_SOURCE[0]}")/../../packages/envoy"
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-retry.sh
. "$script_dir/ci-retry.sh"

mkdir -p "$module_cache" "$build_cache" "$binary_directory"
cd "$module"
# Each setting keeps the caller's job out of this build:
# - GOWORK=off: the build reads packages/envoy/go.mod and go.sum alone, whatever go.work lies
#   above packages/envoy (the repository's root one) and whatever GOWORK the caller's job set.
# - GOTOOLCHAIN=local: a Go older than go.mod's go line fails by name, and the go command fetches
#   no other toolchain in its place.
# - GOFLAGS empty and GOENV=off: the go command reads an empty GOFLAGS from the user's
#   `go env -w` file instead, so the variable alone does not clear a flag a runner image set.
# - GOOS and GOARCH unset: a job that cross-compiles its own code cannot make a binary this runner
#   cannot run.
# - GOMODCACHE and GOCACHE: the stores the caller names. Standalone actions each use their own
#   stores; the paired CI build and its fill use go-envoy's restored stores.
# The build reads its modules from the GOMODCACHE it is given. A miss of a standalone action's
# cache leaves that empty, and a caller's own retried `go mod download` fills another cache, or,
# for the paired CI build and its fill, fetches the workspace's module versions rather than
# packages/envoy's own, so the build would fetch the modules it loads once and unretried. Those
# modules are fetched first, under the same settings, through the one retry helper at the module
# bound (ci-retry.sh beside this script, which GitHub fetches whole for a caller in another
# repository too), and the build then fetches nothing. `go list -deps` of the packages is that
# fetch, and `go mod download` is not: with no argument it fetches every module
# packages/envoy/go.mod requires, where each command loads a few. Measured on an empty cache: for
# ./cmd/architecture-check the list fetched two modules (gopkg.in/yaml.v3 and
# github.com/pmezard/go-difflib), 684 KB in 6 s, and the build after it succeeded with
# GOPROXY=off; for ./cmd/spec-check it fetched six (those two, github.com/google/uuid,
# github.com/yuin/goldmark, golang.org/x/text and github.com/sjawhar/ygo, which replaces
# github.com/reearth/ygo), 12,590 KB in 9 s, and the build after it, with an empty build cache
# too, succeeded with GOPROXY=off in 38 s, both in a 2-CPU pod.
# The script runs as a process of its own, so the settings are exported for the two commands and
# reach no caller.
unset GOOS GOARCH
export GOWORK=off GOTOOLCHAIN=local GOFLAGS='' GOENV=off
export GOMODCACHE="$module_cache" GOCACHE="$build_cache"
retry_fetch "the Go modules of $*" 180 -- go list -deps "$@" >/dev/null
go build -buildvcs=false -o "$binary_directory/" "$@"
