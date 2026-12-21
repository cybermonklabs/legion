#!/usr/bin/env bash
# change-base.sh [--list <directory>/]... [--exclude-prefix-suffix <suffix>] <checkout> <commit> <out> <path>...: writes
# <out>/files/<path>, the bytes the commit holds at each path it holds as a file, for the
# repository of the change base (bazel/change_base.bzl). A path that ends in / names a directory: it
# writes each file the commit holds below it, at any depth, so a test reads a set whose members the
# base alone decides. A path ending in * selects matching filenames directly in its directory
# (api/contract_*), without copying other files such as the package's BUILD.bazel.
# --exclude-prefix-suffix omits files ending in that literal suffix from prefix selections only.
# A path the commit does not hold writes nothing. A file's path the commit holds as a directory,
# a symbolic link or a submodule fails, as does a directory's path it holds as no directory or
# a selected symbolic link or submodule below one, and a commit that neither the checkout nor
# its origin holds: a test must not compare with a base it did not read.
#
# With --list, it also writes <out>/listing: for each file the commit holds below each listed
# directory, `<mode> <blob id>\t<path>`, each NUL-terminated, sorted, and no byte of the files. A
# blob id is the hash of a file's bytes, so a test that compares the listing with its own files'
# ids learns which files differ without reading the base's bytes. A listed directory the commit
# does not hold lists nothing; one it holds as no directory, or with a symbolic link or a submodule
# below it, fails, as a directory's path does.
#
# It reads the checkout's own objects, every file's bytes through one `git cat-file --batch`. Where
# the checkout lacks the commit (a clone one commit deep), it fetches the commit alone from the
# checkout's origin, one commit deep and without the files' bytes, into a scratch repository of its
# own; git fetches the bytes of each path as it reads them. The scratch borrows none of the
# checkout's objects: a fetch would take a shallow clone's commits as whole histories and leave out
# the older commit it asked for. The scratch goes when the script ends, so no ref, shallow list or
# object of the checkout's is written.
#
# It needs GNU head, whose -c reads no byte past the count from a pipe, as CI's runners and the
# Linux dev boxes have.
#
# Exit codes: 0 done, 1 a read that failed (its reason on stderr), 2 a usage error.
set -euo pipefail

usage='usage: change-base.sh [--list <directory>/]... [--exclude-prefix-suffix <suffix>] <checkout> <commit> <out> <path>...'
listed=()
excluded_suffix=
while [ "$#" -gt 0 ]; do
  case "$1" in
    --list)
      [ "$#" -ge 2 ] || { echo "$usage" >&2; exit 2; }
      [[ $2 == */ ]] || { echo "change-base.sh: --list $2 is no directory's path, which ends in /" >&2; exit 2; }
      listed+=("$2")
      shift 2
      ;;
    --exclude-prefix-suffix)
      if [ "$#" -lt 2 ] || [[ -z $2 || $2 == */* ]]; then
        echo "change-base.sh: --exclude-prefix-suffix needs a nonempty filename suffix" >&2
        exit 2
      fi
      excluded_suffix=$2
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

fail() {
  echo "change-base.sh: $*" >&2
  exit 1
}

# A variable that points git at another store, work tree or index would read another repository.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
# A fetch that needs a credential fails by name rather than waiting on a prompt no one answers.
export GIT_TERMINAL_PROMPT=0 LC_ALL=C

for path in "$@" ${listed[@]+"${listed[@]}"}; do
  name=${path%/}
  if [[ -z $name || $name == /* || $name == */ || /$name/ == */../* || /$name/ == */./* || /$name/ == *//* ]]; then
    echo "change-base.sh: $path is not a file's or a directory's path below the repository's root" >&2
    exit 2
  fi
  if [[ $path == *\** ]]; then
    prefix=${path%\*}
    if [[ $path != *\* || $prefix != */* || $prefix == */ || $prefix == *\** ]]; then
      echo "change-base.sh: $path is not a file prefix such as api/contract_*" >&2
      exit 2
    fi
  fi
