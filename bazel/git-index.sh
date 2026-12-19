#!/usr/bin/env bash
# git-index.sh <checkout> <out> [<pathspec>...]: writes <out>/index.z, the paths the checkout's git
# index holds, or with pathspecs those of them the pathspecs match (git's own pathspecs, magic such
# as `:(glob)packages/envoy/**/migrations/**` among them), for the git_facts repository that asks
# for its index (bazel/git_facts.bzl). A check's copy of its declared files
# (bazel/tools/git-facts-checkout.sh) builds its own index from it, so the check asks git which
# files are tracked and reads no checkout.
#
# Each entry is four fields, each ended by a NUL: its mode; its object id, the blob a file or a link
# is or the commit a submodule names; its path; and for a symbolic link the text it points to, as
# the index holds it, and for a file or a submodule nothing. A file's bytes are not here: the copy
# reads them from the files the check declares, and makes the index of these ids without reading
# a file's bytes, as git's own index is: so HEAD is the checkout's index, what it stages, and the
# facts change where a path is added, removed, staged with other bytes or another mode.
#
# An index that holds a path unmerged, an entry of a mode git has no other kind of, or no path at
# all fails: a check must not ask a tracked list it could not read.
#
# Exit codes: 0 done, 1 a read that failed (its reason on stderr), 2 a usage error.
set -euo pipefail

if [ "$#" -lt 2 ]; then
  echo "usage: git-index.sh <checkout> <out> [<pathspec>...]" >&2
  exit 2
fi
checkout=$1 out=$2
shift 2

fail() {
  echo "git-index.sh: $*" >&2
  exit 1
}

# A variable that points git at another store, work tree or index would read another repository.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES \
  GIT_LITERAL_PATHSPECS GIT_GLOB_PATHSPECS GIT_NOGLOB_PATHSPECS GIT_ICASE_PATHSPECS
export GIT_TERMINAL_PROMPT=0 LC_ALL=C

git -C "$checkout" rev-parse --git-dir > /dev/null ||
  fail "$checkout is not a git checkout, and its index is what this reads"

listing=$(mktemp)
trap 'rm -f -- "$listing" "$out/index.z.partial"' EXIT
git -C "$checkout" ls-files --stage -z -- "$@" > "$listing" ||
  fail "could not list the index of $checkout"

mkdir -p "$out"
count=0
{
  while IFS= read -r -d '' line; do
    # `<mode> <object> <stage>\t<path>`, split by expansions: a here-string a line would write a
    # temporary file for each of the tens of thousands of entries.
    path=${line#*$'\t'} meta=${line%%$'\t'*}
    mode=${meta%% *} rest=${meta#* }
    oid=${rest%% *} stage=${rest#* }
    [ "$stage" = 0 ] || fail "the index holds $path unmerged (stage $stage): resolve it first"
    printf '%s\0%s\0%s\0' "$mode" "$oid" "$path"
    case $mode in
      100644 | 100755) ;;
      120000) git -C "$checkout" cat-file blob "$oid" || fail "could not read the link $path ($oid)" ;;
      160000) ;;
      *) fail "the index holds $path with mode $mode, which is no file, link or submodule" ;;
    esac
    printf '\0'
    count=$((count + 1))
  done < "$listing"
  [ "$count" -gt 0 ] || fail "the index of $checkout holds no path"
} > "$out/index.z.partial"
mv -- "$out/index.z.partial" "$out/index.z"
