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
# In CI, WORKER_IMAGE_CACHE_ENV names a file with the Actions cache endpoint and token, in that
# order, one value per line. Only the Buildx subprocess receives the values in its environment.
# When this script cannot set a variable, it stops before the command, naming the variable and the
# reason.
#
# Usage: packages/daemon/worker-image.sh <command> [<argument>...]
# It runs from the root of its checkout, wherever it is started.
# Exit: the command's status; 1 when a variable cannot be set; 2 a usage error.
# packages/daemon/worker-image.test.sh tests it.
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
if [ -n "${WORKER_IMAGE_CACHE_ENV:-}" ]; then
  {
    IFS= read -r ACTIONS_RESULTS_URL && [ -n "$ACTIONS_RESULTS_URL" ] ||
      fail "WORKER_IMAGE_CACHE_ENV is missing ACTIONS_RESULTS_URL"
    IFS= read -r ACTIONS_RUNTIME_TOKEN && [ -n "$ACTIONS_RUNTIME_TOKEN" ] ||
      fail "WORKER_IMAGE_CACHE_ENV is missing ACTIONS_RUNTIME_TOKEN"
  } < "$WORKER_IMAGE_CACHE_ENV"
  export ACTIONS_RESULTS_URL ACTIONS_RUNTIME_TOKEN
  [[ ${1:-} == docker && ${2:-} == buildx && ${3:-} == build ]] ||
    fail "the worker image cache requires docker buildx build"
  set -- "$1" "$2" "$3" --cache-from type=gha,scope=worker-image-max,version=2 "${@:4}"
fi
exec "$@"
