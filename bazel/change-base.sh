#!/usr/bin/env bash
# change-base.sh <checkout> <commit> <out> <path>...: writes <out>/files/<path>, the bytes the
# commit holds at each path it holds as a file, and <out>/written, each such path a line, in the
# order written, for the repository of the change base
# (bazel/change_base.bzl). A path that ends in / names a directory: it writes each file the commit
# holds below it, at any depth, so a test reads a set whose members the base alone decides, but no
# Bazel BUILD file (BUILD or BUILD.bazel): one would make its directory of files/ a package of its
# own, where the repository's glob of files/ stops, and the test would read none of the files
# below it. A file's path that names a BUILD file is a usage error, for the same reason. A path
# the commit does not hold writes nothing. A file's path the commit holds as a directory, a
# symbolic link or a submodule fails, as does a directory's path it holds as no directory or a
# symbolic link or a submodule below one, and a commit that neither the checkout nor its origin
# holds: a test must not compare with a base it did not read.
#
# It reads the checkout's own objects. Where the checkout lacks the commit (a clone one commit
# deep), it fetches the commit alone from the checkout's origin, one commit deep and without the
# files' bytes, into a scratch repository of its own; git fetches the bytes of each path as it
# reads them. The scratch borrows none of the checkout's objects: a fetch would take a shallow
# clone's commits as whole histories and leave out the older commit it asked for. The scratch goes
# when the script ends, so no ref, shallow list or object of the checkout's is written.
#
# Exit codes: 0 done, 1 a read that failed (its reason on stderr), 2 a usage error.
set -euo pipefail

if [ "$#" -lt 4 ]; then
  echo "usage: change-base.sh <checkout> <commit> <out> <path>..." >&2
  exit 2
fi
checkout=$1 commit=$2 out=$3
shift 3

fail() {
  echo "change-base.sh: $*" >&2
  exit 1
}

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
  case ${path##*/} in BUILD | BUILD.bazel)
    echo "change-base.sh: $path is a Bazel BUILD file, which would make its directory of the change base's files a package of its own" >&2
    exit 2
    ;;
  esac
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
# <out>/files/<path>, names path in <out>/written, and fails on an entry that is no file.
write_file() {
  if [ "$3" != blob ] || { [ "$2" != 100644 ] && [ "$2" != 100755 ]; }; then
    fail "$commit holds $1 as a $3 of mode $2, not as a file"
  fi
  [[ $1 != *$'\n'* ]] || fail "$commit holds a file whose path holds a line break, which <out>/written cannot name"
  mkdir -p "$(dirname "$out/files/$1")"
  "${store[@]}" cat-file blob "$4" > "$out/files/$1" ||
    fail "could not read $1 ($4) at $commit"
  printf '%s\n' "$1" >> "$out/written"
}

mkdir -p "$out"
: > "$out/written"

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
  [ -n "$listing" ] || listing=$(mktemp)
  "${store[@]}" --literal-pathspecs ls-tree -r -z --full-tree "$commit" -- "$path" > "$listing" ||
    fail "could not list the files below $name at $commit"
  while IFS= read -r -d '' line; do
    read -r mode type oid <<< "${line%%$'\t'*}"
    file=${line#*$'\t'}
    case ${file##*/} in BUILD | BUILD.bazel) continue ;; esac
    write_file "$file" "$mode" "$type" "$oid"
  done < "$listing"
done
