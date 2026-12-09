#!/usr/bin/env bash
# gazelle-changed-packages.sh [--list]: holds a pull request's changed Go packages to the
# BUILD.bazel files Gazelle writes for them.
#
# The packages are the directories of the .go files that
# `git diff --no-renames --name-only HEAD^1 HEAD` lists (added, deleted and edited, and both
# sides of a move), each one that still exists in the checkout and whose changed files are outside
# the gazelle:exclude paths and globs of the root BUILD.bazel. HEAD is the merge ref GitHub builds a
# pull request's run on, and HEAD^1 its base branch's commit. Fewer than two parents is refused.
#
#   --list  prints each covered package, one directory per line, and nothing where none changed.
#           Lint's step "List the Go packages this pull request changes" reads it, so a pull
#           request that changes no covered Go file sets up no Bazel.
#   (none)  where no covered Go package changed, says so and exits 0 without running Bazel.
#           Otherwise it runs `bazel run --config=ci //:gazelle`, whose own failure fails the check, in write
#           mode on the checkout, then fails when `git status` lists the BUILD.bazel of any of
#           those packages: a BUILD.bazel Gazelle changed, or one it wrote where the pull request
#           has none. It prints the change, each new file whole, and the command that fixes it.
#           Gazelle writes the whole tree, so a stale BUILD.bazel of a package the pull request
#           does not touch is left as it is and fails nothing here.
#
# The checkout is one commit deep, which grafts HEAD's parents away, so the parents are read off
# `git cat-file commit HEAD`'s header lines, as
# `.github/scripts/check-daemon-api-contract.sh#merge_ref_parent` reads them. The diff reads
# trees alone, so the first parent needs no blob: lint's step "Fetch the base commits the daemon
# API contract check, ShellCheck and the quality report read" fetches it without them.
#
# BAZEL names the Bazel command (default: bazel). Git only: no gh call and no network read but
# Bazel's own.
#
# Run from the repository's root: .github/scripts/gazelle-changed-packages.sh
# CI runs it in ci.yaml's lint job, on a pull request alone, after the job's pool has finished
# reading the checkout (.github/ci-notes/ci-job-lint.md#the-gazelle-check-of-a-pull-requests-go-packages).
# Its tests are in gazelle-changed-packages.test.sh, which ci.yaml's test job runs.
set -euo pipefail
shopt -s inherit_errexit

script=.github/scripts/gazelle-changed-packages.sh
# shellcheck disable=SC2016 # the backticks quote the command in the message; nothing runs them
fix='run `bazel run //:gazelle` from the repository root and commit the BUILD.bazel files it writes'

case "${1:-}" in
  --list) mode=list ;;
  "") mode=check ;;
  *)
    echo "::error file=$script::usage: $script [--list], not '$*'" >&2
    exit 2
    ;;
esac

cd "$(git rev-parse --show-toplevel)"
if ! commit=$(git cat-file commit HEAD); then
  echo "::error file=$script::git cat-file commit HEAD failed, so HEAD's parents are unknown" >&2
  exit 1
fi
parents=()
while IFS= read -r line && [[ -n $line ]]; do
  if [[ $line == 'parent '* ]]; then parents+=("${line#parent }"); fi
done <<< "$commit"
if ((${#parents[@]} < 2)); then
  echo "::error file=$script::HEAD names ${#parents[@]} parent(s), so it is not the merge ref GitHub builds a pull request's run on, and the pull request's own change has no base to be read from" >&2
  exit 1
fi
base=${parents[0]}

# Gazelle matches each exclusion against files and directories relative to the root, and never
# descends into an excluded directory. Git's glob magic gives ** the same zero-or-more-directory
# meaning; the descendant form also leaves out everything beneath a matching directory.
excludes=()
while read -r comment directive path rest; do
  if [[ $comment == '#' && $directive == gazelle:exclude && -z $rest ]]; then
    path=${path%/}
    excludes+=(":(exclude,glob)$path" ":(exclude,glob)$path/**")
  fi
done < BUILD.bazel
if ! changed=$(git diff --no-renames --name-only -z "$base" HEAD -- '*.go' "${excludes[@]}" | tr '\0' '\n'); then
  echo "::error file=$script::git diff of $base and HEAD failed, so the Go files this pull request changes are unknown" >&2
  exit 1
fi

# Each changed file's directory, `.` for one at the root, once, in a stable order.
declare -A seen=()
while IFS= read -r file; do
  [[ -n $file ]] || continue
  dir=.
  if [[ $file == */* ]]; then dir=${file%/*}; fi
  if [[ -d $dir ]]; then seen[$dir]=1; fi
done <<< "$changed"
packages=()
if ((${#seen[@]} > 0)); then mapfile -t packages < <(printf '%s\n' "${!seen[@]}" | LC_ALL=C sort); fi

if [ "$mode" = list ]; then
  if ((${#packages[@]} > 0)); then printf '%s\n' "${packages[@]}"; fi
  exit 0
fi
if ((${#packages[@]} == 0)); then
  echo "No covered Go package changed against $base, so Gazelle has nothing to check"
  exit 0
fi

echo "Gazelle checks the BUILD.bazel of ${#packages[@]} Go package(s) this pull request changes:"
printf '  %s\n' "${packages[@]}"
if ! "${BAZEL:-bazel}" run --config=ci //:gazelle; then
  echo "::error file=$script::bazel run --config=ci //:gazelle failed, so whether the BUILD.bazel files of these packages are Gazelle's is unknown" >&2
  exit 1
fi

build_files=()
for dir in "${packages[@]}"; do build_files+=("$dir/BUILD.bazel"); done
stale=$(git status --porcelain --untracked-files=all -- "${build_files[@]}")
if [ -z "$stale" ]; then
  echo "Each changed Go package's BUILD.bazel is the one Gazelle writes"
  exit 0
fi
echo "Gazelle changed or wrote these BUILD.bazel files of the packages this pull request changes:"
printf '%s\n' "$stale"
git diff --no-ext-diff --no-color -- "${build_files[@]}"
while IFS= read -r -d '' new; do
  echo "--- $new, a file Gazelle wrote where the pull request has none:"
  cat -- "$new"
done < <(git ls-files -z --others --exclude-standard -- "${build_files[@]}")
echo "::error file=$script::these Go packages' BUILD.bazel files are not the ones Gazelle writes: $fix" >&2
exit 1
