#!/bin/bash
# prints a shell command that runs go test and shows only its failures: t.sh '<packages>' '<run>' [timeout]
echo "go -C packages/envoy test -tags testhooks -timeout ${3:-800s} $1 -run '$2' > /tmp/t.out 2>&1; grep -vE '^20[0-9/]+ [0-9:]+ (INFO|WARN|ERROR)|^(=== |    --- PASS|--- PASS|storetest|write oracle|docs: )' /tmp/t.out | cut -c1-1500 | tail -n 200"
