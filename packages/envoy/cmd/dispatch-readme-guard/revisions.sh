#!/usr/bin/env bash
# revisions.sh <checkout> <out>: the changes dispatch-readme-guard judges and the server sources it
# compares, for the repository of declared builds (revisions.bzl). It writes:
#   <out>/state                one line: base, none (CI_COMPARISON_KIND=none) or unset (no
#                              LEGION_BASE_SHA, as in the targets job or a local run with no base);
#   <out>/steps                one line for each change the guard judges, in order, its fields
#                              tab-separated: the key of the build below the change; the key of the
#                              build at it, empty for the working tree's, which the guard is handed
#                              itself; the name of each of the two in the guard's messages (base,
#                              head or the entry's commit); the file names of the migrations the
#                              change adds, /-separated; and the change's name, empty for one change,
#                              the entry's commit and subject for an entry of a merged range. Empty
#                              where the guard judges none, so a run with nothing to judge names no
#                              commit, and its key is the same at every base;
#   <out>/revisions            one line for each commit whose server the guard compares below the
#                              working tree, in the order the steps name them: the commit, its key
#                              (the sha256 of its tree's tar) and its module key (a sha256 of its
#                              go.mod and go.sum); revisions.bzl declares a build of each key;
#   <out>/trees/<key>.tar      the packages/envoy of each key, as a tar whose bytes depend on the
#                              files alone (the regular files' names, contents and executable bits;
#                              no directory entry, so no directory mode): commits whose
#                              packages/envoy holds the same files share one key, one tar and so
#                              one build, which no commit id names;
#   <out>/mods/<module key>/packages/envoy/go.mod and go.sum, the files a module tree is read from:
#                              trees whose go.mod and go.sum are the same share one module tree.
#
# It picks the changes as the guard's own description says (main.go). On a run that checks a merged
# range (REGISTRY_MODE=merged-range) with entries, each first-parent entry of base..HEAD that edits
# the README and changes more than the README, whatever the README reads at HEAD: an entry whose
# edit a later entry puts back is judged all the same, and a range in which no entry touches the
# README judges none. The last entry is HEAD with the working tree's edits. On every other run, one
# change, and on a merged range with no entry: none where the README is unchanged between the change
# base, LEGION_BASE_SHA, and the working tree, and the base against the working tree otherwise. The
# migrations a change adds are the files of packages/envoy/internal/dispatch/store/migrations/ its
# diff adds. The working tree's own server is the go_binary Bazel builds from the workspace, so no
# revision here stands for it.
#
# Each tree is read from the checkout's objects with a read-tree of an index of its own into a
# scratch work tree: git fetches the blobs a blobless checkout lacks in one batch, as a checkout
# does, and writes nothing to the checkout's index, work tree or refs.
#
# It needs GNU tar (--mtime, --mode and --null --files-from), as CI's runners and the Linux dev
# boxes have.
#
# Exit codes: 0 done, 1 a read that failed (its reason on stderr), 2 a usage error.
# revisions.sh --index-path <checkout> prints the index used by the same Git environment.
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "usage: revisions.sh <checkout> <out> | revisions.sh --index-path <checkout>" >&2
  exit 2
fi
checkout=$1 out=$2
readme=packages/envoy/cmd/dispatch/README.md
migrations=packages/envoy/internal/dispatch/store/migrations/

fail() {
  echo "revisions.sh: $*" >&2
  exit 1
}

# Remove repository-local variables but keep settings Git passes to commands in another repository.
unset GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR \
  GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_GRAFT_FILE GIT_NO_REPLACE_OBJECTS \
  GIT_REPLACE_REF_BASE GIT_SHALLOW_FILE GIT_PREFIX GIT_CONFIG
if [ "$checkout" = --index-path ]; then
  exec git -C "$out" rev-parse --path-format=absolute --git-path index
fi
# A fetch that needs a credential fails by name rather than waiting on a prompt no one answers.
export GIT_TERMINAL_PROMPT=0 LC_ALL=C
git=(git -C "$checkout" -c core.sparseCheckout=false -c core.sparseCheckoutCone=false)

mkdir -p "$out"
# Absolute, so tar's -C below leaves the list of files it reads where it was.
out=$(cd "$out" && pwd)
: > "$out/revisions"
: > "$out/steps"
base=${LEGION_BASE_SHA:-}
if [ -n "${CI_COMPARISON_KIND+set}" ]; then
  [ "$CI_COMPARISON_KIND" = none ] && [ -z "$base" ] ||
    fail "CI_COMPARISON_KIND is '$CI_COMPARISON_KIND' and LEGION_BASE_SHA is '$base': a run with no base carries CI_COMPARISON_KIND=none and no LEGION_BASE_SHA"
  echo none > "$out/state"
  exit 0
fi
if [ -z "$base" ]; then
  echo unset > "$out/state"
  exit 0
