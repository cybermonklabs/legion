#!/bin/sh
# Exercise bazel_format with the image's four PATH executables. Keep the native target,
# directives, module files and Bazel support from the source checkout, but only one Go package:
# Gazelle still fetches the checkout's pinned Bazel, repositories and Go SDK on a cache miss.
# No standalone Gazelle, alternate MODULE.bazel or replacement repository configuration is used.
set -eu

fail() {
    printf 'legion-carry-bazel-check: FAIL: %s\n' "$*" >&2
    exit 1
}

# Reuse check.sh's local-acceptance override; the image sets none. The launcher already lives
# in /usr/local/bin; the carry and its two Go tools must come from the same image directory.
expected=${LEGION_CARRY_CHECK_BINARY:-/opt/legion/bin/legion-carry}
bin=${expected%/*}
for tool in legion-carry buildozer buildifier bazel; do
    path="$bin/$tool"
    if [ "$tool" = bazel ]; then path=/usr/local/bin/bazel; fi
    found=$(command -v "$tool") || fail "$tool is not on PATH"
    [ "$found" = "$path" ] || fail "command -v $tool is $found, expected $path"
    printf 'legion-carry-bazel-check: command -v %s: %s\n' "$tool" "$found"
done
[ "$#" -eq 1 ] || fail 'usage: bazel-format.sh <native source checkout>'
source=$1
fixture=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)

scratch=$(mktemp -d)
started=0
cleanup() {
    status=$?
    trap - EXIT
    if [ "$started" -eq 1 ]; then
        if ! (cd "$scratch/repo" && bazel clean --expunge); then status=1; fi
    fi
    rm -rf -- "$scratch"
    exit "$status"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
# BAZELISK_HOME is a private, writable home: a carried checkout may select a .bazelversion other
# than the Bazel that the image's /opt/bazelisk holds, and bazelisk must be free to download it.
export HOME="$scratch/home" TMPDIR="$scratch/tmp" GOCACHE="$scratch/go-build"
export XDG_CACHE_HOME="$HOME/.cache" XDG_CONFIG_HOME="$HOME/.config" GOPATH="$scratch/go"
export GOMODCACHE="$GOPATH/pkg/mod" BAZELISK_HOME="$scratch/bazelisk"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME='Carry image check' GIT_AUTHOR_EMAIL='carry-check@example.invalid'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
unset USE_BAZEL_VERSION BAZELISK_VERIFY_SHA256
mkdir -p "$HOME" "$TMPDIR" "$XDG_CACHE_HOME" "$XDG_CONFIG_HOME" "$scratch/repo"
# Both caches are private to this check and removed by cleanup; the checkout's .bazelrc
# remains intact. Reusing Gazelle's build between transformed scratch trees keeps this small.
# Root filegroups glob docs/**, docs/rollbacks, docs/testing, deploy/kubernetes, .github/docker,
# .github/workflows and .dispatch/architecture, assets this small fixture omits. Those
# filegroups are never built here. Allowing their empty globs changes no Gazelle generation;
# the option exists only in this scratch HOME, never in the source checkout or runtime image.
printf 'common --repository_cache=%s\ncommon --disk_cache=%s\ncommon --incompatible_disallow_empty_glob=false\nbuild --jobs=2\n' \
    "$scratch/repository-cache" "$scratch/disk-cache" > "$HOME/.bazelrc"
cd "$scratch/repo"
for file in .bazelrc .bazelversion BUILD.bazel MODULE.bazel MODULE.bazel.lock REPO.bazel \
    .bun-version .github/ci-tools.yaml go.work go.work.sum \
    packages/daemon/go.mod packages/daemon/go.sum packages/daemon/BUILD.bazel \
    packages/envoy/go.mod packages/envoy/go.sum packages/envoy/BUILD.bazel \
    packages/envoy/infra/go.mod packages/envoy/infra/go.sum packages/envoy/infra/BUILD.bazel \
    tools/go.mod tools/go.sum tools/BUILD.bazel; do
    mkdir -p "$(dirname "$file")"
    cp "$source/$file" "$file"
done
cp -R "$source/bazel" bazel
cp -R "$source/patches" patches
mkdir -p packages/daemon/carryimage
printf 'package carryimage\n\nconst Value = "base"\n' > packages/daemon/carryimage/carryimage.go
printf 'untouched bytes\000and a second line\n' > untouched.txt
started=1
bazel run --config=ci //:gazelle -- packages/daemon/carryimage || fail 'native Gazelle fixture setup exited non-zero'
visibility=$(buildozer 'print visibility' //packages/daemon/carryimage:carryimage)
[ "$visibility" = '[//visibility:public]' ] || fail "source visibility is $visibility, expected public"
git init -q -b main
git add .
git commit -qm base
base=$(git rev-parse HEAD)

id=20261209000000-native-carry
registry="tools/moves/registry/$id"
mkdir -p "$registry"
cat > "$registry/manifest.json" <<EOF
{
  "id": "$id",
  "kind": "file_rename",
  "sources": ["packages/daemon/carryimage"],
  "destinations": ["packages/daemon/internal/carryimage"],
  "non_go_targets": ["**/BUILD.bazel", "**/*.bzl"],
  "writes": ["**/*.go", "**/BUILD.bazel", "**/*.bzl"],
  "bazel_format": true
}
EOF
git add "$registry"
git commit -qm 'record native carry map'
legion-carry apply "$id" || fail 'bazel_format apply exited non-zero'
[ ! -e packages/daemon/carryimage ] || fail 'source package remains after apply'
cmp -s "$fixture/expected.BUILD.bazel" packages/daemon/internal/carryimage/BUILD.bazel ||
    fail 'moved BUILD rules or Gazelle visibility differ from the exact fixture'
git add .
git commit -qm 'apply native carry map'
main=$(git rev-parse HEAD)

git checkout -qb branch "$base"
printf 'package carryimage\n\nconst Value = "branch"\n' > packages/daemon/carryimage/carryimage.go
git add .
git commit -qm 'edit package before its move'
branch=$(git rev-parse HEAD)
legion-carry main || fail 'native bazel_format carry exited non-zero'
printf 'legion-carry-bazel-check: legion-carry main exited 0\n'
[ "$(git rev-parse HEAD^1)" = "$branch" ] || fail 'HEAD^1 is not the branch head'
[ "$(git rev-parse HEAD^2)" = "$main" ] || fail 'HEAD^2 is not main'
if git rev-parse --verify HEAD^3 > /dev/null 2>&1; then fail 'HEAD has a third parent'; fi
[ ! -e packages/daemon/carryimage ] || fail 'source package remains after carry'
printf 'package carryimage\n\nconst Value = "branch"\n' > "$scratch/expected.go"
cmp -s "$scratch/expected.go" packages/daemon/internal/carryimage/carryimage.go || fail 'moved Go bytes differ'
cmp -s "$fixture/expected.BUILD.bazel" packages/daemon/internal/carryimage/BUILD.bazel ||
    fail 'carried BUILD rules or Gazelle visibility differ from the exact fixture'
rules=$(buildozer 'print kind name visibility' //packages/daemon/internal/carryimage:all)
[ "$rules" = 'go_library carryimage [//packages/daemon:__subpackages__]' ] || fail "moved rules differ: $rules"
buildifier -mode=check packages/daemon/internal/carryimage/BUILD.bazel || fail 'moved BUILD is not buildifier-formatted'
git diff --exit-code --no-ext-diff main HEAD -- . ':!packages/daemon/internal/carryimage/carryimage.go' ||
    fail 'a path other than the moved branch edit differs from main'
# Gazelle's native diff must be empty, and must leave every tracked byte untouched.
bazel run //:gazelle -- -mode=diff packages/daemon/internal/carryimage > "$scratch/gazelle.diff" ||
    fail 'native Gazelle diff exited non-zero'
[ ! -s "$scratch/gazelle.diff" ] || fail 'native Gazelle diff is not empty'
[ -z "$(git status --porcelain)" ] || fail 'carry or native diff left a dirty worktree or untracked files'
printf 'legion-carry-bazel-check: moved rule and visibility match exactly; buildifier and native Gazelle diff pass; every other path byte-equal; worktree clean\n'
printf 'legion-carry-bazel-check: PASS (native bazel_format carry)\n'
