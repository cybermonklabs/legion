#!/usr/bin/env bash
set -euo pipefail

if [ "$GITHUB_EVENT_NAME" = workflow_dispatch ]; then
  printf 'current=true\n'
  exit 0
fi

[ "$GITHUB_EVENT_NAME" = push ] && [ "$GITHUB_REF" = refs/heads/main ] || exit 1
[[ $GITHUB_SHA =~ ^[0-9a-f]{40}$ ]]
git fetch --quiet --tags origin refs/heads/main
main=$(git rev-parse --verify 'FETCH_HEAD^{commit}')
git merge-base --is-ancestor "$GITHUB_SHA" "$main"

number='(0|[1-9][0-9]*)'
version="^(legion|pi-envoy|pi-legion|claude-envoy|legion-envoy|envoy-infra)-v$number\\.$number\\.$number$"
tags=$(git for-each-ref --contains="$GITHUB_SHA" --merged="$main" \
  --format='%(refname:lstrip=2)' refs/tags)
while IFS= read -r tag; do
  [[ $tag =~ $version ]] || continue
  source=$(git rev-parse --verify "refs/tags/$tag^{commit}")
  if [ "$source" != "$GITHUB_SHA" ]; then
    printf 'Release source %s has been superseded by %s at %s.\n' "$GITHUB_SHA" "$tag" "$source" >&2
    printf 'current=false\n'
    exit 0
  fi
done <<< "$tags"
printf 'current=true\n'
