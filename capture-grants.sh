#!/usr/bin/env bash
set -euo pipefail
rev=0fb5a4e54f900ac50764bae4c96562f185fb394c
git fetch --quiet --no-tags origin "$rev"
work=$(mktemp -d)
git archive "$rev" | tar -x -C "$work"
cp scripts/e2e/lib/live-rig-grants.go "$work/packages/envoy/infra/"
cd "$work/packages/envoy/infra"
GOWORK=off go run -mod=mod ./live-rig-grants.go legion-rig | python3 -c 'import json, sys; a=json.load(sys.stdin); a["revision"]=sys.argv[1]; print(json.dumps(a,indent=2))' "$rev"
