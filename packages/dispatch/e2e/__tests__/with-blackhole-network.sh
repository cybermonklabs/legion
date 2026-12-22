#!/usr/bin/env bash
# Keep loopback for the test servers. The dummy interface drops TEST-NET-1.
set -euo pipefail

# shellcheck disable=SC2016 # The inner bash expands the test command after entering the namespace.
exec unshare --user --map-root-user --net -- bash -euc '
  ip link set lo up
  ip link add testnet1 type dummy
  # Use a source in TEST-NET-2 so no TEST-NET-1 address becomes local.
  ip -4 addr add 198.51.100.1/32 dev testnet1
  ip link set testnet1 up
  ip -4 route add 192.0.2.0/24 dev testnet1
  exec "$@"
' bash "$@"
