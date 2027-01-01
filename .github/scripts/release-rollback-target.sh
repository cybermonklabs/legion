#!/usr/bin/env bash
set -euo pipefail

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
else
  contained=$(cd -- "$source" && "$plan" --previous-only "$prefix")
  # release-plan.sh walks the tags newest first, in sort -V order, and stops at the first published release that the
  # source contains. A source that contains $prefix$version stops there or before, so this refuses only a source that
  # lacks $prefix$version. When the workflow checkout contains no published release, version is 0.0.0: every source
  # passes, and the rollback check passes with no release to compare with. When it contains one, this refuses every
  # source that lacks $prefix$version if each published release is on main and newer than those before it, as the
  # release jobs make them (release.yaml runs them only on main). A published release off main can let such a source
  # pass; the rollback check then stops at its ancestry test.
  if [[ $contained != "$version" ]] && printf '%s\n' "$contained" "$version" | sort -CV; then
    if [[ $contained == 0.0.0 ]]; then
      echo "::error::The source commit contains no published ${prefix}* release, so the rollback check has no release to compare with. Merge main into its branch." >&2
    else
      echo "::error::The source commit does not contain $prefix$version, the newest published release. Set rollback_target to $prefix$contained, the newest published release it contains, or merge main into its branch." >&2
    fi
    exit 1
  fi
fi
printf 'version=%s\n' "$version" >> "$GITHUB_OUTPUT"
printf "\nThe rollback check compares this image with \`%s\`, %s.\n" "$prefix$version" "$note" >> "$GITHUB_STEP_SUMMARY"
