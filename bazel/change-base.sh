#!/usr/bin/env bash
# change-base.sh [--tree] [--archive=<path>]... <checkout> <commit> <out> [<path>...]: writes
# <out>/files/<path>, the bytes the commit holds at each path it holds as a file, for the repository
# of the change base (bazel/git_facts.bzl). A path that ends in / names a directory: it writes each
# file the commit holds below it, at any depth, so a test reads a set whose members the base alone
# decides. A path the commit does not hold writes nothing. A file's path the commit holds as a
# directory, a symbolic link or a submodule fails, as does a directory's path it holds as no
# directory or a symbolic link or a submodule below one, and a commit that neither the checkout nor
# its origin holds: a test must not compare with a base it did not read.
#
# --tree also writes <out>/tree.z, the commit's whole listing (`git ls-tree -r -z --full-tree`), or
# with each --scope=<path> only its entries below those paths, from which a test's copy builds the
# base's tree. Each --archive=<path> also writes the commit's files at that path below
# <out>/archive/, as `git archive` lays them out (links and modes kept), for a test that builds the
# base; a path the commit does not hold writes nothing there either.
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

usage="usage: change-base.sh [--tree [--scope=<path>]...] [--archive=<path>]... <checkout> <commit> <out> [<path>...]"
tree=false
archives=() scopes=()
while [ "$#" -gt 0 ]; do
  case $1 in
    --tree) tree=true ;;
    --scope=*) scopes+=("${1#--scope=}") ;;
    --archive=*) archives+=("${1#--archive=}") ;;
    *) break ;;
  esac
  shift
done
if [ "$#" -lt 3 ] || { [ "$#" -eq 3 ] && [ "$tree" = false ] && [ "${#archives[@]}" -eq 0 ]; }; then
  echo "$usage" >&2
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

for path in "$@" "${archives[@]}" "${scopes[@]}"; do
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
  [ -n "$listing" ] || listing=$(mktemp)
  "${store[@]}" --literal-pathspecs ls-tree -r -z --full-tree "$commit" -- "$path" > "$listing" ||
    fail "could not list the files below $name at $commit"
  while IFS= read -r -d '' line; do
    read -r mode type oid <<< "${line%%$'\t'*}"
    write_file "${line#*$'\t'}" "$mode" "$type" "$oid"
  done < "$listing"
done

if [ "$tree" = true ]; then
  mkdir -p "$out"
  "${store[@]}" --literal-pathspecs ls-tree -r -z --full-tree "$commit" -- "${scopes[@]%/}" > "$out/tree.z" ||
    fail "could not list the files of $commit"
  [ -s "$out/tree.z" ] || fail "$commit lists no file${scopes[*]:+ below ${scopes[*]}}"
fi

if [ "${#archives[@]}" -gt 0 ]; then
  held=()
  for path in "${archives[@]}"; do
    entry=$("${store[@]}" --literal-pathspecs ls-tree --full-tree "$commit" -- "${path%/}") ||
      fail "could not list ${path%/} at $commit"
    [ -z "$entry" ] || held+=("${path%/}")
  done
  mkdir -p "$out/archive"
  if [ "${#held[@]}" -gt 0 ]; then
    # pipefail fails the read where either side fails.
    "${store[@]}" --literal-pathspecs archive --format=tar "$commit" -- "${held[@]}" | tar -x -C "$out/archive" ||
      fail "could not write the files of $commit at ${held[*]}"
  fi
fi
