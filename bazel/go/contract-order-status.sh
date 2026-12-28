#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
order=$(bash scripts/daemon-contract-order.sh --stamp HEAD)
commit=$(git rev-parse --verify 'HEAD^{commit}')
printf 'STABLE_DAEMON_CONTRACT_ORDER %s\n' "$order"
printf 'STABLE_LEGION_COMMIT %s\n' "$commit"
printf '%s\n' 'BUILD_HOST ci' 'BUILD_USER ci'
