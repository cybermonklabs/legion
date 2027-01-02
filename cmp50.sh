set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
t() { n=$1; shift; go test -tags testhooks -timeout 40m -v "$@" > /tmp/t 2>&1; c=$?; echo "C test $n exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t) skip=$(grep -cE '^--- SKIP' /tmp/t)"; grep -E '^(ok|FAIL|panic)|^ *--- FAIL' /tmp/t | cut -c1-240 | head -50 | sed 's/^/C   /'; grep -E '^ *[a-z_0-9]+_test.go:[0-9]+:' /tmp/t | grep -v "cloned from\|KEY FILL\|not applicable" | cut -c1-420 | sort | uniq -c | sort -rn | head -30 | sed 's/^/C     /'; }
t store ./internal/dispatch/store/ -run 'TestClassOfAgreesWithLibpgQuery|TestAMeaningGraphsFirstTry|TestAnIndexBuiltByHand|TestTheDeclarationsOutlive|TestASearchBuildDefers|TestAMeaningVectorIndexBuildDefers|TestEachMissingSearchIndex|TestAStepEndsForAConcurrentBuild|TestTheEmbeddedSetApplies|TestALaterMigrationThatRelies|TestAnIndexOwedPast|TestNoOtherIndexBuildStarts|TestAGraphPassReads|TestAGraphPassStops|TestAnIndexThatNeverBuilds'
t storetest ./internal/dispatch/store/storetest/ -run 'TestDropOwableIndexes|TestAProcessCountsCatalogue'
