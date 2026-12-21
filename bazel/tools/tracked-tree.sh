#!/usr/bin/env bash
# tracked-tree.sh: the tree of the source_tree_tracked tool (bazel/tools/defs.bzl).
#
# tracked-tree.sh build [--commit] <listing> <out> <files>: the action of a tracked_tree target
# (bazel/tracked_tree.bzl), run from the execution root. It copies each declared file <files> names
# (one path a line, the path of a source file of the main repository, which is its path in the
# tree) into <out>, and makes <out> a git repository whose index holds the paths of <listing>, the
# paths the checkout's git index tracks (bazel/tracked_files.bzl), with their modes, so a check that
# asks git for the tracked files (git ls-files, git grep, an attribute pathspec) reads in the tree
# what it reads in the checkout:
# - a file git tracks that a .gitignore ignores is in the index, as in the checkout;
# - a declared file the listing does not hold is untracked, as an untracked file of the checkout
#   is: git ls-files --others lists it unless a .gitignore ignores it;
# - a listed symbolic link is in the index with its target, and nothing is at its path or below
#   it in the tree: git grep and the checks read no link, as they read none in the checkout, and a
#   copy of what a link names would be an untracked file the checkout does not hold;
# - a listed file the declared files lack fails, naming it: a check over the tree would pass over
#   it unread;
# - an empty listing fails, with the reason the repository gives, and so does a listing cut short.
# The index is the only git state: its object ids are hashed without writing an object, and it
# holds no file times, so the tree's bytes are a function of the declared files and the listing
# alone, and HEAD is unborn. The checks read files from the tree, never objects.
# With --commit (tracked_tree's commit), for a check that reads HEAD (git ls-tree HEAD, git show
# HEAD:<path>), it also writes each listed file's and link's object and one commit of the index
# by a fixed author and date on main, so HEAD is the index. The objects are written at zlib level 0,
# stored rather than compressed, so their bytes do not depend on how a zlib build compresses, and no
# reflog is written, so the tree's bytes are still a function of the declared files and the listing.
#
# tracked-tree.sh check <tree>: run by with-tools.sh before a test reads <tree> in place. It fails
# when <tree> holds a symbolic link (git grep reads none, so a file staged as a link would be passed
# over unread) or when a file its index tracks is no regular file there.
#
# Exit codes: 0 done, 1 the tree does not hold the listing, 2 a usage error or a listing it cannot
# read.
set -euo pipefail

usage='usage: tracked-tree.sh build [--commit] <listing> <out> <files> | tracked-tree.sh check <tree>'
refuse() {
  echo "tracked-tree.sh: $*" >&2
  exit 2
}
fail() {
  echo "tracked-tree.sh: $*" >&2
  exit 1
}
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 LC_ALL=C

check() {
  local tree=$1 link mode path entries=0 lacking=()
  [ -f "$tree/.git/index" ] || fail "$tree holds no .git/index, so it is no tracked tree"
  link=$(find "$tree" -type l -print -quit)
  [ -z "$link" ] || fail "the tracked tree holds the symbolic link $link: git grep reads no link, so a check would pass over the file it stands for unread"
  while IFS= read -r -d '' entry; do
    entries=$((entries + 1))
    mode=${entry%% *}
    path=${entry#*$'\t'}
    case $mode in
      100644 | 100755) [ -f "$tree/$path" ] || lacking+=("$path") ;;
    esac
  done < <(git -C "$tree" -c safe.directory="$tree" ls-files --stage -z)
  [ "$entries" -gt 0 ] || fail "the index of $tree tracks no path"
  [ "${#lacking[@]}" -eq 0 ] || fail "the tracked tree $tree holds no file at ${#lacking[@]} path(s) its index tracks: ${lacking[*]:0:20}"
}

