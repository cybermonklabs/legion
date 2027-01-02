#!/usr/bin/env bash
# gazelle-tools.sh: the one entry of Bazel's repo contents cache (home-rc.sh) that a job restores when it
# does not restore the whole repository cache: the three Go programs that Gazelle builds from source
# before a job's first action (its repository bazel_gazelle_go_repository_tools).
#
# repository-cache.yaml saves the entry on main, and setup-bazel restores it. Bazel takes the entry only
# where Gazelle's files and the Go SDK are the ones it was built from, and else builds the programs again.
#
# Usage: gazelle-tools.sh key    print the versions of what the entry is built from, for its cache key:
#                                Gazelle with its patches, Go and Bazel, as $GITHUB_WORKSPACE names them
#        gazelle-tools.sh keep   build the entry where the cache has none, and remove every other entry
set -euo pipefail

fail() {
  echo "::error::gazelle-tools: $*" >&2
  exit 1
}

key() {
  local root=${GITHUB_WORKSPACE:?GITHUB_WORKSPACE must name the checkout} gazelle go bazel patches
  gazelle=$(sed -n 's/^bazel_dep(name = "gazelle", version = "\([^"]*\)").*/\1/p' "$root/MODULE.bazel")
  [ -n "$gazelle" ] || fail "$root/MODULE.bazel names no version of gazelle"
  go=$(bash "$(dirname "${BASH_SOURCE[0]}")/go-version.sh" "$root/go.work")
  bazel=$(tr -d '[:space:]' <"$root/.bazelversion")
  patches=$(cat "$root"/bazel/patches/gazelle-*.patch | sha256sum)
  printf '%s-%s-go%s-bazel%s\n' "$gazelle" "${patches:0:12}" "$go" "$bazel"
}

keep() {
  local cache=${LEGION_REPO_CONTENTS_CACHE:-/tmp/legion-bazel/repository-cache/contents} tools entry
  tools=$(bazel mod --lockfile_mode=error dump_repo_mapping gazelle+ | jq -er .bazel_gazelle_go_repository_tools)
  bazel fetch --config=ci --repo="@@$tools"
  entry=$(readlink -f "$(bazel info --config=ci output_base)/external/$tools")
  entry=${entry%/*}
  [ "${entry%/*}" = "$cache" ] || fail "Bazel keeps $tools in $entry, not in $cache"
  find "$cache" -mindepth 1 -maxdepth 1 ! -path "$entry" -exec chmod -R u+w {} + -exec rm -rf {} +
  du -sh "$entry"
}

case ${1:-} in
  key | keep) "$1" ;;
  *) fail "usage: gazelle-tools.sh key|keep" ;;
esac
