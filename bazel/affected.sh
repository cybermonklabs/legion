#!/usr/bin/env bash
# The test targets a change reaches, from <base> to <head>, as Bazel's graph answers it:
# bazel-diff v81.1.0 hashes every target of each commit, from its attributes, its source files and
# its dependencies' hashes, and names each target whose hash differs; `bazel query` keeps the
# tests among them (`kind(".*_test", ...)`) that are not tagged manual. It prints those tests, one
# label a line, sorted. A manual test runs only inside another target: the `<name>_inner` and
# `<name>_run` of a go_test with services (bazel/go/defs.bzl) run in their service_test `<name>`,
# which a change to either reaches too, so a job runs the service_test and never the two alone.
#
# It is the one command that asks the question: ci.yaml's first job runs it, and so can a
# developer, from the root of their checkout with <head> checked out. No
# result is kept between runs: both commits are hashed in this run, into a directory of this run
# that is removed when it ends, and no hash file of another run is read.
#
# With the tree clean, <base> is checked out in place and hashed, as bazel-diff's README does it,
# and <head> is checked back out with --force, which drops what Bazel rewrote at the base: the
# tree held nothing else, since it was clean. (bazel-diff's `bazel mod` commands evaluate module
# extensions no build evaluates, and write each one MODULE.bazel.lock lacks into it.) With
# uncommitted edits, <base> is hashed in a worktree of its own, whose Bazel output base is
# expunged after. <head> is hashed as the tree stands, so a developer's uncommitted edits are
# part of the answer. <head> must be the commit checked out: a run against another one would
# answer for a tree it never read.
#
# Both generations run with --partialGraph, so the head's derives its hashes from the base's
# file, with no Bazel command at all, where the two trees differ only in the content of regular
# source files that load no graph, and is a full generation otherwise. A derived file is byte for
# byte the file a full generation writes for the same tree. A change to a go.mod, a go.sum or
# go.work.sum forces a full generation too (--partialGraphRebuildPattern): Gazelle's go_deps
# extension reads them through labels it builds itself, which bazel-diff does not see, so a
# derivation would keep the Go module repositories the change moves.
#
# Its raw answer (every target of this repository whose hash changed, tests and other rules, and
# each source file whose content changed, with nothing filtered) is kept in
# $BAZEL_AFFECTED_DIR/bazel-diff.txt where that variable names a directory; ci.yaml's first job
# uploads that directory as the artifact bazel-affected.
#
# A base commit with no MODULE.bazel has no graph to compare with, so this script refuses it
# (exit 3); the first job does not ask in that case. Any failure of the tool or of the
# query exits non-zero with the tool's own message on stderr, and prints nothing on stdout.
#
# Usage: bazel/affected.sh <base> <head> [bazel-diff generate-hashes flag...]
#   The flags after the two commits go to both of bazel-diff's generate-hashes commands, so a
#   caller can add --bazelStartupOptions=... or --bazelCommandOptions=... (the pod's bounds, for
#   one).
# BAZEL names the Bazel command (default: bazel); BAZEL_DIFF the tool (default: the bazel-diff on
# PATH, which .github/actions/setup-bazel installs from its rows in .github/ci-tools.yaml). With
# neither, the script fetches the release the bazel-diff row of .github/ci-tools.yaml pins for
# this machine, through .github/scripts/ci-tools.sh and held to that row's digest, into
# ${XDG_CACHE_HOME:-$HOME/.cache}/legion/, and holds a copy it finds there to the same digest.
set -euo pipefail
shopt -s inherit_errexit

if [ "$#" -lt 2 ]; then
  echo "usage: bazel/affected.sh <base> <head> [bazel-diff generate-hashes flag...]" >&2
  exit 2
fi
base_rev=$1
head_rev=$2
shift 2
flags=("$@")

bazel=${BAZEL:-bazel}
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

root=$(git rev-parse --show-toplevel)
cd "$root"

base=$(git rev-parse --verify --quiet "$base_rev^{commit}") || {
  echo "bazel/affected.sh: $base_rev names no commit of this repository; fetch it first" >&2
  exit 2
}
head=$(git rev-parse --verify --quiet "$head_rev^{commit}") || {
  echo "bazel/affected.sh: $head_rev names no commit of this repository" >&2
  exit 2
}
checked_out=$(git rev-parse HEAD)
if [ "$head" != "$checked_out" ]; then
  echo "bazel/affected.sh: $head_rev is $head, and the checkout is at $checked_out; check $head_rev out first, since the tool hashes the tree as it stands" >&2
  exit 2
fi
if ! git cat-file -e "$base:MODULE.bazel" 2>/dev/null; then
  echo "bazel/affected.sh: $base holds no MODULE.bazel, so it has no Bazel graph to compare $head with" >&2
  exit 3
fi

if [ -n "${BAZEL_DIFF:-}" ]; then
  read -r -a tool <<<"$BAZEL_DIFF"
elif command -v bazel-diff >/dev/null 2>&1; then
  tool=(bazel-diff)
