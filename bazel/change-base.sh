#!/usr/bin/env bash
# change-base.sh [--name <pattern>]... <checkout> <commit> <out> <path>...: writes
# <out>/files/<path>, the bytes the commit holds at each path it holds as a file, for the
# repository of the change base (bazel/change_base.bzl). A path that ends in / names a directory:
# it writes each file the commit holds below it, at any depth, so a test reads a set whose members
# the base alone decides. A path the commit does not hold writes nothing. A file's path the commit
# holds as a directory, a symbolic link or a submodule fails, as does a directory's path it holds
# as no directory or a symbolic link or a submodule below one, and a commit that neither the
# checkout nor its origin holds: a test must not compare with a base it did not read.
#
# With --name, it also writes <out>/named: the path of every file the commit holds, anywhere in its
# tree, whose own name matches one of the patterns (bash's [[ == ]] patterns, each a name with no
# /), each path followed by a NUL byte, in byte order, so a name that holds a newline reads as one
# path; a commit with no such file writes it empty. A test that asks where the base holds a name
# reads the names alone, and its key moves only when a file of such a name comes or goes, not with
# every file of the base. An entry of a matching name that the commit holds as a symbolic link or a
# submodule fails, as a file's path held so does. Without --name it writes no named.
#
# It reads the checkout's own objects. Where the checkout lacks the commit (a clone one commit
# deep), it fetches the commit alone from the checkout's origin, one commit deep and without the
# files' bytes, into a scratch repository of its own; git fetches the bytes of a file's path as it
# reads it, and those below a directory's path in one request before it reads them, as it does in
# a checkout that is a partial clone. The scratch borrows none of the checkout's objects: a fetch
# would take a shallow clone's commits as whole histories and leave out the older commit it asked
# for. The scratch goes when the script ends, so no ref, shallow list or object of the checkout's
# is written.
#
# Exit codes: 0 done, 1 a read that failed (its reason on stderr), 2 a usage error.
set -euo pipefail

usage="usage: change-base.sh [--name <pattern>]... <checkout> <commit> <out> <path>..."
fail() {
  echo "change-base.sh: $*" >&2
  exit 1
}

