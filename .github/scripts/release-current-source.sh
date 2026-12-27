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
if [[ ${2:-} == --worker ]]; then
  source=$(python3 -I "$(dirname -- "${BASH_SOURCE[0]}")/worker-inputs.py" --source "$main")
  [[ $source =~ ^[0-9a-f]{40}$ ]]
  if git merge-base --is-ancestor "$source" "$GITHUB_SHA"; then
    :
  elif [ "$?" -eq 1 ]; then
    printf 'A newer worker or package input at %s supersedes %s.\n' "$source" "$GITHUB_SHA" >&2
    printf 'current=false\n'
    exit 0
  else
    exit 1
  fi
fi

prefix=${1:?release tag prefix}
[[ $prefix =~ ^[a-z][a-z-]*-v$ ]]

number='(0|[1-9][0-9]*)'
version="^$prefix$number\\.$number\\.$number$"
tags=$(git for-each-ref --contains="$GITHUB_SHA" --merged="$main" \
  --format='%(refname:lstrip=2)' "refs/tags/$prefix*")
while IFS= read -r tag; do
  [[ $tag =~ $version ]] || continue
  source=$(git rev-parse --verify "refs/tags/$tag^{commit}")
  [ "$source" != "$GITHUB_SHA" ] || continue
  printf 'Release source %s has been superseded by %s at %s.\n' "$GITHUB_SHA" "$tag" "$source" >&2
  printf 'current=false\n'
  exit 0
done <<< "$tags"
printf 'current=true\n'
