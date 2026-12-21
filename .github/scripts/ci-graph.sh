#!/usr/bin/env bash
# ci-graph.sh [--pattern P] <out> | --empty <out> | --env <graph>: the build graph of the repository
# of the working directory, for the tests that read it (bazel/staged_graph.bzl).
#
# <out> gets a tree record, one JSON line {"type":"TREE","tree":"<HEAD^{tree}>","pattern":"<P>"},
# then the RULE lines of the repository's one shared graph query, bazel/bazel_patterns.py's
# RuleGraph, over P (default //...), sorted by rule name. The record names the tree and not the
# commit, so a staging commit, a merge group's commit and main of one tree make the same bytes.
# Bazel prints streamed_jsonproto in no fixed order. RuleGraph keeps only RULE lines, so
# its readers skip the record. The query asks for no target's dependencies, so Bazel fetches only
# the rule repositories that BUILD files load. A failed query leaves <out> as it was.
#
# --empty <out> writes only the current tree's record with pattern none, without asking Bazel.
#
# --env <graph> prints the inputs of a test that reads the graph as NAME=value lines, the form
# $GITHUB_ENV takes: CI_SIZE_GRAPH, the graph's path; CI_SIZE_TREE_DIGEST, the SHA-256 of what
# `git ls-files -s` prints, each file's mode and blob, since Bazel keys no file's mode;
# CI_SIZE_INPUT_DIGEST, the SHA-256 of the graph's bytes, or of the marker `missing` when there is
# no such file, so a missing graph keys another result.
#
# It reads the repository of its working directory, never its own checkout's, and imports
# bazel_patterns from its own checkout, so one copy serves an older commit or a scratch
# repository. Every inherited GIT_* variable is cleared first: a GIT_DIR outranks the working
# directory. BAZEL names the Bazel command (default: bazel). Exit 2 on a usage error.
set -euo pipefail

usage() { echo "usage: ci-graph.sh [--pattern P] <out> | --empty <out> | --env <graph>" >&2; exit 2; }

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)

case "${1:-}" in
  --env)
    [ $# -eq 2 ] && [ -n "$2" ] || usage
    graph=$2
    tree_digest=$(git ls-files -s | sha256sum | cut -d' ' -f1)
    if [ -f "$graph" ]; then
      input_digest=$(sha256sum < "$graph" | cut -d' ' -f1)
    else
      input_digest=$(printf missing | sha256sum | cut -d' ' -f1)
    fi
    printf 'CI_SIZE_GRAPH=%s\nCI_SIZE_TREE_DIGEST=%s\nCI_SIZE_INPUT_DIGEST=%s\n' "$graph" "$tree_digest" "$input_digest"
    ;;
  --empty)
    [ $# -eq 2 ] && [ -n "$2" ] || usage
    tree=$(git rev-parse 'HEAD^{tree}')
    printf '{"type":"TREE","tree":"%s","pattern":"none"}\n' "$tree" > "$2"
    ;;
  *)
    pattern=//...
    if [ "${1:-}" = --pattern ]; then
      [ $# -ge 2 ] && [ -n "$2" ] || usage
      pattern=$2
      shift 2
    fi
    [ $# -eq 1 ] && [ -n "$1" ] && [ "${1#-}" = "$1" ] || usage
    out=$1
    tree=$(git rev-parse 'HEAD^{tree}')
    patterns=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../bazel" && pwd)
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    python3 -c 'import sys; sys.path.insert(0, sys.argv[1]); import bazel_patterns; bazel_patterns.RuleGraph.load(sys.argv[2], sys.argv[3])' \
      "$patterns" "$scratch/answer.jsonl" "$pattern"
    {
      printf '{"type":"TREE","tree":"%s","pattern":"%s"}\n' "$tree" "$pattern"
      { grep '^{"type":"RULE"' "$scratch/answer.jsonl" || true; } |
        awk '{ match($0, /"name":"[^"]*"/); print substr($0, RSTART + 8, RLENGTH - 9) "\t" $0 }' |
        LC_ALL=C sort -t "$(printf '\t')" -k1,1 -s | cut -f2-
    } > "$scratch/graph.jsonl"
    mv -T -- "$scratch/graph.jsonl" "$out"
    ;;
esac
