#!/bin/sh
# release-revision-check.sh <LEGION_RELEASE_BUILD's value>: the check that no worker image stamped
# as CI stamps it ships. Every CI build links the image's legion with the 40 zeros
# packages/daemon/image/status/status-ci.sh gives STABLE_IMAGE_REVISION, and only the release links
# the real commit (status-release.sh), so a release build, whose probes run with
# LEGION_RELEASE_BUILD=true (worker-image.yaml's --test_env), fails here on a CI-stamped image.
# packages/daemon/image/probes/60-final.sh runs it first, with the value the probe runner passes
# through, and //packages/daemon/image:release_marker_refusal_test holds that it fires through that
# path.
#
# It reads the commit the first line of `legion version` reports, `legion <version> commit <commit>`,
# and fails, whatever its argument is, where that is no 40-hex commit id: legion prints no commit
# for an empty revision, and rules_go leaves an x_def's {STABLE_IMAGE_REVISION} in place in a build
# without --stamp. With `true`, it fails on the 40 zeros, its last line the one
# :release_marker_refusal_test expects.
#
# Exit: 0 where the commit passes, 1 where it is refused, 2 on a call with other than one argument.
set -eu

[ "$#" = 1 ] || {
  echo "usage: release-revision-check.sh <LEGION_RELEASE_BUILD's value>" >&2
  exit 2
}

status=0
version=$(legion version) || status=$?
if [ "$status" != 0 ]; then
  echo "release-revision-check: legion version exited $status" >&2
  exit 1
fi
first=$(printf '%s\n' "$version" | sed -n 1p)
commit=$(printf '%s\n' "$first" | sed -n 's/^legion [^ ]* commit //p')
stamp="the image's legion links its commit only in a build with --stamp --workspace_status_command=packages/daemon/image/status/status-ci.sh, as a CI leg that holds an image test gives (.github/scripts/ci-leg.sh), or the release's status-release.sh"
if [ -z "$commit" ]; then
  echo "release-revision-check: legion version reports no commit: $first; $stamp" >&2
  exit 1
fi
if ! printf '%s\n' "$commit" | grep -Eqx '[0-9a-f]{40}'; then
  echo "release-revision-check: legion version reports the commit $commit, which is no commit id: $first; $stamp" >&2
  exit 1
fi
if [ "$1" = true ] && [ "$commit" = 0000000000000000000000000000000000000000 ]; then
  echo "release-revision-check: legion version printed: $first" >&2
  echo "release-revision-check: a release build carries the CI build's fixed revision" >&2
  exit 1
fi
echo "release-revision-check: legion version reports the commit $commit"
