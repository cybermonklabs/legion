#!/usr/bin/env bash
# git-range.sh <checkout> <base> <out> <mode> <file> -- <archive path>...: writes <out>, what
# dispatch-readme-guard judges of the change from the commit <base> to the checkout's working
# tree, for the git_facts repository that asks for a range (bazel/git_facts.bzl), so the guard runs
# in the sandbox on these facts and reads no checkout.
#
# <out>/state is `unchanged` where <file> at <base> is the working tree's (both absent counts as
# unchanged): the guard then judges nothing, and nothing else is written. Otherwise it is `changed`,
# and <out>/steps holds the changes to judge, each six fields ended by a NUL: the entry's commit and
# subject (both empty for the one change of a run that does not split); the label of the revision
# below the change and of its own; whether the change edits <file> (1 or 0); and whether <file> is
# all it changes (1 or 0). A label is `base`, `head` (the working tree) or `entry-<n>`, the n-th
# entry. Where <mode> is merged-range (a run that checks a merged range, which ci-leg.sh marks with
# REGISTRY_MODE), the changes are the first-parent entries of <base>..HEAD, oldest first, each
# against the one below it, and the last of them holds the working tree's edits too; where there is
# no entry, or for any other mode, the one change is the working tree against <base>, which edits
# <file> and is not taken as changing only it. For each revision but `head` that a change which
# edits <file> and changes more compares, <out>/trees/<label>/ holds its files at the archive
# paths, as `git archive` lays them out, for the guard to build the server there.
#
# The commits are the checkout's: the base and the entries are HEAD's history, which CI's history
# step leaves in the checkout; one it lacks fails, naming that step. The entry commits and subjects
# are in the facts only where a merged range's changes are judged, since a refusal names the entry
# by them.
#
# Exit codes: 0 done, 1 a read that failed (its reason on stderr), 2 a usage error.
set -euo pipefail

usage="usage: git-range.sh <checkout> <base> <out> <mode> <file> -- <archive path>..."
if [ "$#" -lt 6 ] || [ "$6" != -- ]; then
  echo "$usage" >&2
  exit 2
fi
checkout=$1 base=$2 out=$3 mode=$4 file=$5
shift 6
archives=("$@")

fail() {
  echo "git-range.sh: $*" >&2
  exit 1
}

unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
export GIT_TERMINAL_PROMPT=0 LC_ALL=C

[[ $base =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || fail "$base is not a full commit id"
git=(git -C "$checkout")
"${git[@]}" rev-parse --git-dir > /dev/null || fail "$checkout is not a git checkout"
GIT_NO_LAZY_FETCH=1 "${git[@]}" cat-file -e "$base^{commit}" 2> /dev/null ||
  fail "the checkout holds no commit $base: CI's step that runs .github/scripts/fetch-main-history.sh leaves HEAD's history, which holds the base, in it"

# differs <from> [<to>]: whether <file> differs between the two revisions, or between <from> and
# the working tree where <to> is omitted.
differs() {
  local status=0
  "${git[@]}" diff --quiet "$@" -- "$file" || status=$?
  case $status in
    0) return 1 ;;
    1) return 0 ;;
  esac
  fail "git diff $* -- $file exited $status"
}

rm -rf -- "$out"
mkdir -p "$out"
if ! differs "$base"; then
  printf 'unchanged\n' > "$out/state"
  exit 0
fi

revision() { # revision <label>: the commit the label names, or nothing for head
  case $1 in
    base) printf '%s' "$base" ;;
    head) ;;
    entry-*) printf '%s' "${entries[${1#entry-} - 1]}" ;;
  esac
}

entries=()
if [ "$mode" = merged-range ]; then
  listing=$("${git[@]}" rev-list --first-parent --reverse "$base..HEAD") ||
    fail "could not list the entries of $base..HEAD"
  [ -z "$listing" ] || mapfile -t entries <<< "$listing"
fi

steps=$out/steps
: > "$steps"
needed=()
if [ "${#entries[@]}" -eq 0 ]; then
  printf '%s\0' "" "" base head 1 0 >> "$steps"
  needed+=(base)
else
  before=base
  for index in "${!entries[@]}"; do
    entry=${entries[$index]}
    after=entry-$((index + 1))
    [ "$index" -lt $((${#entries[@]} - 1)) ] || after="head"
    to=()
    [ "$after" = head ] || to=("$entry")
    edits=0 only=0
    if differs "$(revision "$before")" "${to[@]}"; then
      edits=1
      names=$("${git[@]}" diff --name-only "$(revision "$before")" "${to[@]}" --) ||
        fail "could not list the files entry $entry changes"
      if [ "$names" = "$file" ]; then
        only=1
      else
        needed+=("$before")
        [ "$after" = head ] || needed+=("$after")
      fi
    fi
    subject=$("${git[@]}" log -1 --format=%s "$entry") || fail "could not read the subject of $entry"
    printf '%s\0%s\0%s\0%s\0%s\0%s\0' "$entry" "$subject" "$before" "$after" "$edits" "$only" >> "$steps"
    before=$after
  done
fi

for label in $(printf '%s\n' "${needed[@]}" | sort -u); do
  commit=$(revision "$label")
  held=()
  for path in "${archives[@]}"; do
    listed=$("${git[@]}" --literal-pathspecs ls-tree --full-tree "$commit" -- "${path%/}") ||
      fail "could not list ${path%/} at $commit"
    [ -z "$listed" ] || held+=("${path%/}")
  done
  mkdir -p "$out/trees/$label"
  [ "${#held[@]}" -gt 0 ] || continue
  # pipefail fails the write where either side fails.
  "${git[@]}" --literal-pathspecs archive --format=tar "$commit" -- "${held[@]}" | tar -x -C "$out/trees/$label" ||
    fail "could not write the files of $commit ($label) at ${held[*]}"
done
printf 'changed\n' > "$out/state"
