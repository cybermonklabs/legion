#!/usr/bin/env bash
# tracked-files.sh <checkout> <out> [<pathspec>...]: writes <out>, the paths the checkout's git
# index tracks, or with pathspecs those of them the pathspecs match (git's own pathspecs, magic such
# as `:(glob)**/.changes/**` among them), for the repository of bazel/tracked_files.bzl: for each
# entry, in the index's order, three fields,
# each ended by a NUL: its mode (100644, 100755 or 120000), its path, and for a symbolic link the
# path the link names (its blob in the index), else nothing. It prints the absolute path of the
# index file first, also where the listing then fails, so a refusal (a submodule) ends with the
# next change to the index; and on success, below it, the absolute path of the directory of each
# path the index lists, one a line. The repository rule watches the file's bytes and each
# directory's entries.
#
# It writes no object id: a test that holds the listing holds the tree's files already, so the
# listing changes only where a path is added or removed, or changes its mode or the path it names.
# An unmerged path's later stages are left out, so each path is listed once. A path with nothing
# at it in the working tree is left out: a removal the index does not hold, such as an unstaged rm
# or any uncommitted removal in a colocated jj workspace, whose index jj writes from @-. No check
# read a file there in the checkout either, and a removal or a restore changes the entries of the
# directory that holds the path, which the repository rule watches. A submodule (mode 160000)
# fails: no target can hold a submodule's files, and a check over the listed paths would pass over
# them unread.
#
# It reads the checkout's own objects alone (GIT_NO_LAZY_FETCH): a link's blob is one the checkout
# holds as it checked the link out.
#
# Exit codes: 0 done, 1 a read that failed (its reason on stderr), 2 a usage error.
set -euo pipefail

if [ "$#" -lt 2 ]; then
  echo "usage: tracked-files.sh <checkout> <out> [<pathspec>...]" >&2
  exit 2
fi
checkout=$1 out=$2
shift 2

fail() {
  echo "tracked-files.sh: $*" >&2
  exit 1
}

# A variable that points git at another store, work tree or index would read another repository,
# and one that changes how a pathspec reads would list other paths.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES \
  GIT_LITERAL_PATHSPECS GIT_GLOB_PATHSPECS GIT_NOGLOB_PATHSPECS GIT_ICASE_PATHSPECS
export GIT_NO_LAZY_FETCH=1 GIT_TERMINAL_PROMPT=0 LC_ALL=C

index=$(git -C "$checkout" rev-parse --path-format=absolute --git-path index 2> /dev/null) ||
  fail "$checkout is not a git checkout, so the paths it tracks are unknown"
printf '%s\n' "$index"

raw=$(mktemp)
listing=$(mktemp "$out.XXXXXX")
trap 'rm -f -- "$raw" "$listing"' EXIT
git -C "$checkout" ls-files --stage -z -- "$@" > "$raw" || fail "git ls-files --stage failed in $checkout"

count=0
last=
declare -A directories=()
while IFS= read -r -d '' record; do
  # <mode> SP <object> SP <stage> TAB <path>
  meta=${record%%$'\t'*}
  path=${record#*$'\t'}
  mode=${meta%% *}
  rest=${meta#* }
  object=${rest%% *}
  if [ "$path" = "$last" ]; then
    continue
  fi
  last=$path
  # The directory is recorded before the existence test, so the directory of a removed path is
  # watched too, and its restore fetches the listing again.
  case $path in
    */*) directories[$checkout/${path%/*}]=1 ;;
    *) directories[$checkout]=1 ;;
  esac
  if [ ! -e "$checkout/$path" ] && [ ! -L "$checkout/$path" ]; then
    continue
  fi
  target=
  case $mode in
    100644 | 100755) ;;
    120000)
      target=$(git -C "$checkout" cat-file blob "$object") ||
        fail "cannot read the blob $object of the symbolic link $path"
      ;;
    160000) fail "$path is a submodule: no target can hold its files, and a check over the tracked paths would pass over them unread" ;;
    *) fail "$path has the mode $mode, which is no file, link or submodule" ;;
  esac
  printf '%s\0%s\0%s\0' "$mode" "$path" "$target"
  count=$((count + 1))
done < "$raw" > "$listing"
[ "$count" -gt 0 ] || fail "the index of $checkout tracks no path${1+ that the pathspecs $* match}"
mv -- "$listing" "$out"
printf '%s\n' "${!directories[@]}" | sort