else
  # shellcheck source=.github/scripts/ci-tools.sh
  . "$script_dir/../.github/scripts/ci-tools.sh"
  case "$(uname -s)/$(uname -m)" in
    Linux/x86_64) row="bazel-diff" ;;
    Linux/aarch64 | Linux/arm64) row="bazel-diff-aarch64" ;;
    *)
      echo "bazel/affected.sh: .github/ci-tools.yaml holds no bazel-diff row for $(uname -s)/$(uname -m); put one on PATH or name it in BAZEL_DIFF" >&2
      exit 2
      ;;
  esac
  version=$(ci_tools_field "$row" version)
  binary="${XDG_CACHE_HOME:-$HOME/.cache}/legion/$row-$version/bazel-diff"
  if ! { [ -x "$binary" ] && ci_tools_verify "$row" "$binary" "the bazel-diff bazel/affected.sh keeps" >&2; }; then
    mkdir -p "$(dirname "$binary")"
    ci_tools_fetch "$row" "$binary" >&2
    chmod +x "$binary"
  fi
  tool=("$binary")
fi

work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/affected.XXXXXX")
# While <base> is checked out in place, `back` holds the checkout that puts <head> back; while a
# worktree of <base> exists, `worktree` names it. The exit trap undoes either, so a failure or an
# interrupt leaves the checkout at <head> and no worktree behind.
back=()
worktree=""
drop_worktree() {
  # Its output base goes with it: each run's worktree is a new path, and Bazel would keep an
  # output base for every path it ever ran in.
  (cd "$worktree" && "$bazel" clean --expunge) >&2 || true
  git worktree remove --force "$worktree" >&2 || true
  worktree=""
}
finish() {
  if [ "${#back[@]}" -gt 0 ]; then
    git checkout --quiet --force "${back[@]}" >&2 ||
      echo "bazel/affected.sh: $head could not be checked back out; run git checkout --force ${back[*]}" >&2
  fi
  if [ -n "$worktree" ]; then
    drop_worktree
  fi
  rm -rf "$work"
}
trap finish EXIT
# A signal ends the script through `exit`, so the trap above runs for it too.
trap 'exit 130' INT
trap 'exit 143' TERM

# generate <workspace> <hash file> [flag...]: bazel-diff's hashes of the tree at <workspace>. Its
# log goes to stderr, so stdout holds the answer alone.
generate() {
  local workspace=$1 out=$2
  shift 2
  "${tool[@]}" generate-hashes --workspacePath "$workspace" --bazelPath "$bazel" --partialGraph \
    "$@" "${flags[@]}" "$out" >&2
}

if [ -z "$(git status --porcelain)" ]; then
  if branch=$(git symbolic-ref --quiet --short HEAD); then
    back=("$branch")
  else
    back=(--detach "$head")
  fi
  git checkout --quiet --detach "$base" >&2
  where=$root
else
  worktree="$work/base"
  git worktree add --quiet --detach "$worktree" "$base" >&2
  where=$worktree
fi
if ! generate "$where" "$work/base.json"; then
  echo "bazel/affected.sh: bazel-diff could not hash $base (its log is above)" >&2
  exit 1
fi
if [ "${#back[@]}" -gt 0 ]; then
  git checkout --quiet --force "${back[@]}" >&2
  back=()
else
  drop_worktree
fi

if ! generate "$root" "$work/head.json" --baseHashes "$work/base.json" \
  --partialGraphRebuildPattern go.mod \
  --partialGraphRebuildPattern go.sum \
  --partialGraphRebuildPattern go.work.sum; then
  echo "bazel/affected.sh: bazel-diff could not hash $head (its log is above)" >&2
  exit 1
fi
raw="$work/bazel-diff.txt"
if ! "${tool[@]}" get-impacted-targets --startingHashes "$work/base.json" --finalHashes "$work/head.json" \
  --output "$raw" >&2; then
  echo "bazel/affected.sh: bazel-diff could not compare the hashes of $base and $head (its log is above)" >&2
  exit 1
fi
if [ -n "${BAZEL_AFFECTED_DIR:-}" ]; then
  mkdir -p "$BAZEL_AFFECTED_DIR"
  cp -- "$raw" "$BAZEL_AFFECTED_DIR/bazel-diff.txt"
fi

# Each label quoted, since a source file's name may hold a character the query language does not
# read bare (%, +, =).
labels="$work/labels.txt"
awk 'NF { q = index($0, "\"") ? "\047" : "\""; print q $0 q }' "$raw" >"$labels"
if [ ! -s "$labels" ]; then
  exit 0
fi
# `attr(tags, ...)` reads the list as Bazel prints it, `[a, b]`, so the pattern takes manual as a
# whole tag (Bazel's query docs give this form). $reached is the query's own variable (let), not
# the shell's.
{
  printf 'let reached = set(\n'
  cat "$labels"
  # shellcheck disable=SC2016
  printf '%s\n' ') in kind(".*_test", $reached) except attr(tags, "[\[ ]manual[,\]]", $reached)'
} >"$work/query.txt"
"$bazel" query --output=label --query_file="$work/query.txt" >"$work/tests.txt"
LC_ALL=C sort -u "$work/tests.txt"
