#!/bin/bash
set -euo pipefail

host="${1:?usage: sync-host.sh user@host}"
root="$(cd "$(dirname "$0")/../../../.." && pwd)"
ssh "$host" 'mkdir -p ~/legion/default/packages/envoy'
rsync -az --delete "$root/packages/envoy/deploy/" "$host:~/legion/default/packages/envoy/deploy/"
