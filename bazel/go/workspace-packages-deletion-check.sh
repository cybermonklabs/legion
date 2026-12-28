#!/usr/bin/env bash
# Checks that the workspace package list survives a directory that a checkout deleted, in the same
# Bazel server and after bazel shutdown (bazelbuild/bazel#30883; see the watches in
# workspace_packages_repository.bzl). Run it after changing .bazelversion:
#
#   bazel/go/workspace-packages-deletion-check.sh [rule.bzl]
#
# It copies the rule, or the given copy of it, and .bazelversion into a scratch workspace with its
# own output base, fetches the rule's repository, deletes a package directory three levels down,
# and fetches it again. It then runs the same steps on a copy of the rule without its per-level
# watches, which must fail, so that a pass means the watches work on this Bazel.
#
# Exit status: 0 when the rule passes and the copy without the watches fails; 1 when the rule fails;
# 2 when the check could not run; 3 when the copy without the watches passes too, so the watches
# guard nothing: this Bazel no longer has bazelbuild/bazel#30883, or the rule no longer records
# what the bug needs, and the watches may come out; 4 when the rule runs again at a server start
# with nothing changed, which would cost each start what local = True cost (about 13 s in this
# repository). BAZEL names the Bazel client (default: bazel), which must honour .bazelversion.
set -euo pipefail

