#!/usr/bin/env bash
# tracked-tree.sh <listing> <tree>: the source_tree_tracked tool (bazel/tools/defs.bzl), run by
# with-tools.sh once it has copied the target's declared files into <tree>. It makes <tree> a git
# repository whose index holds the paths of <listing>, the paths the checkout's git index tracks
# (@tracked_files, bazel/tracked_files.bzl), and one commit of that index by a fixed author and
# date, so a check that asks git for the tracked files (git ls-files, git grep, an attribute
# pathspec) reads in the tree what it reads in the checkout:
# - each listed path's mode is the listed one, and each listed symbolic link is a link to the path
#   it names, in place of the file or directory the copy, which follows links, made of it;
# - a file git tracks that a .gitignore ignores is in the index, as in the checkout;
# - a declared file the listing does not hold is untracked, as an untracked file of the checkout
#   is: git ls-files --others lists it unless a .gitignore ignores it;
# - a listed file the tree lacks fails, naming it: the target's data do not hold a file git
#   tracks, and a check over the tree would pass over it unread;
# - an empty listing fails, with the reason the repository gives: a check that lists no file has
#   nothing to call clean.
# node_modules, which the bun_checkout tool may publish into the tree, is excluded, as
# source_tree_git excludes it.
#
# Exit codes: 0 done, 1 the tree does not hold the listing, 2 a usage error or a listing it cannot
# read.
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "usage: tracked-tree.sh <listing> <tree>" >&2
  exit 2
fi
listing=$1 tree=$2

refuse() {
  echo "tracked-tree.sh: $*" >&2
  exit 2
}

[ -r "$listing" ] || refuse "cannot read the listing of tracked paths $listing"
if [ ! -s "$listing" ]; then
  reason=$(cat "${listing%/*}/reason" 2> /dev/null || true)
  refuse "the listing of tracked paths $listing is empty, so the tracked files are unknown${reason:+: $reason}"
fi
cd "$tree"

unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_AUTHOR_NAME=source-tree \
  GIT_AUTHOR_EMAIL=source-tree@example.invalid GIT_COMMITTER_NAME=source-tree \
  GIT_COMMITTER_EMAIL=source-tree@example.invalid GIT_AUTHOR_DATE='2000-01-01T00:00:00Z' \
  GIT_COMMITTER_DATE='2000-01-01T00:00:00Z' LC_ALL=C
git init -q -b main .
mkdir -p .git/info
printf 'node_modules/\n' >> .git/info/exclude

paths=$(mktemp)
trap 'rm -f -- "$paths"' EXIT
count=0
missing=()
while IFS= read -r -d '' mode && IFS= read -r -d '' path && IFS= read -r -d '' target; do
  count=$((count + 1))
  case $mode in
    120000)
      rm -rf -- "$path"
      mkdir -p -- "$(dirname -- "$path")"
      ln -s -- "$target" "$path"
      ;;
    100644 | 100755)
      if [ -L "$path" ] || [ ! -f "$path" ]; then
        missing+=("$path")
        continue
      fi
      if [ "$mode" = 100755 ] && [ ! -x "$path" ]; then
        chmod +x -- "$path"
      elif [ "$mode" = 100644 ] && [ -x "$path" ]; then
        chmod -x -- "$path"
      fi
      ;;
    *) refuse "the listing $listing gives $path the mode $mode, which is no file or link" ;;
  esac
  printf '%s\0' "$path" >&3
done < "$listing" 3> "$paths"
fields=$(tr -cd '\0' < "$listing" | wc -c)
[ "$fields" -eq $((count * 3)) ] ||
  refuse "the listing $listing holds $fields fields, not three for each of the $count paths read: it is cut short"

if [ "${#missing[@]}" -gt 0 ]; then
  echo "tracked-tree.sh: the target's data hold no file at ${#missing[@]} of the $count paths git tracks, so a check over the tree would pass over them unread; declare them (//:tree holds the files of every package), or git rm a file you removed:" >&2
  printf '  %s\n' "${missing[@]:0:20}" >&2
  [ "${#missing[@]}" -le 20 ] || echo "  and $((${#missing[@]} - 20)) more" >&2
  exit 1
fi

git update-index --add -z --stdin < "$paths"
git commit -q --no-verify -m 'the tracked files'
indexed=$(git ls-files -z | tr -cd '\0' | wc -c)
[ "$indexed" -eq "$count" ] || {
  echo "tracked-tree.sh: the index holds $indexed paths, not the $count the listing holds" >&2
  exit 1
}
