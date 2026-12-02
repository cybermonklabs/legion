#!/usr/bin/env bash
# Route a runner's IPv4 loopback port to a Postgres container's port 5432.
#
#   .github/scripts/postgres-service-loopback.sh <container id> <host port>
#
# Docker's userland proxy copies every byte of every connection in both directions.
# With that proxy off, Docker uses the kernel's network address translation (NAT).
# Use that path without publishing a port, so the URLs keep localhost: cmd/dispatch/main.go's
# loopbackDatabase check for DISPATCH_DEV_SIGNIN=1 and natslive's callout proof need a loopback host.
#
# On success, print one line giving the route and exit 0.
# On refusal, print one ::error:: line to stderr: exit 2 for incorrect usage and 1 otherwise.
set -euo pipefail

error() {
  printf '::error::postgres-service-loopback.sh: %s\n' "$1" >&2
  exit 1
}

if [[ $# -ne 2 || -z $1 || ! $2 =~ ^[0-9]+$ ]]; then
  printf '%s\n' '::error::usage: postgres-service-loopback.sh <container id> <numeric host port>' >&2
  exit 2
fi

command -v docker >/dev/null || error 'docker is not on PATH'
script_dir=${BASH_SOURCE[0]%/*}
if [[ $script_dir == "${BASH_SOURCE[0]}" ]]; then
  script_dir=.
fi
address=$("$script_dir/postgres-service-address.sh" "$1" 2>/dev/null) ||
  error "could not read one address from docker inspect for container $(printf '%q' "$1")"
address=${address#address=}
port=$2

for interface in all lo; do
  sudo sysctl -w "net.ipv4.conf.$interface.route_localnet=1" >/dev/null 2>&1 ||
    error "could not enable route_localnet for $interface with sudo sysctl"
done
sudo iptables -t nat -I OUTPUT -p tcp -d 127.0.0.1 --dport "$port" -j DNAT --to-destination "$address:5432" >/dev/null 2>&1 ||
  error "could not add the iptables OUTPUT rule for 127.0.0.1:$port -> $address:5432"
sudo iptables -t nat -I POSTROUTING -p tcp -s 127.0.0.1 -d "$address" --dport 5432 -j MASQUERADE >/dev/null 2>&1 ||
  error "could not add the iptables POSTROUTING rule for $address:5432"
printf "pg loopback: 127.0.0.1:%s -> %s:5432 through the kernel's NAT\n" "$port" "$address"
