#!/usr/bin/env bash
set -euo pipefail

prefix=${1:?tag prefix}
source=${2:?source checkout}
tag=${3:-}
version=$("$(dirname -- "${BASH_SOURCE[0]}")/release-plan.sh" --previous-only "$prefix")
note='the newest published release'
if [[ -n $tag ]]; then
  newest=$version
  version=${tag#"$prefix"}
  number='(0|[1-9][0-9]*)'
  if [[ $tag != "$prefix"* || ! $version =~ ^$number\.$number\.$number$ ]]; then
    echo "::error::rollback_target must be a release tag such as ${prefix}1.2.3." >&2
    exit 1
  fi
  if ! commit=$(git -C "$source" rev-parse --quiet --verify "refs/tags/$tag^{commit}"); then
    echo "::error::rollback_target names $tag, and no such tag exists." >&2
    exit 1
  fi
  if ! git -C "$source" merge-base --is-ancestor "$commit" HEAD; then
    echo "::error::rollback_target names $tag, which the source commit does not contain." >&2
    exit 1
  fi
  [[ $version == "$newest" ]] || note="which rollback_target names. The newest published release is \`$prefix$newest\`"
fi
printf 'version=%s\n' "$version" >> "$GITHUB_OUTPUT"
printf "\nThe rollback check qualifies this image for publication against \`%s\`, %s.\n" "$prefix$version" "$note" >> "$GITHUB_STEP_SUMMARY"