patterns=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    --name)
      if [ "$#" -lt 2 ] || [ -z "$2" ] || [[ $2 == */* ]]; then
        echo "change-base.sh: --name takes a pattern of a file's own name, which holds no /; $usage" >&2
        exit 2
      fi
      patterns+=("$2")
      shift 2
      ;;
    *) break ;;
  esac
done
if [ "$#" -lt 4 ]; then
  echo "$usage" >&2
  exit 2
fi
checkout=$1 commit=$2 out=$3
shift 3

# A variable that points git at another store, work tree or index would read another repository.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
# A fetch that needs a credential fails by name rather than waiting on a prompt no one answers.
export GIT_TERMINAL_PROMPT=0 LC_ALL=C

for path in "$@"; do
  name=${path%/}
  if [[ -z $name || $name == /* || $name == */ || /$name/ == */../* || /$name/ == */./* || /$name/ == *//* ]]; then
    echo "change-base.sh: $path is not a file's or a directory's path below the repository's root" >&2
    exit 2
  fi
done
[[ $commit =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] ||
  fail "$commit is not a full commit id"
git -C "$checkout" rev-parse --git-dir > /dev/null ||
  fail "$checkout is not a git checkout, and the change base is read from its objects"

store=(git -C "$checkout")
scratch=
listing=
trap '[ -z "$listing" ] || rm -f -- "$listing"; [ -z "$scratch" ] || rm -rf -- "$scratch"' EXIT
if ! git -C "$checkout" cat-file -e "$commit^{commit}" 2> /dev/null; then
  origin=$(git -C "$checkout" remote get-url origin) ||
    fail "the checkout lacks $commit and names no origin to fetch it from"
  mkdir -p "$out"
  scratch=$(mktemp -d "$out/.fetch.XXXXXX")
  scratch=$(cd "$scratch" && pwd)
  git init -q --bare "$scratch"
  git -C "$scratch" remote add origin "$origin"
  # From the checkout's directory, so an origin that is a relative path names what it names there.
  store=(git -C "$checkout" --git-dir="$scratch")
  "${store[@]}" fetch -q --no-tags --depth=1 --filter=blob:none origin "$commit" ||
    fail "the checkout lacks $commit, and the fetch of it from $origin failed"
  "${store[@]}" cat-file -e "$commit^{commit}" ||
    fail "the fetch of $commit from $origin did not bring it"
fi

# write_file <path> <mode> <type> <oid>: writes the blob oid, which the commit holds at path, to
# <out>/files/<path>, and fails on an entry that is no file.
write_file() {
  if [ "$3" != blob ] || { [ "$2" != 100644 ] && [ "$2" != 100755 ]; }; then
    fail "$commit holds $1 as a $3 of mode $2, not as a file"
  fi
  mkdir -p "$(dirname "$out/files/$1")"
  "${store[@]}" cat-file blob "$4" > "$out/files/$1" ||
    fail "could not read $1 ($4) at $commit"
}

for path in "$@"; do
  name=${path%/}
  entry=$("${store[@]}" --literal-pathspecs ls-tree --full-tree "$commit" -- "$name") ||
    fail "could not list $name at $commit"
  [ -n "$entry" ] || continue
  read -r mode type oid _ <<< "$entry"
  if [ "$name" = "$path" ]; then
    write_file "$path" "$mode" "$type" "$oid"
    continue
  fi
  [ "$type" = tree ] || fail "$commit holds $name as a $type of mode $mode, not as a directory"
  # In a partial clone, which CI's checkout and the scratch are, git fetches a blob it lacks as a
  # read reaches it, one request to origin per blob, so a base whose files a change edits by the
  # hundred would cost as many requests, each of which can fail. A diff from the empty tree reads
  # every file below the path, and git fetches the blobs a diff needs together before it reads any
  # (internal/pgmigrate/gitfs does the same), so each read below finds its blob present.
  empty=$("${store[@]}" hash-object -t tree /dev/null) || fail "could not name the empty tree"
  "${store[@]}" diff --stat --no-color --no-ext-diff --no-textconv --no-renames "$empty" "$commit:$name" > /dev/null ||
    fail "could not fetch the files below $name at $commit"
  [ -n "$listing" ] || listing=$(mktemp)
  "${store[@]}" --literal-pathspecs ls-tree -r -z --full-tree "$commit" -- "$path" > "$listing" ||
    fail "could not list the files below $name at $commit"
  while IFS= read -r -d '' line; do
    read -r mode type oid <<< "${line%%$'\t'*}"
    write_file "${line#*$'\t'}" "$mode" "$type" "$oid"
  done < "$listing"
done

# named: every file of the whole commit whose own name matches a --name pattern, in the order git
# lists a tree's files, which is the byte order of their paths (a tree sorts each entry by its
# name, a directory's with / after it, as the paths below it read).
if [ "${#patterns[@]}" -gt 0 ]; then
  [ -n "$listing" ] || listing=$(mktemp)
  "${store[@]}" ls-tree -r -z --full-tree "$commit" > "$listing" ||
    fail "could not list the files of $commit"
  named=()
  while IFS= read -r -d '' line; do
    file=${line#*$'\t'}
    for pattern in "${patterns[@]}"; do
      # shellcheck disable=SC2053 # the right side is a pattern, as --name says
      [[ ${file##*/} == $pattern ]] || continue
      read -r mode type _ <<< "${line%%$'\t'*}"
      if [ "$type" != blob ] || { [ "$mode" != 100644 ] && [ "$mode" != 100755 ]; }; then
        fail "$commit holds $file, whose name matches $pattern, as a $type of mode $mode, not as a file"
      fi
      named+=("$file")
      break
    done
  done < "$listing"
  mkdir -p "$out"
  : > "$out/named"
  [ "${#named[@]}" -eq 0 ] || printf '%s\0' "${named[@]}" > "$out/named"
fi
