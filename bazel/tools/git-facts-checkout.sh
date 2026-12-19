#!/usr/bin/env bash
# git-facts-checkout.sh <tree>: makes <tree>, the copy of a test's declared files that with-tools.sh
# made (the git_facts tool of bazel/tools/defs.bzl), a git repository whose index, HEAD and change
# base are the checkout's, read from the facts of bazel/git_facts.bzl rather than from any .git, so
# a check that asks git about the checkout runs in the sandbox and Bazel reuses its result until a
# fact or a declared file changes. It prints the variables the test runs with, one NAME=VALUE a
# line, which with-tools.sh exports.
#
# The index is the one LEGION_GIT_INDEX names, the runfiles path of a git_facts repository's
# index.z (bazel/git-index.sh): each path the checkout's index holds, or each of those below the
# repository's scope, with its mode, and the bytes of each file as the test declares them, so where
# the working tree holds what the index does, as CI's clean checkout does, git answers as it would
# in the checkout. A tracked file the test does not declare fails here, naming it, rather than
# reading as deleted. A tracked link is made the link it is (the copy holds what it points to), and
# a submodule names its commit. The test's own executable, which Bazel writes beside its package's
# files, is taken out of the copy, since the checkout holds no such file.
#
# HEAD is a commit of that index's tree. With LEGION_GIT_BASE_TREE, the runfiles path of a
# repository's :base whose facts hold the base's listing (tree.z), the change base is a commit of
# the base's tree, HEAD's parent: its files' bytes are not in the repository, since a diff of the
# base and HEAD needs no file's bytes, but those of each repository LEGION_GIT_BASE_FILES names (a
# space-separated list of the runfiles paths of their :base) are, from its files/ and its
# archive.tar, each held to the object the listing names for its path. A runfile is a link to the
# repository's file, which is read through the link. A read of any other file of the base fails, as
# a read of an object the facts do not hold. Both commits are made with a fixed author, committer
# and date, so their ids are functions of the facts alone; the base commit's id is not the
# checkout's base's, whose id the facts do not hold (bazel/git_facts.bzl says why).
#
# It prints LEGION_GIT_BASE_STATE, the base's state (base, none or unset), and under base
# LEGION_GIT_BASE, the base commit, and LEGION_GIT_BASE_TREE_ID, its tree. Facts that disagree
# (two states, a file whose bytes are not the object the listing names) fail.
#
# Exit codes: 0 done, 2 the facts or the declared files cannot make the repository.
set -euo pipefail

tree=${1:?usage: git-facts-checkout.sh <tree>}
fail() {
  echo "git-facts-checkout.sh: $*" >&2
  exit 2
}
runfile() {
  [ -e "$TEST_SRCDIR/$1" ] || fail "no runfile $1"
  printf '%s/%s' "$TEST_SRCDIR" "$1"
}

unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 LC_ALL=C \
  GIT_AUTHOR_NAME=git-facts GIT_AUTHOR_EMAIL=git-facts@example.invalid GIT_COMMITTER_NAME=git-facts \
  GIT_COMMITTER_EMAIL=git-facts@example.invalid GIT_AUTHOR_DATE='2000-01-01T00:00:00Z' \
  GIT_COMMITTER_DATE='2000-01-01T00:00:00Z'

index=$(runfile "${LEGION_GIT_INDEX:?git_facts_test names the index facts in LEGION_GIT_INDEX}")
[ -s "$index" ] || fail "the index facts $LEGION_GIT_INDEX are empty"
cd "$tree"
git init -q -b main . || fail "could not make $tree a git repository"
work=$(git rev-parse --absolute-git-dir)/git-facts
mkdir -p "$work"

