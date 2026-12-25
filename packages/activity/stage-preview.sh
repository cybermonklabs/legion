#!/usr/bin/env bash
# Build the preview artifact of one pushed commit and save it as a release.
# Usage: bash packages/activity/stage-preview.sh <full commit hash> [<branch on origin>]
# The commit must be the tip of the branch on origin or an older commit of it. The default branch
# is the integration branch. The build reads the commit's own tree: local edits, untracked
# files, replacement objects and local archive attributes never reach the artifact.
set -euo pipefail
umask 077
# A local replacement object must not stand in for the pushed commit.
export GIT_NO_REPLACE_OBJECTS=1
# Nor may a local graft file change a commit's parents.
export GIT_GRAFT_FILE=/dev/null

commit=${1:-}
branch=${2:-INFRA-9398/activity-v4}
fail() {
  printf '%s\n' "$*" >&2
  exit 1
}
if (($# < 1 || $# > 2)) || [[ ! $commit =~ ^[0-9a-f]{40}$ ]] ||
   [[ ! $branch =~ ^[A-Za-z0-9][A-Za-z0-9._/-]*$ ]]; then
  printf 'Usage: bash packages/activity/stage-preview.sh <full commit hash> [<branch on origin>]\n' >&2
  exit 2
fi

ref=refs/heads/$branch
# ls-remote matches the end of a ref name, so keep only the line for exactly this ref.
tip=$(git ls-remote --refs origin "$ref" | awk -F '\t' -v ref="$ref" '$2 == ref { print $1 }')
[[ $tip =~ ^[0-9a-f]{40}$ ]] || fail "Cannot resolve $branch on origin."
git fetch --no-tags origin "$tip" >&2
[[ $(git cat-file -t "$commit" 2>/dev/null) == commit ]] || fail "$commit is not a commit."
git merge-base --is-ancestor "$commit" "$tip" 2>/dev/null ||
  fail "$commit is not a commit of $branch on origin (tip $tip)."

state=${XDG_STATE_HOME:-$HOME/.local/state}/legion-activity-preview
releases=$state/releases
mkdir -p "$releases"
# Each build runs in a new directory under a memory-backed root: the unpacked commit, Bazel's
# output root and the output links. Only the finished release goes to persistent disk.
build_root=${ACTIVITY_PREVIEW_BUILD_ROOT:-/dev/shm}
# Three locks, each on its own descriptor:
# - 8, .stage.lock, for the whole staging, so two stagings never build or copy at once;
# - 9, the state directory, which activation takes too, only around the reuse check, the cleanup,
#   the prune and the rename, so a staging never prunes a release an activation is about to
#   start, and an activation or a rollback never waits for a build;
# - 7, the build directory while it is in use, so another staging's cleanup leaves it.
# Every command that can outlive a step runs through `unlocked`, so a build that a killed staging
# leaves running holds none of them.
unlocked() { "$@" 7<&- 8<&- 9<&-; }
lock_state() {
  exec 9<"$state"
  flock 9
}
unlock_state() { exec 9<&-; }
exec 8>>"$state/.stage.lock"
flock 8
check_artifact() {
  [[ -x "$1/activity-server" && -s "$1/web/index.html" &&
     -s "$1/activity-preview.sh" && -s "$1/legion-activity-preview.service" ]]
}
# Exactly the regular files the manifest names, with their checksums, and no link.
check_manifest() {
  [[ -f $1/SHA256SUMS && ! -L $1/SHA256SUMS ]] &&
    [[ -z $(find "$1" -mindepth 1 ! -type f ! -type d -print -quit) ]] &&
    (cd "$1" && find . -type f ! -path ./SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum) |
      cmp -s -- "$1/SHA256SUMS" -
}
# The extracted tree must equal the commit's tree: each file's content, executable bit and link
# target, and no file the commit lacks.
check_tree() {
  local workspace=$1 entry mode object path executable count=0
  local -a files=() objects=() actual=()
  while IFS= read -r -d '' entry; do
    IFS=' ' read -r mode _ object <<< "${entry%%$'\t'*}"
    path=${entry#*$'\t'}
    [[ $path != *$'\n'* ]] || return 1
    case $mode in
      100644 | 100755)
        [[ -f $workspace/$path && ! -L $workspace/$path ]] || return 1
        executable=100644
        [[ -x $workspace/$path ]] && executable=100755
        [[ $mode == "$executable" ]] || return 1
        files+=("$workspace/$path")
        objects+=("$object")
        ;;
      120000)
        [[ -L $workspace/$path ]] || return 1
        [[ $(printf '%s' "$(readlink -- "$workspace/$path")" | git hash-object --stdin) == "$object" ]] || return 1
        count=$((count + 1))
        ;;
      160000) ;;
      *) return 1 ;;
    esac
  done < <(git ls-tree -r -z "$commit")
  if ((${#files[@]} > 0)); then
    mapfile -t actual < <(printf '%s\n' "${files[@]}" | git hash-object --no-filters --stdin-paths)
    [[ ${#actual[@]} == "${#objects[@]}" && "${actual[*]}" == "${objects[*]}" ]] || return 1
  fi
  count=$((count + ${#files[@]}))
  [[ $(find "$workspace" -mindepth 1 ! -type d | wc -l) == "$count" ]]
}

# Keep the active and the previous release (from the launcher's record) and the one just
# staged. Before the first activation there is no record, and every release stays.
prune() {
  local keep=() old name record
  [[ -f $state/current ]] || return 0
  mapfile -t record < "$state/current"
  # Prune only on a record the launcher would accept: an active commit, then a previous one or
  # nothing, each naming a staged release.
  if ((${#record[@]} < 1 || ${#record[@]} > 2)) || [[ ! ${record[0]} =~ ^[0-9a-f]{40}$ ]] ||
     [[ ! -d $releases/${record[0]} ]] ||
     { [[ -n ${record[1]:-} ]] && [[ ! ${record[1]} =~ ^[0-9a-f]{40}$ || ! -d $releases/${record[1]} ]]; }; then
    printf 'Kept every release: %s is not a valid record of the active release.\n' "$state/current" >&2
    return 0
  fi
  keep=("${record[@]}" "$commit")
  for old in "$releases"/*; do
    name=${old##*/}
    [[ -d $old && $name =~ ^[0-9a-f]{40}$ ]] || continue
    if [[ " ${keep[*]} " != *" $name "* ]]; then
      chmod -R u+w -- "$old" 2>/dev/null || true
      rm -rf -- "$old"
    fi
  done
}

# A staging killed by SIGKILL leaves its build directory, and maybe a release it was copying.
# Holding .stage.lock, no other staging of this state directory copies, so every .staged.* goes;
# a build directory goes once its own lock is free, which no running staging's directory is.
remove_leftovers() {
  local old fd
  for old in "$releases"/.staged.*; do
    [[ -d $old && ! -L $old ]] || continue
    chmod -R u+w -- "$old" 2>/dev/null || true
    rm -rf -- "$old"
  done
  for old in "$build_root"/legion-activity-stage.*; do
    [[ -d $old && ! -L $old && -O $old && -r $old ]] || continue
    exec {fd}<"$old"
    if flock -n "$fd"; then
      # Bazel marks parts of its output root read-only.
      chmod -R u+w -- "$old" 2>/dev/null || true
      rm -rf -- "$old" || printf 'Could not remove the old build directory %s.\n' "$old" >&2
    fi
    exec {fd}<&-
  done
}

# The saved release of this commit still matches its build record.
reusable() {
  check_artifact "$release" && [[ $(<"$release/REVISION") == "$commit" ]] && check_manifest "$release"
}

release=$releases/$commit
lock_state
unlocked remove_leftovers
if [[ -d "$release" ]]; then
  unlocked reusable || fail "The staged release does not match its build record: $release"
  unlocked prune
  printf '%s\n' "$commit"
  exit 0
fi
unlock_state

build=$(mktemp -d "$build_root/legion-activity-stage.XXXXXX")
exec 7<"$build"
flock -n 7 || fail "Another staging took the new build directory $build."
staged=
cleanup() {
  # The staging ends: no lock is needed to remove its own files.
  exec 7<&- 8<&- 9<&-
  if [[ -n "$staged" ]]; then rm -rf -- "$staged"; fi
  # Bazel marks parts of its output root read-only.
  chmod -R u+w -- "$build" 2>/dev/null || true
  rm -rf -- "$build"
}
trap cleanup EXIT

# Builds the commit's own tree and copies the artifact to a new directory beside the releases.
build_release() {
  local workspace=$build/workspace artifact
  mkdir -p "$workspace"
  git archive "$commit" | tar -x -C "$workspace"
  check_tree "$workspace" ||
    fail "The archive of $commit differs from its tree. Check local attributes such as export-ignore."
  (cd "$workspace" && bazelisk --output_user_root="$build/bazel" --batch build --jobs=4 \
    --symlink_prefix="$build/out-" //packages/activity:preview) >&2
  artifact=$build/out-bin/packages/activity/preview
  staged=$(mktemp -d "$releases/.staged.XXXXXX")
  cp -RL "$artifact/." "$staged/"
  check_artifact "$staged" || fail 'The preview build did not produce a complete release.'
  printf '%s\n' "$commit" > "$staged/REVISION"
  (cd "$staged" && find . -type f ! -path ./SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS)
}
unlocked build_release

lock_state
mv -T -- "$staged" "$release"
staged=
unlocked prune
printf '%s\n' "$commit"
