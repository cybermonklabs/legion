#!/usr/bin/env bash
# Usage: acceptance-rig.sh <checkout> <server binary> <work dir> <postgres server URL, no database>
# Starts the server as single-node-acceptance.sh does, with start_scratch_dispatch of
# scripts/e2e/lib/rig-services.sh, on a database dispatch it makes on that server, prints
# dispatch_base=<its URL>, and stops it when its standard input closes. No NATS and no Envoy
# listener run here, so the server starts with DISPATCH_NATS_DISABLED=1.
set -euo pipefail

root=$1 binary=$2 work=$3 pg_url=$4
evidence=$work/evidence
mkdir -p "$evidence/logs"
timeout_hook=''

fail() {
  echo "acceptance-rig: $*" >&2
  exit 1
}
note() { echo "acceptance-rig: $*" >&2; }

# shellcheck source-path=SCRIPTDIR/../../../../../.. source=scripts/e2e/lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR/../../../../../.. source=scripts/e2e/lib/rig-services.sh
. "$root/scripts/e2e/lib/rig-services.sh"
# shellcheck source-path=SCRIPTDIR/../../../../../.. source=scripts/e2e/lib/dispatch-identity.sh
. "$root/scripts/e2e/lib/dispatch-identity.sh"
# shellcheck source-path=SCRIPTDIR/../../../../../.. source=scripts/e2e/lib/dispatch-broker.sh
. "$root/scripts/e2e/lib/dispatch-broker.sh"
app_key_unsets=()

admin() { psql -X -q -v ON_ERROR_STOP=1 "$pg_url/postgres?sslmode=disable" "$@"; }
dispatch_pid=''
database=''
stop() {
  stop_pid "$dispatch_pid"
  [ -z "$database" ] || admin -c 'drop database if exists dispatch with (force)'
}
trap stop EXIT

admin -c 'create database dispatch strategy file_copy' -c 'alter database dispatch set jit = off'
database=dispatch
(umask 077 && for name in dispatch-token envoy-token; do
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/$name"
done)
nats_host=127.0.0.1
port_nats=4222
listener_host=127.0.0.1
port_listener=9020
rig_path=$PATH
start_scratch_dispatch "$binary" DISPATCH_NATS_DISABLED=1
echo "dispatch_base=$dispatch_base"
read -r _ || true
