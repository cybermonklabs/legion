#!/usr/bin/env bash
# packages/daemon/worker-image.sh: what //packages/daemon:worker_image runs before its build. The
# Dockerfile's go stage refuses to build without two build arguments, and two more name the plugin
# pair a release links. This script sets all four, as worker-image.yaml's build job gives them to
# its build step. Then it runs the command it is given: the target's `docker buildx build`, whose
# `--build-arg NAME` takes each value from this environment. The four variables:
#   LEGION_REVISION        the commit the build builds: the checkout's HEAD.
#   LEGION_CONTRACT_ORDER  that commit's daemon API contract entries in main's merge order: the
#                          stamp that `scripts/daemon-contract-order.sh --stamp <HEAD>` prints. That
#                          script reads main's first-parent line from refs/remotes/origin/main and
#                          the whole history of HEAD, and refuses a shallow clone, naming the fetch
#                          it needs. In a CI leg, the step "Fetch HEAD's and main's history,
#                          without their files" fetches HEAD's whole history right after the
#                          checkout, and `.github/scripts/ci-leg.sh validate` points origin/main at
#                          the change base, before any test runs. This script fetches nothing, so
#                          the checkout does not change while other tests run in it.
#   PI_LEGION_VERSION      the @sjawhar/pi-legion and @sjawhar/pi-envoy versions a release resolved
#   PI_ENVOY_VERSION       for this commit: each the value this environment holds, which a person
#                          sets only to reproduce a release's build, else the empty string. Empty is
#                          what worker-image.yaml's build gets outside a release (its two version
#                          inputs default to it), and with it the build keeps each plugin manifest's
#                          own version and links no plugin pair into `legion`.
# When this script cannot set a variable, it stops before the command, naming the variable and the
# reason.
#
# The build's one cache source is WORKER_IMAGE_CACHE_DIGEST: the digest of the registry cache that
# worker-image.yaml's build on main exported and saved under main's Actions cache scope, which a CI
# leg restores and hands to the target. The cache repository is ghcr.io/$GITHUB_REPOSITORY/
# worker-image-cache, the path that build writes from the same repository name. Where the digest is
# a sha256 digest and GITHUB_REPOSITORY is <owner>/<name>, this script appends
# `--cache-from type=registry,ref=<that repository>@<digest>` to the command, so the build reads that
# manifest and never a tag. Otherwise it appends nothing, and every step builds; it prints one line
# saying which.
#
# Usage: packages/daemon/worker-image.sh <command> [<argument>...]
# It runs from the root of its checkout, wherever it is started.
# Exit: the command's status; 1 when a variable cannot be set; 2 a usage error.
# packages/daemon/worker-image.test.sh tests it.
# LEGION_WORKER_TAR_CACHE, when set, names main's restored BuildKit cache for the tar compile.
set -euo pipefail

name=worker-image.sh
fail() {
  echo "$name: $*" >&2
  exit 1
}
if [ $# -eq 0 ]; then
  echo "usage: $name <command> [<argument>...]" >&2
  exit 2
fi
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

revision=$(git rev-parse --verify --quiet 'HEAD^{commit}') ||
  fail "LEGION_REVISION cannot be set: $PWD has no HEAD commit (git rev-parse HEAD)"

order=$(bash scripts/daemon-contract-order.sh --stamp "$revision") ||
  fail "LEGION_CONTRACT_ORDER cannot be set: scripts/daemon-contract-order.sh --stamp $revision failed (its reason above)"
[ -n "$order" ] ||
  fail "LEGION_CONTRACT_ORDER cannot be set: scripts/daemon-contract-order.sh --stamp $revision printed no stamp"

export LEGION_REVISION=$revision LEGION_CONTRACT_ORDER=$order
export PI_LEGION_VERSION=${PI_LEGION_VERSION-} PI_ENVOY_VERSION=${PI_ENVOY_VERSION-}
echo "$name: LEGION_REVISION=$LEGION_REVISION"
echo "$name: LEGION_CONTRACT_ORDER=$LEGION_CONTRACT_ORDER"
echo "$name: PI_LEGION_VERSION=$PI_LEGION_VERSION"
echo "$name: PI_ENVOY_VERSION=$PI_ENVOY_VERSION"

# why: .github/ci-notes/ci-job-worker-image.md#why-the-image-target-reads-only-a-digest-main-saved
repository=${GITHUB_REPOSITORY-}
digest=${WORKER_IMAGE_CACHE_DIGEST-}
cache=()
if [ -z "$digest" ]; then
  echo "$name: no registry cache: WORKER_IMAGE_CACHE_DIGEST is empty (a CI leg sets it from the digest main's worker-image.yaml build saved)"
elif [[ ! $digest =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "$name: no registry cache: WORKER_IMAGE_CACHE_DIGEST is '$digest', not sha256:<64 hex digits>"
elif [[ ! $repository =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]]; then
  echo "$name: no registry cache: GITHUB_REPOSITORY is '$repository', not <owner>/<name>"
else
  cache_repository=ghcr.io/$repository/worker-image-cache
  cache=(--cache-from "type=registry,ref=$cache_repository@$digest")
  echo "$name: registry cache $cache_repository@$digest, the digest WORKER_IMAGE_CACHE_DIGEST names"
fi
if [[ $1 == docker && ${2-} == buildx && ${3-} == build &&
  -n ${LEGION_WORKER_TAR_CACHE:-} && -f $LEGION_WORKER_TAR_CACHE/index.json ]]; then
  set -- "$1" "$2" "$3" --cache-from "type=local,src=$LEGION_WORKER_TAR_CACHE" "${@:4}"
fi
exec "$@" "${cache[@]}"
