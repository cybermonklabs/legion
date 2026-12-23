#!/usr/bin/env bash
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

unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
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
  store=(git -C "$checkout" --git-dir="$scratch")
  "${store[@]}" fetch -q --no-tags --depth=1 --filter=blob:none origin "$commit" ||
    fail "the checkout lacks $commit, and the fetch of it from $origin failed"
  "${store[@]}" cat-file -e "$commit^{commit}" ||
    fail "the fetch of $commit from $origin did not bring it"
fi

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
