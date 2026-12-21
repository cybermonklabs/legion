#!/usr/bin/env bash
# Only the test's loopback servers and the TEST-NET-1 drop route are reachable here.
set -euo pipefail

# shellcheck disable=SC2016 # The inner bash expands the test command after entering the namespace.
exec unshare --user --map-root-user --net -- bash -euc '
  ip link set lo up
  ip link add testnet1 type dummy
  ip -4 addr add 192.0.2.254/32 dev testnet1
  ip link set testnet1 up
  ip -4 route add 192.0.2.0/24 dev testnet1
  exec "$@"
' bash "$@"
