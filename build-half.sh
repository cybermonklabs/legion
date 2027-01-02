#!/bin/bash
# build-half.sh <commit file> <name>: go build of Dispatch, its commands and the loadtest without tests, every compile error
K=$(cat "$1"); N=$2; export LEGION_REMOTE_TEST_OWN_ACCOUNT=1; cd /legion/scratch/tmp/old-ways
"$LEGION_REMOTE_TEST" --ref "$K" --cpus 16 --cpu-request 8 --mem 48Gi --work-disk 96Gi --out "/legion/scratch/tmp/$N.full" --sh '
cd packages/envoy; go mod download >/dev/null 2>&1
for t in "" testhooks; do echo "== BUILD tags [$t]"; go build -tags "$t" -gcflags=-e ./cmd/... ./internal/... ./loadtest/... >/tmp/b.txt 2>&1; r=$?; grep -E "\.go:[0-9]+|^package|no required module|imports" /tmp/b.txt | head -150; echo "BUILD exit [$t] $r"; done
go vet ./infra/... >/tmp/i.txt 2>&1; echo "INFRA exit $?"' > "/legion/scratch/tmp/$N.log" 2>&1
echo "done $?" >> "/legion/scratch/tmp/$N.log"
