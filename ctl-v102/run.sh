RE='^(TestScopesOfAgreesWithScopeOf|TestScopePathsOmitOnlyProjectDeniedIntermediaries|TestScopeEvidenceTracksEveryDependency|TestLoaderScopesSkipOnlyAccessDeniedSources|TestReferencedByScopeStopsAtAuthorReservedIntermediateAsk|TestReferencedByScopeDocumentsObserveAccessFallbackAndAuthorStops)$'
for m in "$@"; do
  git apply ctl-v102/ctl-$m.patch || { echo "CTL $m apply failed"; continue; }
  go -C packages/envoy test ./internal/dispatch/refs -run "$RE" -count=1 -timeout 25m -v > /tmp/$m.log 2>&1; x=$?
  echo "CTL $m exit=$x pass=$(grep -cE '^--- PASS' /tmp/$m.log) fail=$(grep -hE '^--- FAIL' /tmp/$m.log | sed -E 's/ \([0-9.]+s\)//;s/--- FAIL: //' | tr '\n' ' ')"
  grep -hE '_test.go:[0-9]+:|\.go:[0-9]+:[0-9]+:' /tmp/$m.log | grep -v storetest | sed -E 's/^ *//' | cut -c1-300 | sort | uniq -c | sort -rn | head -8
  git apply -R ctl-v102/ctl-$m.patch
done
exit 0