# The index's entries: a file's path goes to git hash-object, which writes each file's bytes as an
# object and prints its id, in order; a link's and a submodule's entry is whole already.
files=() modes=()
records=0
: > "$work/entries"
while IFS= read -r -d '' mode && IFS= read -r -d '' path && IFS= read -r -d '' extra; do
  records=$((records + 1))
  if [[ -z $path || $path == /* || /$path/ == */../* || /$path/ == */./* ]]; then
    fail "the index facts hold the path '$path', which is no path below the repository's root"
  fi
  case $mode in
    100644 | 100755)
      [ -z "$extra" ] || fail "the index facts hold the file $path with a third field, which only a link or a submodule has"
      [[ $path != *$'\n'* ]] || fail "the index tracks a path holding a newline, which git hash-object --stdin-paths cannot name: $path"
      [ -f "$path" ] && [ ! -L "$path" ] || fail "the index tracks $path, which the test's declared files do not hold as a file: declare it (//:tree holds every package's all_files)"
      files+=("$path") modes+=("$mode")
      ;;
    120000)
      [ -n "$extra" ] || fail "the index facts hold the link $path with no text it points to"
      rm -rf -- "$path"
      mkdir -p -- "$(dirname -- "$path")"
      ln -s -- "$extra" "$path"
      oid=$(printf '%s' "$extra" | git hash-object -w --stdin) || fail "could not write the link $path"
      printf '%s %s\t%s\0' "$mode" "$oid" "$path" >> "$work/entries"
      ;;
    160000)
      [[ $extra =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || fail "the index facts hold the submodule $path naming '$extra', which is no commit id"
      rm -rf -- "$path"
      mkdir -p -- "$path"
      printf '%s %s\t%s\0' "$mode" "$extra" "$path" >> "$work/entries"
      ;;
    *) fail "the index facts hold $path with mode $mode" ;;
  esac
done < "$index"
# A record cut short ends the loop above as the file's end does, so the fields are counted too.
fields=$(tr -cd '\0' < "$index" | wc -c)
[ "$fields" -eq $((records * 3)) ] ||
  fail "the index facts hold $fields fields, which are not $records records of three ended by a NUL"
[ "${#files[@]}" -gt 0 ] || fail "the index facts hold no file"
mapfile -t oids < <(printf '%s\n' "${files[@]}" | git hash-object -w --no-filters --stdin-paths) ||
  fail "could not write the declared files as objects"
[ "${#oids[@]}" -eq "${#files[@]}" ] || fail "git hash-object wrote ${#oids[@]} objects for ${#files[@]} files"
for i in "${!files[@]}"; do
  printf '%s %s\t%s\0' "${modes[$i]}" "${oids[$i]}" "${files[$i]}"
done >> "$work/entries"
git update-index -z --index-info < "$work/entries" || fail "could not write the index"
head_tree=$(git write-tree) || fail "could not write the index's tree"

# The test's own executable is no file of the checkout.
if [ -n "${TEST_BINARY:-}" ] && [ -z "$(git ls-files -- ":(literal)$TEST_BINARY")" ]; then
  rm -f -- "$TEST_BINARY"
fi

parent=()
if [ -n "${LEGION_GIT_BASE_TREE:-}" ]; then
  state_file=$(runfile "$LEGION_GIT_BASE_TREE")
  read -r state < "$state_file" || fail "no state in $LEGION_GIT_BASE_TREE"
  case $state in base | none | unset) ;; *) fail "$LEGION_GIT_BASE_TREE holds the state '$state'" ;; esac
  for facts in ${LEGION_GIT_BASE_FILES:-}; do
    read -r other < "$(runfile "$facts")" || fail "no state in $facts"
    [ "$other" = "$state" ] || fail "$facts holds the state '$other' and $LEGION_GIT_BASE_TREE '$state': both read one run's base"
  done
  echo "LEGION_GIT_BASE_STATE=$state"
  if [ "$state" = base ]; then
    listing=$(dirname -- "$state_file")/tree.z
    [ -s "$listing" ] || fail "$LEGION_GIT_BASE_TREE's state is base and it holds no listing (tree.z)"
    GIT_INDEX_FILE=$work/base-index git update-index -z --index-info < "$listing" ||
      fail "could not read the base's listing"
    base_tree=$(GIT_INDEX_FILE=$work/base-index git write-tree --missing-ok) || fail "could not write the base's tree"
    # hold <facts> <root> <path> <file>: writes the base's object of path from file, a runfile or an
    # entry of an archive, after holding it to the object the listing names. A link that came out of
    # an archive is the base's link: its object is its text.
    hold() {
      local want got
      want=$(git rev-parse --verify --quiet "$base_tree:$3") || fail "$1 holds $3, which the base's listing does not"
      if [ "$2" = archive ] && [ -L "$4" ]; then
        got=$(readlink -- "$4" | tr -d '\n' | git hash-object -w --stdin) || fail "could not write the base's link $3"
      else
        got=$(git hash-object -w --no-filters --stdin < "$4") || fail "could not write the base's $3"
      fi
      [ "$got" = "$want" ] || fail "$1 holds $3 as object $got, and the base's listing names $want"
      held=$((held + 1))
    }
    held=0
    for facts in ${LEGION_GIT_BASE_FILES:-}; do
      dir=$(dirname -- "$(runfile "$facts")")
      if [ -d "$dir/files" ]; then
        while IFS= read -r -d '' file; do
          hold "$facts" files "${file#"$dir/files"/}" "$file"
        done < <(find "$dir/files" \( -type f -o -type l \) -print0)
      fi
      if [ -e "$dir/archive.tar" ]; then
        unpacked=$(mktemp -d "$work/archive.XXXXXX")
        tar -x -f "$dir/archive.tar" -C "$unpacked" || fail "could not read $facts's archive.tar"
        while IFS= read -r -d '' file; do
          hold "$facts" archive "${file#"$unpacked"/}" "$file"
        done < <(find "$unpacked" \( -type f -o -type l \) -print0)
      fi
    done
    [ -z "${LEGION_GIT_BASE_FILES:-}" ] || echo "git-facts-checkout.sh: the base holds $held files of the facts $LEGION_GIT_BASE_FILES" >&2
    base=$(git commit-tree "$base_tree" -m 'The change base, as the facts hold it') || fail "could not commit the base's tree"
    git update-ref refs/legion/base "$base"
    parent=(-p "$base")
    echo "LEGION_GIT_BASE=$base"
    echo "LEGION_GIT_BASE_TREE_ID=$base_tree"
  fi
fi
head=$(git commit-tree "${parent[@]}" "$head_tree" -m "The checkout's index, as the facts hold it") ||
  fail "could not commit the index's tree"
git update-ref refs/heads/main "$head"
