#!/usr/bin/env bash
set -euo pipefail

# Evidence for the pull-request daemon rollback check (INFRA-10310). Do not merge.

prefix=${1:?tag prefix}
source=${2:?source checkout}
tag=${3:-}
plan=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/release-plan.sh
version=$("$plan" --previous-only "$prefix")
note='the newest published release'
if [[ -n $tag ]]; then
  newest=$version
  version=$(cd -- "$source" && "$plan" --previous-only "$prefix")
  if [[ $version == 0.0.0 ]]; then
    echo "::error::The source commit contains no published ${prefix}* release, so rollback_target can name none." >&2
    exit 1
  fi
  if [[ $tag != "$prefix$version" ]]; then
    echo "::error::rollback_target must be $prefix$version, the newest published release that the source commit contains." >&2
    exit 1
  fi
  [[ $version == "$newest" ]] || note="which rollback_target names. The newest published release is \`$prefix$newest\`"
fi
printf 'version=%s\n' "$version" >> "$GITHUB_OUTPUT"
printf "\nThe rollback check compares this image with \`%s\`, %s.\n" "$prefix$version" "$note" >> "$GITHUB_STEP_SUMMARY"
