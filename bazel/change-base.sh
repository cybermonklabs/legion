#!/usr/bin/env bash
# change-base.sh <checkout> <commit> <out> <path>...: writes <out>/files/<path>, the bytes the
# commit holds at each path it holds as a file, for the repository of the change base
# (bazel/change_base.bzl). A path the commit does not hold writes nothing. A path it holds as a
# directory, a symbolic link or a submodule fails, and so does a commit that neither the checkout
# nor its origin holds: a test must not compare with a base it did not read.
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
  if [[ -z $path || $path == /* || $path == */ || /$path/ == */../* || /$path/ == */./* || /$path/ == *//* ]]; then
    echo "change-base.sh: $path is not a file's path below the repository's root" >&2
    exit 2
  fi
done
[[ $commit =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] ||
  fail "$commit is not a full commit id"
git -C "$checkout" rev-parse --git-dir > /dev/null ||
  fail "$checkout is not a git checkout, and the change base is read from its objects"

store=(git -C "$checkout")
scratch=
trap '[ -z "$scratch" ] || rm -rf -- "$scratch"' EXIT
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

for path in "$@"; do
  entry=$("${store[@]}" --literal-pathspecs ls-tree --full-tree "$commit" -- "$path") ||
    fail "could not list $path at $commit"
  [ -n "$entry" ] || continue
  read -r mode type oid _ <<< "$entry"
  if [ "$type" != blob ] || { [ "$mode" != 100644 ] && [ "$mode" != 100755 ]; }; then
    fail "$commit holds $path as a $type of mode $mode, not as a file"
  fi
  mkdir -p "$(dirname "$out/files/$path")"
  "${store[@]}" cat-file blob "$oid" > "$out/files/$path" ||
    fail "could not read $path ($oid) at $commit"
done
