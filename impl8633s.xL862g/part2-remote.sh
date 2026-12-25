#!/bin/bash
# Runs at the repository root in a builds Job, at --ref.
set -u
cd packages/envoy
echo "### scan and service packages, natslive"
go test -tags natslive -count=1 -timeout 3300s -v ./internal/fanout/scan/ ./internal/fanout/service/ 2>&1 | tee /tmp/p2.log | grep -E '^(--- FAIL|--- PASS|ok|FAIL|panic)' 
echo "### summary"
grep -c -- '^--- PASS' /tmp/p2.log; grep -- '^--- FAIL' /tmp/p2.log | head -40
grep -E -- '^--- (PASS|FAIL): TestADrainCatchesUpBeforeItsSessionLeavesTheHold' /tmp/p2.log
