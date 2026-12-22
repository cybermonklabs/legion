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
# It picks the revisions as the guard does (main.go, check and changeSteps). On a run that checks a
# merged range (REGISTRY_MODE=merged-range) with entries, the revisions below and at each
# first-parent entry of base..HEAD that edits the README and changes more than the README, whatever
# the README reads at HEAD: an entry whose edit a later entry puts back is judged, and built, all
# the same, and a range in which no entry touches the README writes none. On every other run, one
# change, and on a merged range with no entry: none where the README is unchanged between the change
# base, LEGION_BASE_SHA, and the working tree, and the base otherwise. The working tree's own server
# is the go_binary Bazel builds from the workspace, so no revision here stands for it. The guard
# looks each revision up by its commit and fails, naming it, where this repository holds no build
# of it.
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

# A variable that points git at another store, work tree, index or history would read another
# repository. git names each variable local to a repository; GIT_CONFIG_PARAMETERS and
# GIT_CONFIG_COUNT, which carry settings that git passes on to a command it runs in another
# repository, stay.
local_variables=$(git rev-parse --local-env-vars) ||
  fail "could not list the variables local to a repository (git rev-parse --local-env-vars)"
for variable in $local_variables; do
  case $variable in
    GIT_CONFIG_PARAMETERS | GIT_CONFIG_COUNT) ;;
    *) unset "$variable" ;;
  esac
done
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
entries=()
if [ "${REGISTRY_MODE:-}" = merged-range ]; then
  listed=$("${git[@]}" rev-list --first-parent --reverse "$base..HEAD") ||
    fail "could not list the entries of $base..HEAD"
  [ -z "$listed" ] || mapfile -t entries <<< "$listed"
fi
if [ "${#entries[@]}" -eq 0 ]; then
  differs "$base" || exit 0
  revisions=("$base")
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
        revisions+=("$before")
        [ "${#to[@]}" -eq 0 ] || revisions+=("$entry")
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
