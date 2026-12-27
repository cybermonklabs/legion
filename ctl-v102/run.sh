set -u
RE='^(TestScopesOfAgreesWithScopeOf|TestScopeEvidenceTracksEveryDependency|TestReferencedByScope.*|TestBatchedScopeRowsAgreeWithSingleRootScopes)$'
for m in "$@"; do
  git checkout -q -- packages
  if [ "$m" != none ]; then git apply ctl-v102/$m.patch || { echo "CTL $m did not apply"; continue; }; fi
  go -C packages/envoy test ./internal/dispatch/refs -run "$RE" -count=1 -timeout 25m -v > /tmp/ctl.log 2>&1
  echo "CTL $m exit=$? pass=$(grep -cE '^--- PASS' /tmp/ctl.log) fail=$(grep -hE '^--- FAIL' /tmp/ctl.log | sed -E 's/^--- FAIL: (\S+).*/\1/' | tr '\n' ' ')"
  grep -hE '_test.go:[0-9]+:' /tmp/ctl.log | grep -v storetest | sed -E 's/^ */CTLSUB /' | cut -c1-200 | sort -u | head -5
done
