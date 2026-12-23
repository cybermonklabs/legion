#!/usr/bin/env bash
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
