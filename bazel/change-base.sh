#!/usr/bin/env bash
set -euo pipefail

usage="usage: change-base.sh [--local-commit] [--list-blobs [--oids-only] [--preserve-symlinks]] [--exclude-path <path>]... [--suffix <suffix>]... [--name <pattern>]... <checkout> <commit> <out> <path>..."
fail() {
  echo "change-base.sh: $*" >&2
  exit 1
}

patterns=()
suffixes=()
excluded_paths=()
local_commit=false
list_blobs=false
oids_only=false
preserve_symlinks=false
while [ "$#" -gt 0 ]; do
  case "$1" in
    --local-commit) local_commit=true; shift ;;
    --list-blobs) list_blobs=true; shift ;;
    --oids-only) oids_only=true; shift ;;
    --preserve-symlinks) preserve_symlinks=true; shift ;;
    --exclude-path)
      if [ "$#" -lt 2 ]; then
        echo "change-base.sh: --exclude-path takes a relative file or directory path; $usage" >&2
        exit 2
      fi
      excluded_paths+=("$2")
      shift 2
      ;;
    --suffix)
      if [ "$#" -lt 2 ] || [ -z "$2" ] || [[ $2 == */* ]] || [[ $2 == *$'\n'* ]]; then
        echo "change-base.sh: --suffix takes a nonempty file-name suffix with no / or newline; $usage" >&2
        exit 2
      fi
      suffixes+=("$2")
      shift 2
      ;;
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
if ! "$list_blobs" && { "$oids_only" || "$preserve_symlinks"; }; then
  echo "change-base.sh: --oids-only and --preserve-symlinks need --list-blobs; $usage" >&2
  exit 2
fi
checkout=$1 commit=$2 out=$3
shift 3

local_variables=$(git rev-parse --local-env-vars) ||
  fail "could not list the variables local to a repository (git rev-parse --local-env-vars)"
for variable in $local_variables; do
  case $variable in
    GIT_CONFIG_PARAMETERS | GIT_CONFIG_COUNT) ;;
    *) unset "$variable" ;;
  esac
done
export GIT_NO_REPLACE_OBJECTS=1 GIT_TERMINAL_PROMPT=0 LC_ALL=C

for path in ${excluded_paths[@]+"${excluded_paths[@]}"}; do
  [ "$path" != "." ] || fail "exclude-path must be below the repository root"
done
for path in "$@" ${excluded_paths[@]+"${excluded_paths[@]}"}; do
  [ "$path" != "." ] || continue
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
if "$local_commit"; then
  [[ $(GIT_NO_LAZY_FETCH=1 "${store[@]}" cat-file -t "$commit" 2> /dev/null) == commit ]] ||
    fail "the checkout does not hold change base $commit as a commit; fetch it before staging the snapshot"
elif ! "${store[@]}" cat-file -e "$commit^{commit}" 2> /dev/null; then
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

for path in ${excluded_paths[@]+"${excluded_paths[@]}"}; do
  entry=$("${store[@]}" --literal-pathspecs ls-tree --full-tree "$commit" -- "${path%/}") ||
    fail "could not list $path at $commit"
  [ -n "$entry" ] || continue
  read -r _ type _ <<< "$entry"
  case $type:$path in
    tree:*/ | blob:*[!/]) ;;
    tree:*) fail "--exclude-path $path names a directory at $commit; end it with /" ;;
    *) fail "--exclude-path $path names a $type at $commit, not a directory; end it without /" ;;
  esac
done

write_file() {
  local excluded
  for excluded in ${excluded_paths[@]+"${excluded_paths[@]}"}; do
    if [[ $excluded == */ ]]; then
      [[ $1 != "$excluded"* ]] || return 0
    else
      [ "$1" != "$excluded" ] || return 0
    fi
  done
  if [ "${#suffixes[@]}" -gt 0 ]; then
    local base=${1##*/} matched=false suffix
    for suffix in "${suffixes[@]}"; do
      if [[ $base == *"$suffix" ]]; then
        matched=true
        break
      fi
    done
    "$matched" || return 0
  fi
  if [ "$3" != blob ] || { [ "$2" != 100644 ] && [ "$2" != 100755 ] && { ! "$preserve_symlinks" || [ "$2" != 120000 ]; }; }; then
    fail "$commit holds $1 as a $3 of mode $2, not as a file"
  fi
  if "$preserve_symlinks"; then
    printf '%s %s\t%s\0' "$2" "$4" "$1"
    return
  elif "$list_blobs"; then
    printf '%s\t%s\0' "$4" "$1"
    return
  fi
  mkdir -p "$(dirname "$out/files/$1")"
  "${store[@]}" cat-file blob "$4" > "$out/files/$1" ||
    fail "could not read $1 ($4) at $commit"
}

for path in "$@"; do
  if [ "$path" = "." ]; then
    name=
  else
    name=${path%/}
    entry=$("${store[@]}" --literal-pathspecs ls-tree --full-tree "$commit" -- "$name") ||
      fail "could not list $name at $commit"
    if [ -z "$entry" ]; then
      if "$preserve_symlinks"; then
        fail "$commit does not hold selected path $path"
      fi
      continue
    fi
    read -r mode type oid _ <<< "$entry"
    if [ "$name" = "$path" ]; then
      write_file "$path" "$mode" "$type" "$oid"
      continue
    fi
    [ "$type" = tree ] || fail "$commit holds $name as a $type of mode $mode, not as a directory"
  fi
  if ! "$oids_only"; then
    empty=$("${store[@]}" hash-object -t tree /dev/null) || fail "could not name the empty tree"
    "${store[@]}" diff-tree -r --stat "$empty" "$commit:$name" -- ${suffixes[@]+"${suffixes[@]/#/*}"} > /dev/null ||
      fail "could not fetch the files below ${name:-.} at $commit"
  fi
  [ -n "$listing" ] || listing=$(mktemp)
  if [ "$path" = "." ]; then
    "${store[@]}" ls-tree -r -z --full-tree "$commit" > "$listing" ||
      fail "could not list the files of $commit"
  else
    "${store[@]}" --literal-pathspecs ls-tree -r -z --full-tree "$commit" -- "$path" > "$listing" ||
      fail "could not list the files below $name at $commit"
  fi
  while IFS= read -r -d '' line; do
    read -r mode type oid <<< "${line%%$'\t'*}"
    write_file "${line#*$'\t'}" "$mode" "$type" "$oid"
  done < "$listing"
done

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
      if [ "$type" != blob ] || { [ "$mode" != 100644 ] && [ "$mode" != 100755 ] && { ! "$preserve_symlinks" || [ "$mode" != 120000 ]; }; }; then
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
