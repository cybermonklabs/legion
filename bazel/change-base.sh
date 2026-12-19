#!/usr/bin/env bash
# change-base.sh [--tree [--scope=<path>]...] [--archive=<path>]... [--module=<path>]... <checkout>
# <commit> <out> [<path>...]: writes <out>/files/<path>, the bytes the commit holds at each path it
# holds as a file, for the repository of the change base (bazel/git_facts.bzl). A path that ends in /
# names a directory: it writes each file the commit holds below it, at any depth, so a test reads a
# set whose members the base alone decides. A path the commit does not hold writes nothing. A file's
# path the commit holds as a directory, a symbolic link or a submodule fails, as does a directory's
# path it holds as no directory or a symbolic link or a submodule below one, and a commit that
# neither the checkout nor its origin holds: a test must not compare with a base it did not read. So
# does a file named as Bazel names a package's file (BUILD, BUILD.bazel and the like): written
# below files/, it would make its directory a package of the repository, whose targets would then
# not see the files below it; name that directory with --archive instead.
#
# --tree also writes <out>/tree.z, the commit's whole listing (`git ls-tree -r -z --full-tree`), or
# with each --scope=<pathspec> (git's own pathspecs, magic among them) only its entries those match,
# from which a test's copy builds the base's tree. Each --archive=<path> writes the commit's files
# at that path into <out>/archive.tar, links and modes kept, for a test that builds the base or
# reads its files: one file, whose bytes
# are those files' alone (entries sorted, no time, no owner, and no commit id, which git archive of
# a commit would write), and which no package file inside it can split. A path the commit does not
# hold writes nothing into it. Each --module=<path> writes <out>/modules/<path>, the bytes the commit
# holds at that path, for the Go module files go_module_proxy reads (bazel/go/module_proxy.bzl).
#
# --go-module=<import path>=<directory> names a Go module of the repository, and each
# --go-root=<directory> a package of it: the archive then also holds each directory, at any depth
# below it, of every package of that module the roots import at the commit, transitively, tests
# included, and the roots' own. An import is any quoted string of a .go file of a package's
# directory that names a package of the module (git grep at the commit), so the set holds every
# package a build of the roots reads, and maybe more; a build of a revision then reads only the
# packages its own code names, and an archive of them changes only where they do.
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

usage="usage: change-base.sh [--tree [--scope=<path>]...] [--archive=<path>]... [--module=<path>]... [--go-module=<import path>=<dir> --go-root=<dir>...] <checkout> <commit> <out> [<path>...]"
tree=false
archives=() modules=() scopes=() go_roots=()
go_module=
while [ "$#" -gt 0 ]; do
  case $1 in
    --tree) tree=true ;;
    --scope=*) scopes+=("${1#--scope=}") ;;
    --archive=*) archives+=("${1#--archive=}") ;;
    --module=*) modules+=("${1#--module=}") ;;
    --go-module=*) go_module=${1#--go-module=} ;;
    --go-root=*) go_roots+=("${1#--go-root=}") ;;
    *) break ;;
  esac
  shift
done
if [ -n "$go_module" ] && { [[ $go_module != ?*=?* ]] || [ "${#go_roots[@]}" -eq 0 ]; }; then
  echo "change-base.sh: --go-module takes <import path>=<directory> and at least one --go-root; $usage" >&2
  exit 2
fi
if [ "${#go_roots[@]}" -gt 0 ] && [ -z "$go_module" ]; then
  echo "change-base.sh: --go-root takes the --go-module whose packages it reads; $usage" >&2
  exit 2
fi
if [ "${#go_roots[@]}" -gt 0 ]; then
  archives+=("${go_roots[@]}")
fi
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

for path in "$@" "${archives[@]}" "${modules[@]}" "${scopes[@]}" ${go_module:+"${go_module#*=}"}; do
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
staged=
trap '[ -z "$listing" ] || rm -f -- "$listing"; [ -z "$scratch" ] || rm -rf -- "$scratch"; [ -z "$staged" ] || rm -rf -- "$staged"' EXIT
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

