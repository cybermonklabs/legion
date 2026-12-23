#!/usr/bin/env bash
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
if [[ $1 == docker && ${2-} == buildx && ${3-} == build &&
  -n ${LEGION_WORKER_TAR_CACHE:-} && -f $LEGION_WORKER_TAR_CACHE/index.json ]]; then
  set -- "$1" "$2" "$3" --cache-from "type=local,src=$LEGION_WORKER_TAR_CACHE" "${@:4}"
fi
exec "$@"
