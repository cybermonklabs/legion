#!/usr/bin/env bash
# run.sh <name>=<root of a tree>...: gives the todo facts of the property test the status change that a real move carries, then runs it in each tree.
set -uo pipefail
top=$PWD; worst=0
for side in "$@"; do
  name=${side%%=*}; root=${side#*=}; f=$root/packages/daemon/internal/daemon/kept_decision_property_test.go
  sed -i 's/Type: "issue\.updated", Status: "todo",$/Type: "issue.updated", Status: "todo", StatusChanged: true,/' "$f"
  echo "SIDE $name: $(grep -c 'StatusChanged: true,$' "$f") facts carry the change"
  out=$(mktemp); cd "$root/packages/daemon"
  go test ./internal/daemon -run '^(TestKeptDecisionsReachTheCurrentArchitectOnce|TestKeptDecisionsRegressionSeeds)$' -count 1 -v -timeout 50m >"$out" 2>&1
  status=$?; cd "$top"
  grep -av ' INFO \| WARN \| ERROR ' "$out" | grep -a '^ *--- \|_test\.go:[0-9]*:\|^FAIL\|^ok\|^panic' | cut -c1-900
  echo "SIDE_END $name exit=$status pass=$(grep -ac '^ *--- PASS' "$out") fail=$(grep -ac '^ *--- FAIL' "$out")"
  [ $status = 0 ] || worst=1
done
exit $worst
