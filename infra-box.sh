#!/bin/bash
# vet-all.sh <commit file> <name>: go vet in every tag set, and every compile error of a package that fails
K=$(cat "$1"); N=$2; export LEGION_REMOTE_TEST_OWN_ACCOUNT=1; cd /legion/scratch/tmp/old-ways
"$LEGION_REMOTE_TEST" --ref "$K" --cpus 16 --cpu-request 8 --mem 48Gi --work-disk 96Gi --out "/legion/scratch/tmp/$N.full" --sh '
cd packages/envoy/infra; go mod download >/dev/null 2>&1; go vet ./... 2>&1 | grep -E "^vet: |\.go:[0-9]+" | head -40; go test ./gcp/... ./provider/... ./aws/... 2>&1 | tail -120; echo "INFRA exit ${PIPESTATUS[0]}"' > "/legion/scratch/tmp/$N.log" 2>&1
echo "done $?" >> "/legion/scratch/tmp/$N.log"