done
[[ $commit =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] ||
  fail "$commit is not a full commit id"
git -C "$checkout" rev-parse --git-dir > /dev/null ||
  fail "$checkout is not a git checkout, and the change base is read from its objects"

store=(git -C "$checkout")
scratch=
work=$(mktemp -d)
trap 'rm -rf -- "$work"; [ -z "$scratch" ] || rm -rf -- "$scratch"' EXIT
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

# collect <path> <into>: appends to the file <into>, NUL-terminated, `<mode> <type> <oid>\t<path>`
# for the file the commit holds at a file's path, or for each file it holds below a directory's
# path, and nothing where it holds no such path. It fails on an entry that is no file, and on a
# directory's path held as no directory.
collect() {
  local path=$1 into=$2 name=${1%/} entry mode type oid line prefix=
  if [[ $path == *\* ]]; then
    prefix=${path%?}
    name=${prefix%/*}
  fi
  entry=$("${store[@]}" --literal-pathspecs ls-tree --full-tree "$commit" -- "$name") ||
    fail "could not list $name at $commit"
  [ -n "$entry" ] || return 0
  read -r mode type oid _ <<< "$entry"
  if [ -n "$prefix" ]; then
    [ "$type" = tree ] || fail "$commit holds $name as a $type of mode $mode, not as a directory"
    "${store[@]}" ls-tree -z "$oid" > "$work/entries" ||
      fail "could not list the files below $name at $commit"
    : > "$work/scan"
    while IFS= read -r -d '' line; do
      entry=$name/${line#*$'\t'}
      if [[ $entry == "$prefix"* && ${line%% *} != 040000 &&
        ( -z $excluded_suffix || $entry != *"$excluded_suffix" ) ]]; then
        printf '%s\t%s\0' "${line%%$'\t'*}" "$entry" >> "$work/scan"
      fi
    done < "$work/entries"
  elif [ "$name" = "$path" ]; then
    printf '%s %s %s\t%s\0' "$mode" "$type" "$oid" "$path" > "$work/scan"
  else
    [ "$type" = tree ] || fail "$commit holds $name as a $type of mode $mode, not as a directory"
    "${store[@]}" --literal-pathspecs ls-tree -r -z --full-tree "$commit" -- "$path" > "$work/scan" ||
      fail "could not list the files below $name at $commit"
  fi
  while IFS= read -r -d '' line; do
    read -r mode type oid <<< "${line%%$'\t'*}"
    if [ "$type" != blob ] || { [ "$mode" != 100644 ] && [ "$mode" != 100755 ]; }; then
      fail "$commit holds ${line#*$'\t'} as a $type of mode $mode, not as a file"
    fi
  done < "$work/scan"
  cat "$work/scan" >> "$into"
}

# The listing: each listed file's mode, blob id and path, sorted by path, with no byte read.
if [ "${#listed[@]}" -gt 0 ]; then
  : > "$work/listed"
  for path in "${listed[@]}"; do
    collect "$path" "$work/listed"
  done
  : > "$work/listing"
  while IFS= read -r -d '' line; do
    read -r mode _ oid <<< "${line%%$'\t'*}"
    printf '%s %s\t%s\0' "$mode" "$oid" "${line#*$'\t'}" >> "$work/listing"
  done < <(sort -z -t $'\t' -k 2 "$work/listed")
  mkdir -p "$out"
  mv "$work/listing" "$out/listing"
fi

# The bytes of each file, read through one `git cat-file --batch`, whose answer for each object
# is a line `<oid> blob <size>`, the object's bytes and a newline, or `<oid> missing`.
: > "$work/files"
for path in "$@"; do
  collect "$path" "$work/files"
done
oids=() paths=()
while IFS= read -r -d '' line; do
  read -r _ _ oid <<< "${line%%$'\t'*}"
  oids+=("$oid")
  paths+=("${line#*$'\t'}")
done < "$work/files"
if [ "${#oids[@]}" -gt 0 ]; then
  printf '%s\n' "${oids[@]}" > "$work/requests"
  exec {batch}< <("${store[@]}" cat-file --batch < "$work/requests")
  reader=$!
  for i in "${!oids[@]}"; do
    path=${paths[$i]} header=
    IFS= read -r header <&"$batch" || true
    read -r got type size <<< "$header"
    [ "$got" = "${oids[$i]}" ] && [ "$type" = blob ] ||
      fail "could not read $path (${oids[$i]}) at $commit: git answered '$header'"
    mkdir -p "$(dirname "$out/files/$path")"
    head -c "$size" <&"$batch" > "$out/files/$path"
    [ "$(wc -c < "$out/files/$path")" -eq "$size" ] ||
      fail "could not read $path (${oids[$i]}) at $commit: git sent fewer than its $size bytes"
    head -c 1 <&"$batch" > /dev/null
  done
  exec {batch}<&-
  wait "$reader" || fail "git cat-file --batch at $commit exited $?"
fi
