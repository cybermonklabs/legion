#!/usr/bin/env bash
# The check "Dispatch reaches Envoy through public packages", the program of its Bazel target
# (//.github/scripts:dispatch_boundary, in a test leg of ci.yaml), in packages/envoy.
#
# Dispatch's server reaches Envoy only through the module's public packages, and each Dispatch
# package imports only what its module note allows: golangci-lint, at the version
# `tools/quality/internal/tools/golangci.go#GolangciVersion` pins, with
# packages/envoy/.golangci-boundaries.yml, over the packages of
# packages/envoy/internal/dispatch/tables/lint-packages.txt, refuses a new import of a package
# under packages/envoy/internal, a new use of the bus client's raw NATS handles and a new import
# that the module order refuses. Before that lint, dispatch-modules holds the committed rules, list
# and baseline to the module notes (`check`, or `check --exact` where
# .github/scripts/dispatch-modules-mode.sh chooses it) and proves each rule's refusals with the
# same golangci-lint (`prove`). It records each of those commands' statuses and fails at its end
# when any failed; the version reads, the history and the mode script fail it at once.
#
# The target builds golangci-lint from tools/pinned/golangci-lint, whose go.mod and go.sum hold its
# version and its modules (bazel/tools/go_module_command.bzl), and names the binary in
# LEGION_GOLANGCI_LINT and the release `go list -m` read of that module in
# LEGION_GOLANGCI_MODULE_VERSION; the check refuses that module where its release is not
# GolangciVersion. cgo stays on, as on CI's runners, whose go finds their gcc: the target's cc tool
# names the pinned zig cc (bazel/tools/zig-cc.sh) in CC, which compiles the C of the cgo packages,
# runtime/cgo and net among them, that go run builds and golangci-lint's `go list -compiled` loads.
# The standard library and the packages of other modules are compiled, and those modules
# extracted, already: the target's go_build_cache (bazel/go/build_cache.bzl), whose two caches,
# named in LEGION_GO_BUILD_CACHE and LEGION_GO_MODULE_CACHE, this script links into the run's own
# GOCACHE and GOMODCACHE, so the go commands compile only this repository's packages. They run as
# that cache's action ran them: with -trimpath, and with CC named zig-cc.sh, a link to the cc
# tool's compiler first on PATH, since an entry's key holds the compiler's name.
#
# It runs in the target's copy of its declared files (bazel/sh/harness.sh), which has no history.
# The mode script reads CI_COMPARISON_KIND and GITHUB_EVENT_NAME, which the target inherits, and on
# a pull request with a base the change from the first parent of the commit the run checked out:
# the files it adds under tools/moves/registry/<id>/manifest.json and whether it changes
# packages/envoy/.golangci-boundaries.yml or packages/envoy/internal/dispatch/tables/lint-packages.txt.
# The run's change base, LEGION_BASE_SHA, is that first parent on a pull request
# (edited-migrations-base.sh), and the target holds the base's bytes at those paths
# (@dispatch_boundary_base, bazel/change_base.bzl), named in LEGION_DISPATCH_BOUNDARY_BASE. So this
# script first makes the copy a git repository whose HEAD holds the declared files, and whose
# HEAD's first parent holds the same files but the base's bytes at those paths: the mode script
# reads the same change there as in the checkout. With no base (CI_COMPARISON_KIND=none) or none
# named, HEAD has no parent, which the mode script refuses on a pull request as it refuses a
# checkout without history.
#
# Run it with `bazel test //.github/scripts:dispatch_boundary`, with GITHUB_EVENT_NAME set, and
# LEGION_BASE_SHA set to the base on a pull request.
set -euo pipefail

fail() {
  echo "::error::dispatch-boundary.sh: $1" >&2
  exit 1
}