if (( $# > 1 )); then
  echo 'usage: bazel/go/workspace-packages-deletion-check.sh [rule.bzl]' >&2
  exit 2
fi
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
rule=$(realpath "${1:-$root/bazel/go/workspace_packages_repository.bzl}")
bazel=${BAZEL:-bazel}
command -v "$bazel" >/dev/null || { echo "cannot run: no Bazel client $bazel" >&2; exit 2; }
version=$(<"$root/.bazelversion")
scratch=$(mktemp -d)
workspace=
output_base=
cleanup() {
  if [[ -n $workspace ]]; then
    (cd "$workspace" && "$bazel" --output_base="$output_base" shutdown) >/dev/null 2>&1 || true
  fi
  chmod -R u+w "$scratch" 2>/dev/null || true
  rm -rf "$scratch"
}
trap cleanup EXIT

readonly gone=kept/deep/gone
label=

cannot_run() {
  echo "cannot run: ${label:+$label: }$*" >&2
  exit 2
}

make_gone() {
  mkdir -p "$workspace/$gone/below"
  : >"$workspace/$gone/BUILD.bazel"
  : >"$workspace/$gone/below/BUILD.bazel"
}

# Sets up a scratch workspace around the rule file $1, in the directory $2.
setup() {
  workspace=$2/workspace
  output_base=$2/output_base
  mkdir -p "$workspace/kept/deep/sibling"
  cp "$root/.bazelversion" "$workspace/.bazelversion"
  cp "$1" "$workspace/workspace_packages_repository.bzl"
  cat >"$workspace/MODULE.bazel" <<'EOF'
workspace_packages_repository = use_repo_rule("//:workspace_packages_repository.bzl", "workspace_packages_repository")

workspace_packages_repository(name = "legion_workspace_packages")
EOF
  printf 'ignore_directories([\n])\n' >"$workspace/REPO.bazel"
  # No lockfile and no convenience symlinks: either would change the root's listing after the
  # first fetch, and that change alone would make Bazel refetch before it reaches the deleted
  # directory.
  printf 'common --lockfile_mode=off\nbuild --symlink_prefix=/\n' >"$workspace/.bazelrc"
  for dir in . kept kept/deep kept/deep/sibling; do
    : >"$workspace/$dir/BUILD.bazel"
  done
  make_gone
}

shutdown() {
  (cd "$workspace" && "$bazel" --output_base="$output_base" shutdown) >/dev/null 2>&1 ||
    cannot_run "bazel shutdown failed"
}

# Fetches the rule's repository. Returns 1, after printing Bazel's error, when the fetch fails
# with bazelbuild/bazel#30883's error; ends the check with status 2 on any other failure.
fetch() {
  local log=$scratch/fetch.log
  if (cd "$workspace" && "$bazel" --output_base="$output_base" build --nobuild \
    @legion_workspace_packages//:BUILD.bazel) >"$log" 2>&1; then
    return 0
  fi
  if grep -q 'is no longer an existing directory' "$log"; then
    grep -E '^ERROR: Inconsistent' "$log" | while IFS= read -r line; do echo "$label: $line"; done >&2
    return 1
  fi
  cat "$log" >&2
  cannot_run "the fetch $1 failed for another reason"
}

# Succeeds when packages.bzl lists the package under the deleted directory.
listed() {
  local packages
  packages=$(echo "$output_base"/external/*legion_workspace_packages/packages.bzl)
  [[ -f $packages ]] || cannot_run "no packages.bzl at $packages"
  grep -q "\"$gone/below\"" "$packages"
}

# Runs the deletion steps on the rule file $1. Returns 0 when every fetch passes and the package
# list follows the tree, and 1, after printing why, when a fetch fails with the error or the
# package list is wrong.
scenario() {
  local marker
  setup "$1" "$(mktemp -d "$scratch/scenario.XXXXXX")"
  fetch "with $gone present" || cannot_run "the first fetch failed"
  local release
  release=$(cd "$workspace" && "$bazel" --output_base="$output_base" info release 2>/dev/null) ||
    cannot_run "bazel info release failed"
  [[ $release == "release $version" ]] ||
    cannot_run "Bazel reports '$release', not the 'release $version' that .bazelversion pins"
  listed || cannot_run "the package list lacks $gone/below while it exists"
  marker=$(echo "$output_base"/external/@*legion_workspace_packages.marker)
  [[ -f $marker ]] || cannot_run "no marker file at $marker"
  cp "$marker" "$scratch/marker.before"
  local written
  written=$(stat -c %y "$marker")
  fetch "again with nothing changed" || cannot_run "a fetch with nothing changed failed"
  cmp -s "$marker" "$scratch/marker.before" ||
    cannot_run "a fetch with nothing changed rewrote the marker, so the scratch workspace is not stable"

  # A rerun writes the marker again, with the same content when nothing changed: compare its time.
  shutdown
  fetch "after bazel shutdown with nothing changed" ||
    cannot_run "a fetch after bazel shutdown with nothing changed failed"
  if [[ $(stat -c %y "$marker") != "$written" ]]; then
    echo "$label: the rule ran again at a server start with nothing changed (marker written at $written, then at $(stat -c %y "$marker"))" >&2
    exit 4
  fi

  rm -rf "${workspace:?}/$gone"
  if ! fetch "after deleting $gone in the same server"; then
    echo "$label: the fetch after deleting $gone in the same server failed" >&2
    return 1
  fi
  if listed; then
    echo "$label: the package list still names $gone/below after its deletion in the same server" >&2
    return 1
  fi

  make_gone
  fetch "after restoring $gone" || cannot_run "the fetch after restoring $gone failed"
  listed || cannot_run "the package list lacks $gone/below after it was restored"

  shutdown
  rm -rf "${workspace:?}/$gone"
  if ! fetch "after deleting $gone across bazel shutdown"; then
    echo "$label: the fetch after deleting $gone across bazel shutdown failed" >&2
    return 1
  fi
  if listed; then
    echo "$label: the package list still names $gone/below after its deletion across bazel shutdown" >&2
    return 1
  fi
  shutdown
}

label="the rule"
if ! scenario "$rule"; then
  echo "FAIL: the package list rule did not survive the deletion of $gone on Bazel $version" >&2
  exit 1
fi

# The control: the same rule without its per-level watches must still hit the bug.
label="the control (the rule without its per-level watches, which must fail)"
control=$scratch/without_watches.bzl
sed 's/ctx\.watch(level_breaks.*$/pass/' "$rule" >"$control"
cmp -s "$rule" "$control" && cannot_run "no 'ctx.watch(level_breaks' line in $rule to replace for the control"
if scenario "$control"; then
  echo "the rule passes, but so does a copy without its per-level watches: on Bazel $version the watches guard nothing (bazelbuild/bazel#30883 is gone, or the rule no longer records what it needs), and they may come out" >&2
  exit 3
fi
echo "PASS on Bazel $version: the package list followed the deletion of $gone, in the same server and across bazel shutdown, and a copy of the rule without its per-level watches failed"