build() {
  local listing=$1 out=$2 files=$3 commit=$4 mode path target count=0 fields reason
  [ -r "$listing" ] || refuse "cannot read the listing of tracked paths $listing"
  if [ ! -s "$listing" ]; then
    reason=$(cat "${listing%/*}/reason" 2> /dev/null || true)
    refuse "the listing of tracked paths $listing is empty, so the tracked files are unknown${reason:+: $reason}"
  fi
  local -A links=()
  local regular=() modes=()
  while IFS= read -r -d '' mode && IFS= read -r -d '' path && IFS= read -r -d '' target; do
    count=$((count + 1))
    [[ $path != *$'\n'* ]] || refuse "the listing $listing holds a path with a line end, which git hash-object --stdin-paths cannot read: $path"
    case $mode in
      120000) links[$path]=$target ;;
      100644 | 100755)
        regular+=("$path")
        modes+=("$mode")
        ;;
      *) refuse "the listing $listing gives $path the mode $mode, which is no file or link" ;;
    esac
  done < "$listing"
  fields=$(tr -cd '\0' < "$listing" | wc -c)
  [ "$fields" -eq $((count * 3)) ] ||
    refuse "the listing $listing holds $fields fields, not three for each of the $count paths read: it is cut short"

  mkdir -p "$out"
  # Each declared file but those at or below a listed link, copied to its path in the tree.
  local file dir
  while IFS= read -r file; do
    [ -n "$file" ] || continue
    # A path with a .git component is no file git tracks: the .git file of a linked worktree,
    # which a glob of the root package holds there, would also make the tree's own .git a file.
    case /$file/ in */.git/*) continue ;; esac
    dir=$file
    while :; do
      [ -z "${links[$dir]+set}" ] || continue 2
      case $dir in */*) dir=${dir%/*} ;; *) break ;; esac
    done
    printf '%s\0' "$file"
  done < "$files" | xargs -0 -r cp --parents -L -t "$out" --

  local lacking=()
  for path in "${regular[@]}"; do
    if [ ! -f "$out/$path" ] || [ -L "$out/$path" ]; then
      lacking+=("$path")
    fi
  done
  if [ "${#lacking[@]}" -gt 0 ]; then
    echo "tracked-tree.sh: the target's data hold no file at ${#lacking[@]} of the $count paths git tracks, so a check over the tree would pass over them unread; declare them (//:tree holds the files of every package):" >&2
    printf '  %s\n' "${lacking[@]:0:20}" >&2
    [ "${#lacking[@]}" -le 20 ] || echo "  and $((${#lacking[@]} - 20)) more" >&2
    exit 1
  fi

  cd "$out"
  git init -q --template= .
  printf 'ref: refs/heads/main\n' > .git/HEAD
  printf '[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = false\n' > .git/config
  # Bazel keeps no empty directory of a tree artifact (bazelbuild/bazel#15901), so a tree a cache
  # hit gives would lack objects and refs, which hold only empty directories, and git reads a .git
  # without them as no repository. An empty file in each keeps them; git reads neither.
  : > .git/objects/.keep
  : > .git/refs/.keep
  local oids=() info i write=() tree_id commit_id
  # With --commit each object is written, stored rather than compressed (level 0).
  if [ "$commit" = yes ]; then
    write=(-w)
    export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=core.compression GIT_CONFIG_VALUE_0=0 \
      GIT_CONFIG_KEY_1=core.looseCompression GIT_CONFIG_VALUE_1=0
  fi
  mapfile -t oids < <(printf '%s\n' "${regular[@]}" | git hash-object "${write[@]}" --no-filters --stdin-paths)
  [ "${#oids[@]}" -eq "${#regular[@]}" ] || fail "git hash-object gave ${#oids[@]} ids for ${#regular[@]} files"
  info=$(mktemp)
  for i in "${!regular[@]}"; do
    printf '%s %s\t%s\0' "${modes[$i]}" "${oids[$i]}" "${regular[$i]}"
  done > "$info"
  for path in "${!links[@]}"; do
    printf '120000 %s\t%s\0' "$(printf '%s' "${links[$path]}" | git hash-object "${write[@]}" --no-filters --stdin)" "$path"
  done >> "$info"
  git update-index -z --index-info < "$info"
  rm -f -- "$info"
  [ "$(git ls-files -z | tr -cd '\0' | wc -c)" -eq "$count" ] || fail "the index holds another number of paths than the $count the listing holds"
  [ "$commit" = yes ] || return 0
  # One commit of the index on main, by a fixed author and date; the ref is written as a file, so
  # no reflog records the time of the build.
  tree_id=$(git write-tree) || fail "git write-tree failed"
  commit_id=$(GIT_AUTHOR_NAME=tracked-tree GIT_AUTHOR_EMAIL=tracked-tree@example.invalid \
    GIT_COMMITTER_NAME=tracked-tree GIT_COMMITTER_EMAIL=tracked-tree@example.invalid \
    GIT_AUTHOR_DATE='2000-01-01T00:00:00Z' GIT_COMMITTER_DATE='2000-01-01T00:00:00Z' \
    git commit-tree -m 'the tracked files' "$tree_id") || fail "git commit-tree failed"
  mkdir -p .git/refs/heads
  printf '%s\n' "$commit_id" > .git/refs/heads/main
}

case ${1:-} in
  build)
    shift
    commit=no
    if [ "${1:-}" = --commit ]; then
      commit=yes
      shift
    fi
    [ "$#" -eq 3 ] || refuse "$usage"
    build "$1" "$2" "$3" "$commit"
    ;;
  check)
    [ "$#" -eq 2 ] || refuse "$usage"
    check "$2"
    ;;
  *) refuse "$usage" ;;
esac
