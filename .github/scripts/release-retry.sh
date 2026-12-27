#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 1 || ! $1 =~ ^[1-9][0-9]*$ ]]; then
  echo 'Usage: bash .github/scripts/release-retry.sh RUN_ID' >&2
  exit 2
fi
run=$(gh api "repos/{owner}/{repo}/actions/runs/$1")
main=$(gh api 'repos/{owner}/{repo}/commits/main' --jq .sha)
if [[ ! $main =~ ^[a-f0-9]{40}$ ]] ||
   ! jq -e --arg main "$main" '
     .path == ".github/workflows/release.yaml" and .event == "push" and
     .head_branch == "main" and .head_sha == $main and
     .status == "completed" and .conclusion == "failure"
   ' <<< "$run" >/dev/null ||
   ! git cat-file -e "$main:.github/scripts/release-retry.sh"; then
  echo 'Refusing the retry. Fetch main and select its failed push release with the retry guard.' >&2
  exit 1
fi
gh run rerun "$1" --failed
