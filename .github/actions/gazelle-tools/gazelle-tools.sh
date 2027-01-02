#!/usr/bin/env bash
# gazelle-tools.sh: the one entry of Bazel's repo contents cache (setup-bazel's home-rc.sh) that a job
# restores when it does not restore the whole repository cache: the three Go programs that Gazelle builds
# from source before a job's first action (its repository bazel_gazelle_go_repository_tools).
#
# repository-cache.yaml saves the entry on main, and this action restores it. Bazel takes the entry only
# where Gazelle's files and the Go SDK are the ones it was built from, and else builds the programs again.
#
# Usage: gazelle-tools.sh key    print the versions of what the entry is built from, for its cache key:
#                                Gazelle with its patches, Go and Bazel, as $GITHUB_WORKSPACE names them
#        gazelle-tools.sh pack   build the entry where Bazel's cache has none, and copy it to the directory
#                                that is saved and restored, which Bazel does not read
#        gazelle-tools.sh take   move the restored entry into Bazel's cache
set -euo pipefail

aside=${LEGION_GAZELLE_TOOLS:-/tmp/legion-bazel/gazelle-tools}
cache=${LEGION_REPO_CONTENTS_CACHE:-/tmp/legion-bazel/repository-cache/contents}

fail() {
  echo "::error::gazelle-tools: $*" >&2
  exit 1
}

key() {
  local root=${GITHUB_WORKSPACE:?GITHUB_WORKSPACE must name the checkout} gazelle go bazel patches
  gazelle=$(sed -n 's/^bazel_dep(name = "gazelle", version = "\([^"]*\)").*/\1/p' "$root/MODULE.bazel")
  [ -n "$gazelle" ] || fail "$root/MODULE.bazel names no version of gazelle"
  go=$(bash "$(dirname "${BASH_SOURCE[0]}")/../setup-bazel/go-version.sh" "$root/go.work")
  bazel=$(tr -d '[:space:]' <"$root/.bazelversion")
  patches=$(shopt -s nullglob && cat /dev/null "$root"/bazel/patches/gazelle-*.patch | sha256sum)
  printf '%s-%s-go%s-bazel%s\n' "$gazelle" "${patches:0:12}" "$go" "$bazel"
}

pack() {
  local tools entry
  tools=$(bazel mod --lockfile_mode=error dump_repo_mapping gazelle+ | jq -er .bazel_gazelle_go_repository_tools)
  bazel fetch --config=ci --repo="@@$tools"
  entry=$(readlink -f "$(bazel info --config=ci output_base)/external/$tools")
  entry=${entry%/*}
  [ "${entry%/*}" = "$cache" ] || fail "Bazel keeps $tools in $entry, not in $cache"
  mkdir -p "$aside"
  cp -a "$entry" "$aside/"
  du -sh "$aside"
}

take() {
  local entries=("$aside"/*)
  [ "${#entries[@]}" = 1 ] && [ -d "${entries[0]}" ] || fail "$aside does not hold one entry: ${entries[*]}"
  mkdir -p "$cache"
  # One rename, so Bazel never sees a part of the entry. Where Bazel has built its own by now, that one stays.
  mv -T "${entries[0]}" "$cache/${entries[0]##*/}" ||
    echo "::notice::The kept programs of Gazelle were not taken. Bazel has its own or builds them."
}

case ${1:-} in
  key | pack | take) "$1" ;;
  *) fail "usage: gazelle-tools.sh key|pack|take" ;;
esac
