#!/usr/bin/env bash
# The test targets a change reaches, from <base> to <head>, as Bazel's graph answers it
# (dispatch://INFRA-6699's plan, D3): target-determinator v0.34.1 compares the configured
# targets of the two commits, and `bazel query` keeps the tests among the targets it names
# (`kind(".*_test", ...)`). It prints those tests, one label a line, sorted.
#
# It is the one command that asks the question: ci.yaml's first job runs it, and so do a
# developer and a pre-push hook, from the root of their checkout with <head> checked out. No
# result is kept between runs: target-determinator's cache and the worktree it may make live in
# a directory of this run, removed when it ends.
#
# target-determinator checks <base> out in place when the tree is clean, and in a worktree of its
# own when it is not, then checks <head> back out; it hashes the tree as it stands for <head>,
# so a developer's uncommitted edits are part of the answer. <head> must be the commit checked
# out: a run against another one would answer for a tree it never read.
#
# Its raw answer (F1 of the plan: every target it names, tests and others, with nothing
# filtered) is kept in $BAZEL_AFFECTED_DIR/target-determinator.txt where that variable names a
# directory; ci.yaml's first job uploads that directory as the artifact bazel-affected.
#
# A base commit with no MODULE.bazel has no graph to compare with, so this script refuses it
# (exit 3); the first job does not ask in that case (D13). Any failure of the tool or of the
# query exits non-zero with the tool's own message on stderr, and prints nothing on stdout.
#
# Usage: bazel/affected.sh <base> <head> [target-determinator flag...]
#   The flags after the two commits go to target-determinator before the base, so a caller can
#   add -bazel-opts=... or -bazel-startup-opts=... (the pod's bounds, for one).
# BAZEL names the Bazel command (default: bazel); TARGET_DETERMINATOR the tool (default: the
# target-determinator on PATH, which .github/actions/setup-bazel installs from its rows in
# .github/ci-tools.yaml). With neither, the script fetches the release the
# target-determinator row of .github/ci-tools.yaml pins for this machine, through
# .github/scripts/ci-tools.sh and held to that row's digest, into
# ${XDG_CACHE_HOME:-$HOME/.cache}/legion/, and holds a copy it finds there to the same digest.
# `go run` of the tool's module is no way in: v0.34.1's module leaves out the code Bazel
# generates from its analysis protos, so it does not compile outside Bazel.
set -euo pipefail
shopt -s inherit_errexit

if [ "$#" -lt 2 ]; then
  echo "usage: bazel/affected.sh <base> <head> [target-determinator flag...]" >&2
  exit 2
fi
base_rev=$1
head_rev=$2
shift 2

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

if [ -n "${TARGET_DETERMINATOR:-}" ]; then
  read -r -a tool <<<"$TARGET_DETERMINATOR"
elif command -v target-determinator >/dev/null 2>&1; then
  tool=(target-determinator)
else
  # shellcheck source=.github/scripts/ci-tools.sh
  . "$script_dir/../.github/scripts/ci-tools.sh"
  case "$(uname -s)/$(uname -m)" in
    Linux/x86_64) row=target-determinator ;;
    Linux/aarch64 | Linux/arm64) row=target-determinator-aarch64 ;;
    *)
      echo "bazel/affected.sh: .github/ci-tools.yaml holds no target-determinator row for $(uname -s)/$(uname -m); put one on PATH or name it in TARGET_DETERMINATOR" >&2
      exit 2
      ;;
  esac
  version=$(ci_tools_field "$row" version)
  binary="${XDG_CACHE_HOME:-$HOME/.cache}/legion/$row-$version/target-determinator"
  if ! { [ -x "$binary" ] && ci_tools_verify "$row" "$binary" "the target-determinator bazel/affected.sh keeps" >&2; }; then
    mkdir -p "$(dirname "$binary")"
    ci_tools_fetch "$row" "$binary" >&2
    chmod +x "$binary"
  fi
  tool=("$binary")
fi

work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/affected.XXXXXX")
trap 'rm -rf "$work"' EXIT
raw="$work/target-determinator.txt"

# -before-query-error-behavior=fatal: a base whose graph cannot be queried is a failure of the
# question, which the first job reports as one (D11), never an answer that names everything.
if ! "${tool[@]}" \
  -bazel "$bazel" \
  -cache-dir "$work/cache" \
  -delete-cached-worktree \
  -nocache_results \
  -before-query-error-behavior fatal \
  "$@" \
  "$base" >"$raw"; then
  echo "bazel/affected.sh: target-determinator failed between $base and $head (its log is above)" >&2
  exit 1
fi
if [ -n "${BAZEL_AFFECTED_DIR:-}" ]; then
  mkdir -p "$BAZEL_AFFECTED_DIR"
  cp -- "$raw" "$BAZEL_AFFECTED_DIR/target-determinator.txt"
fi

# Each line of the answer is a label, and with -verbose a list of changes after it.
labels="$work/labels.txt"
cut -d' ' -f1 "$raw" | sed '/^$/d' >"$labels"
if [ ! -s "$labels" ]; then
  exit 0
fi
{
  printf 'kind(".*_test", set(\n'
  cat "$labels"
  printf '))\n'
} >"$work/query.txt"
"$bazel" query --output=label --query_file="$work/query.txt" >"$work/tests.txt"
LC_ALL=C sort -u "$work/tests.txt"