# write_file <path> <mode> <type> <oid> [<root>]: writes the blob oid, which the commit holds at
# path, to <out>/<root>/<path> (root files), and fails on an entry that is no file. Below files/, a
# Bazel package's file fails too (the header says why).
write_file() {
  local root=${5:-files}
  if [ "$3" != blob ] || { [ "$2" != 100644 ] && [ "$2" != 100755 ]; }; then
    fail "$commit holds $1 as a $3 of mode $2, not as a file"
  fi
  if [ "$root" = files ]; then
    case ${1##*/} in
      BUILD | BUILD.bazel | REPO.bazel | MODULE.bazel | WORKSPACE | WORKSPACE.bazel)
        fail "$commit holds $1, which below files/ would make its directory a Bazel package and hide the files below it from the repository's targets: name that directory with archive (bazel/git_facts.bzl)"
        ;;
    esac
  fi
  mkdir -p "$(dirname "$out/$root/$1")"
  "${store[@]}" cat-file blob "$4" > "$out/$root/$1" ||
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
  if [ "${#scopes[@]}" -eq 0 ]; then
    "${store[@]}" ls-tree -r -z --full-tree "$commit" > "$out/tree.z" ||
      fail "could not list the files of $commit"
  else
    # The scopes are pathspecs, magic among them, which ls-tree does not take: the commit's tree in
    # an index of its own (trees only, no file's bytes), listed by ls-files, in ls-tree's form.
    scoped=$(mktemp -d)
    GIT_INDEX_FILE=$scoped/index "${store[@]}" read-tree "$commit" ||
      { rm -rf -- "$scoped"; fail "could not read the tree of $commit"; }
    GIT_INDEX_FILE=$scoped/index "${store[@]}" ls-files -s -z -- "${scopes[@]}" > "$scoped/listing" ||
      { rm -rf -- "$scoped"; fail "could not list ${scopes[*]} at $commit"; }
    while IFS= read -r -d '' line; do
      meta=${line%%$'\t'*}
      mode=${meta%% *} rest=${meta#* }
      type=blob
      [ "$mode" != 160000 ] || type=commit
      printf '%s %s %s\t%s\0' "$mode" "$type" "${rest%% *}" "${line#*$'\t'}"
    done < "$scoped/listing" > "$out/tree.z"
    rm -rf -- "$scoped"
  fi
  [ -s "$out/tree.z" ] || fail "$commit lists no file${scopes[*]:+ matching ${scopes[*]}}"
fi

if [ -n "$go_module" ]; then
  import_path=${go_module%%=*} module_dir=${go_module#*=}
  # An import spec of a package below the module's root, as gofmt lays a Go file's imports out:
  # a line of the quoted path alone, maybe after `import` and a name, maybe before a comment. The
  # root's own path is left out, since its directory holds no package and would take the module.
  quoted="\"${import_path//./\\.}(/[A-Za-z0-9_.~+-]+)+\""
  pattern="^[[:space:]]*(import[[:space:]]+)?([A-Za-z_.][A-Za-z0-9_]*[[:space:]]+)?${quoted}[[:space:]]*(//.*)?\$"
  declare -A seen=() root=()
  for dir in "${go_roots[@]%/}"; do root[$dir]=1; done
  queue=("${go_roots[@]%/}")
  while [ "${#queue[@]}" -gt 0 ]; do
    dir=${queue[0]}
    queue=("${queue[@]:1}")
    [ -z "${seen[$dir]:-}" ] || continue
    seen[$dir]=1
    # A root's tests build with it; another package's tests do not.
    files=(":(glob)$dir/*.go")
    [ -n "${root[$dir]:-}" ] || files+=(":(exclude,glob)$dir/*_test.go")
    status=0
    found=$("${store[@]}" grep -h -E "$pattern" "$commit" -- "${files[@]}") || status=$?
    [ "$status" -le 1 ] || fail "could not read the imports of $dir at $commit"
    while IFS= read -r line; do
      [ -n "$line" ] || continue
      line=${line#*\"} line=${line%%\"*}
      queue+=("$module_dir${line#"$import_path"}")
    done <<< "$found"
  done
  for dir in "${!seen[@]}"; do
    archives+=("$dir")
  done
  echo "change-base.sh: the archive holds the ${#seen[@]} package directories ${go_roots[*]} import in $import_path" >&2
fi

if [ "${#archives[@]}" -gt 0 ]; then
  held=()
  for path in "${archives[@]}"; do
    entry=$("${store[@]}" --literal-pathspecs ls-tree --full-tree "$commit" -- "${path%/}") ||
      fail "could not list ${path%/} at $commit"
    [ -z "$entry" ] || held+=("${path%/}")
  done
  mkdir -p "$out"
  staged=$(mktemp -d)
  if [ "${#held[@]}" -gt 0 ]; then
    # The tree, not the commit, so git archive writes no commit id; pipefail fails the read where
    # either side fails.
    "${store[@]}" --literal-pathspecs archive --format=tar "$commit^{tree}" -- "${held[@]}" | tar -x -C "$staged" ||
      fail "could not read the files of $commit at ${held[*]}"
  fi
  # GNU tar's options make the bytes the files' alone: the same files make the same archive.
  tar --create --file="$out/archive.tar" --directory="$staged" --sort=name --format=gnu \
    --mtime=@0 --owner=0 --group=0 --numeric-owner --mode=go-w . ||
    fail "could not write the archive of $commit at ${held[*]:-no path}"
  rm -rf -- "$staged" && staged=
fi

for path in "${modules[@]}"; do
  entry=$("${store[@]}" --literal-pathspecs ls-tree --full-tree "$commit" -- "$path") ||
    fail "could not list $path at $commit"
  [ -n "$entry" ] || continue
  read -r mode type oid _ <<< "$entry"
  write_file "$path" "$mode" "$type" "$oid" modules
done