runfiles=${TEST_SRCDIR:?dispatch-boundary.sh runs under bazel test, which sets TEST_SRCDIR}
case ${CC:-} in "$runfiles"/*) ;; *) fail "CC is '${CC:-}', not the declared zig cc: the target's cc tool sets it, so no go command compiles C with the host's compiler" ;; esac
# The warm caches' entries, each a link the go commands read, beside which they write the entries
# they make.
gocache=$(go env GOCACHE)
cp -as "$runfiles/${LEGION_GO_BUILD_CACHE:?the target names its warm build cache in LEGION_GO_BUILD_CACHE}/." "$gocache/" ||
  fail "cannot link the warm build cache into $gocache"
# go refuses to embed a file that is a link, so in the module cache each module's directory is the
# link, into the declared tree itself (its real path, read from one of its files, since the runfiles
# may link each file): the files under it are the tree's own regular files.
modsrc=$runfiles/${LEGION_GO_MODULE_CACHE:?the target names its warm module cache in LEGION_GO_MODULE_CACHE}
probe=$(find -L "$modsrc/cache/download" -type f -name '*.mod' -print -quit) || true
[ -n "$probe" ] || fail "the warm module cache at $modsrc holds no module"
real=$(readlink -f "$probe")
modroot=${real%"${probe#"$modsrc"}"}
[ -d "$modroot/cache/download" ] || fail "cannot find the warm module cache's own tree from $real"
modcache=$(go env GOMODCACHE)
mkdir -p "$modcache"
cp -as "$modroot/cache" "$modcache/" || fail "cannot link the warm module cache's downloads into $modcache"
while IFS= read -r -d '' dir; do
  rel=${dir#"$modroot"/}
  mkdir -p "$modcache/$(dirname "$rel")"
  ln -s "$dir" "$modcache/$rel"
done < <(find "$modroot" -mindepth 1 -path "$modroot/cache" -prune -o -type d -name '*@*' -prune -print0)
mkdir -p "$TEST_TMPDIR/cc"
ln -s "$CC" "$TEST_TMPDIR/cc/zig-cc.sh"
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-trimpath" PATH="$TEST_TMPDIR/cc:$PATH" CC=zig-cc.sh CXX=zig-cc.sh
root=$(cd "$(dirname "$0")/../.." && pwd)
config=packages/envoy/.golangci-boundaries.yml
list=packages/envoy/internal/dispatch/tables/lint-packages.txt

# The history the mode script reads. The fixed identity and dates make each commit a function of
# its files alone.
base_state=$runfiles/${LEGION_DISPATCH_BOUNDARY_BASE:?the target names the change base repository in LEGION_DISPATCH_BOUNDARY_BASE}
state=$(<"$base_state") || fail "cannot read the change base's state at $base_state"
base_files=$(dirname "$base_state")/files
case "$state:${CI_COMPARISON_KIND-unset}" in
  base:unset | unset:unset | none:none) ;;
  *) fail "the change base repository says '$state' and this run's CI_COMPARISON_KIND is '${CI_COMPARISON_KIND-unset}': a run reads one base, so Bazel's repository environment and the test's must agree" ;;
esac
(
  cd "$root"
  unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
  export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_AUTHOR_NAME=dispatch-boundary \
    GIT_AUTHOR_EMAIL=dispatch-boundary@example.invalid GIT_COMMITTER_NAME=dispatch-boundary \
    GIT_COMMITTER_EMAIL=dispatch-boundary@example.invalid GIT_AUTHOR_DATE='2000-01-01T00:00:00Z' \
    GIT_COMMITTER_DATE='2000-01-01T00:00:00Z'
  git init -q -b main .
  # Every declared file is tracked, as in the checkout, an ignored one too, but the warm caches,
  # which no checkout holds and which would make git hash more than a gigabyte.
  git add -A --force -- . ':(exclude).github/scripts/dispatch_boundary_go_cache'
  head_tree=$(git write-tree)
  parent=()
  if [ "$state" = base ]; then
    export GIT_INDEX_FILE=$root/.git/index-base
    git read-tree "$head_tree"
    git rm -q --cached --ignore-unmatch -- "$config" "$list" ':(glob)tools/moves/registry/*/manifest.json'
    # Each file the change base repository wrote at the paths the mode reads (its written list),
    # from the runfiles; one the list names and the runfiles lack fails the run, since the mode
    # would read a base without it.
    while IFS= read -r path; do
      case $path in "$config" | "$list" | tools/moves/registry/*/manifest.json) ;; *) continue ;; esac
      [ -f "$base_files/$path" ] || {
        echo "dispatch-boundary.sh: the change base holds $path, and the target's runfiles lack $base_files/$path" >&2
        exit 1
      }
      git update-index --add --cacheinfo "100644,$(git hash-object -w -- "$base_files/$path"),$path"
    done < "$(dirname "$base_state")/written"
    base_tree=$(git write-tree)
    unset GIT_INDEX_FILE
    rm -f "$root/.git/index-base"
    parent=(-p "$(git commit-tree -m 'the change base at the paths the mode reads' "$base_tree")")
  fi
  head=$(git commit-tree "${parent[@]}" -m 'the declared files' "$head_tree")
  git update-ref refs/heads/main "$head"
) || fail "could not make the declared files a git repository with the change base's history"

cd "$root/packages/envoy"

version=$(sed -n 's/^const GolangciVersion = "\(v[0-9][0-9.]*\)"$/\1/p' ../../tools/quality/internal/tools/golangci.go) || true
[ -n "$version" ] || { echo "::error file=tools/quality/internal/tools/golangci.go::this check reads golangci-lint's version from the line const GolangciVersion = \"v<version>\" of this file, and found none"; exit 1; }
pinned=$(<"$runfiles/${LEGION_GOLANGCI_MODULE_VERSION:?the target names the golangci-lint release of the pinned module in LEGION_GOLANGCI_MODULE_VERSION}") || true
[ "$pinned" = "$version" ] || { echo "::error file=tools/pinned/golangci-lint/go.mod::this module builds golangci-lint ${pinned:-(none read)}, and tools/quality/internal/tools/golangci.go#GolangciVersion pins $version: move the two together"; exit 1; }
golangci=$runfiles/${LEGION_GOLANGCI_LINT:?the target names the golangci-lint it built in LEGION_GOLANGCI_LINT}
[ -x "$golangci" ] || fail "no golangci-lint at $golangci"
mode=$(../../.github/scripts/dispatch-modules-mode.sh)
status=0
# shellcheck disable=SC2086 # the mode is `check` or `check --exact`, split on purpose
go run ./cmd/dispatch-modules $mode || status=1
go run ./cmd/dispatch-modules prove --golangci-lint "$golangci" || status=1
patterns=$(go run ./cmd/dispatch-modules patterns) || status=1
# shellcheck disable=SC2086 # the patterns are words, split on purpose
if [ -n "$patterns" ]; then "$golangci" run -c .golangci-boundaries.yml $patterns || status=1; else echo "::error::go run ./cmd/dispatch-modules patterns printed no pattern, so the lint would load nothing"; status=1; fi
exit "$status"