fi
[[ $base =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || fail "LEGION_BASE_SHA $base is not a full commit id"
"${git[@]}" rev-parse --git-dir > /dev/null || fail "$checkout is not a git checkout"
"${git[@]}" cat-file -e "$base^{commit}" 2> /dev/null ||
  fail "the checkout holds no commit $base, the change base LEGION_BASE_SHA names"
echo base > "$out/state"

# differs <from> [<to>]: whether the README differs between from and to, or the working tree.
differs() {
  local status=0
  "${git[@]}" diff --quiet "$@" -- "$readme" || status=$?
  case $status in
    0) return 1 ;;
    1) return 0 ;;
  esac
  fail "git diff $* -- $readme exited $status"
}

# The changes to judge, each by the revision below it, its own (empty for the working tree) and its
# name (empty for one change).
below=() at=() names=()
entries=()
if [ "${REGISTRY_MODE:-}" = merged-range ]; then
  listed=$("${git[@]}" rev-list --first-parent --reverse "$base..HEAD") ||
    fail "could not list the entries of $base..HEAD"
  [ -z "$listed" ] || mapfile -t entries <<< "$listed"
fi
if [ "${#entries[@]}" -eq 0 ]; then
  differs "$base" || exit 0
  below=("$base") at=("") names=("")
else
  before=$base
  for i in "${!entries[@]}"; do
    entry=${entries[$i]}
    to=("$entry")
    [ "$i" -lt $((${#entries[@]} - 1)) ] || to=()
    if differs "$before" "${to[@]}"; then
      changed=$("${git[@]}" diff --name-only "$before" "${to[@]}" --) ||
        fail "could not list the files entry $entry changes"
      if [ "$changed" != "$readme" ]; then
        subject=$("${git[@]}" log -1 --format=%s "$entry") || fail "could not read the subject of $entry"
        below+=("$before") at+=("${to[0]:-}") names+=("$entry ($subject)")
      fi
    fi
    before=$entry
  done
fi
revisions=()
for i in "${!below[@]}"; do
  revisions+=("${below[$i]}")
  [ -z "${at[$i]}" ] || revisions+=("${at[$i]}")
done

declare -A seen=()
mkdir -p "$out/trees"
for commit in "${revisions[@]}"; do
  [ -z "${seen[$commit]:-}" ] || continue
  scratch=$(mktemp -d "$out/.tree.XXXXXX")
  tree=$scratch/tree
  mkdir -p "$tree"
  GIT_INDEX_FILE=$scratch/index "${git[@]}" --work-tree="$tree" read-tree --reset -u "$commit:packages/envoy" ||
    fail "could not read packages/envoy at $commit"
  # The tar holds the regular files alone, by name, so its bytes are the commit's and not the
  # filesystem's: a symbolic link is no file go build reads (go:embed refuses one) and its target is
  # not keyed, and a directory's own mode is its parent's (a set-group-id parent, as on a Kubernetes
  # volume with an fsGroup, passes its bit down) rather than anything git records. Extraction makes
  # each parent directory.
  (cd "$tree" && find . -type f -print0 | sort -z) > "$scratch/files" ||
    fail "could not list the files of $commit"
  tar -cf "$scratch/tree.tar" -C "$tree" --mtime=@0 --owner=0 --group=0 --numeric-owner \
    --format=gnu --mode=a=rX,u+w,a-st --null --no-recursion --files-from="$scratch/files" ||
    fail "could not write the tree of $commit"
  key=$(sha256sum "$scratch/tree.tar") || fail "could not hash the tree of $commit"
  key=${key%% *}
  if [ ! -e "$out/trees/$key.tar" ]; then
    mv "$scratch/tree.tar" "$out/trees/$key.tar"
  fi
  mods=$({ sha256sum < "$tree/go.mod" && sha256sum < "$tree/go.sum"; } | sha256sum) ||
    fail "could not hash the module files of $commit"
  mods=${mods%% *}
  if [ ! -e "$out/mods/$mods" ]; then
    mkdir -p "$out/mods/$mods/packages/envoy"
    cp "$tree/go.mod" "$tree/go.sum" "$out/mods/$mods/packages/envoy/"
  fi
  rm -rf -- "$scratch"
  seen[$commit]=$key
  echo "$commit $key $mods" >> "$out/revisions"
done

# label <revision>: the revision's name in the guard's messages.
label() {
  case $1 in
    "$base") echo base ;;
    "") echo head ;;
    *) echo "$1" ;;
  esac
}
for i in "${!below[@]}"; do
  added=$("${git[@]}" diff --name-only -z --no-renames --diff-filter=A "${below[$i]}" ${at[$i]:+"${at[$i]}"} -- "$migrations" |
    xargs -0 -r -n 1 basename | paste -sd /) ||
    fail "could not list the migrations the change below ${below[$i]} adds"
  printf '%s\t%s\t%s\t%s\t%s\t%s\n' "${seen[${below[$i]}]}" "${at[$i]:+${seen[${at[$i]}]}}" \
    "$(label "${below[$i]}")" "$(label "${at[$i]}")" "$added" "${names[$i]}" >> "$out/steps"
done
