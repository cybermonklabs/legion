#!/usr/bin/env bash
# revisions.sh <checkout> <out>: the server sources dispatch-readme-guard compares, for the
# repository of declared builds (revisions.bzl). It writes:
#   <out>/state                one line: base, none (CI_COMPARISON_KIND=none) or unset (no
#                              LEGION_BASE_SHA, as in the targets job or a local run with no base);
#   <out>/revisions            one line for each commit whose server the guard builds below the
#                              working tree, in the order the guard asks for them: the commit, its
#                              key (the sha256 of its tree's tar) and its module key (a sha256 of
#                              its go.mod and go.sum); empty where the guard builds none;
#   <out>/trees/<key>.tar      the packages/envoy of each key, as a tar whose bytes depend on the
#                              files alone (the regular files' names, contents and executable bits;
#                              no directory entry, so no directory mode): commits whose
#                              packages/envoy holds the same files share one key, one tar and so
#                              one build, which no commit id names;
#   <out>/mods/<module key>/packages/envoy/go.mod and go.sum, the files a module tree is read from:
#                              trees whose go.mod and go.sum are the same share one module tree.
#
# It picks the revisions as the guard does (main.go, check and changeSteps). A merged range
# judges each first-parent entry separately, or each pull request of an integration merge from
# its merge base with what lies below it. Only a change that edits the README beside other files
# needs the builds on both sides. A later entry that puts the README back does not erase an
# earlier edit. On every other run, one change, and on a merged range with no entry: none where
# the README is unchanged between LEGION_BASE_SHA and the working tree, and the base otherwise.
# The working tree's server is the go_binary Bazel builds from the workspace. The guard fails if
# this repository holds no build of a revision it needs.
#
# Each tree is read from the checkout's objects with a read-tree of an index of its own into a
# scratch work tree: git fetches the blobs a blobless checkout lacks in one batch, as a checkout
# does, and writes nothing to the checkout's index, work tree or refs.
#
# It needs GNU tar (--mtime, --mode and --null --files-from), as CI's runners and the Linux dev
# boxes have.
#
# Exit codes: 0 done, 1 a read that failed (its reason on stderr), 2 a usage error.
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "usage: revisions.sh <checkout> <out>" >&2
  exit 2
fi
checkout=$1 out=$2
readme=packages/envoy/cmd/dispatch/README.md

fail() {
  echo "revisions.sh: $*" >&2
  exit 1
}

# A variable that points git at another store, work tree or index would read another repository.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
# A fetch that needs a credential fails by name rather than waiting on a prompt no one answers.
export GIT_TERMINAL_PROMPT=0 LC_ALL=C
git=(git -C "$checkout" -c core.sparseCheckout=false -c core.sparseCheckoutCone=false)

mkdir -p "$out"
# Absolute, so tar's -C below leaves the list of files it reads where it was.
out=$(cd "$out" && pwd)
: > "$out/revisions"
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

revisions=()
# add_change <before> [<after>]: declare the builds a change needs; no after means the working tree.
add_change() {
  local before=$1 changed
  shift
  if differs "$before" "$@"; then
    changed=$("${git[@]}" diff --name-only "$before" "$@" --) ||
      fail "could not list the files changed from $before"
    if [ "$changed" != "$readme" ]; then
      revisions+=("$before")
      [ "$#" -eq 0 ] || revisions+=("$1")
    fi
  fi
}

entries=()
if [ "${REGISTRY_MODE:-}" = merged-range ]; then
  listed=$("${git[@]}" rev-list --first-parent --reverse --parents "$base..HEAD") ||
    fail "could not list the entries of $base..HEAD"
  [ -z "$listed" ] || mapfile -t entries <<< "$listed"
fi
if [ "${#entries[@]}" -eq 0 ]; then
  differs "$base" || exit 0
  revisions=("$base")
else
  before=$base
  for i in "${!entries[@]}"; do
    read -r -a fields <<< "${entries[$i]}"
    entry=${fields[0]}
    members=()
    if [ "${#fields[@]}" -ge 4 ]; then
      for parent in "${fields[@]:2}"; do
        status=0
        "${git[@]}" merge-base --is-ancestor "$parent" "$base" || status=$?
        case $status in
          0) ;;
          1) members+=("$parent") ;;
          *) fail "could not read whether $base holds $parent" ;;
        esac
      done
    fi
    if [ "${#members[@]}" -eq 0 ]; then
      if [ "$i" -lt $((${#entries[@]} - 1)) ]; then
        add_change "$before" "$entry"
      else
        add_change "$before"
      fi
    else
      first=${fields[1]}
      for member in "${members[@]}"; do
        below=("$first" "$base")
        if [ "${#members[@]}" -gt 1 ]; then
          held=$("${git[@]}" rev-list "$member" "^$first") ||
            fail "could not list the commits $member holds that $first lacks"
          for other in "${members[@]}"; do
            if [ "$other" != "$member" ] && [[ $'\n'$held$'\n' == *$'\n'"$other"$'\n'* ]]; then
              below+=("$other")
            fi
          done
        fi
        member_base=$("${git[@]}" merge-base "$member" "${below[@]}") ||
          fail "could not find where $member leaves the commits below it"
        add_change "$member_base" "$member"
      done
      if [ "$i" -eq $((${#entries[@]} - 1)) ]; then
        add_change "$entry"
      fi
    fi
    before=$entry
  done
fi

declare -A seen=()
mkdir -p "$out/trees"
for commit in "${revisions[@]}"; do
  [ -z "${seen[$commit]:-}" ] || continue
  seen[$commit]=1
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
  echo "$commit $key $mods" >> "$out/revisions"
done
