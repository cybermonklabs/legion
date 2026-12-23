#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
order=$(bash scripts/daemon-contract-order.sh --stamp HEAD)
printf 'STABLE_DAEMON_CONTRACT_ORDER %s\n' "$order"
printf '%s\n' 'BUILD_HOST ci' 'BUILD_USER ci'
