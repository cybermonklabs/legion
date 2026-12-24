set -u
cd /work/src/packages/envoy
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_PG_STAT_DATABASE_URL="$LEGION_TEST_PG_DSN"
echo "HEAD $(git rev-parse HEAD)"
echo "GOFMT [$(gofmt -l cmd/dispatch/ci_staged_cutover_e2e_test.go internal/dispatch/githubapp/)]"
go vet -tags e2e ./cmd/dispatch > /work/tmp/vet.txt 2>&1; echo "VET EXIT $?"; tail -20 /work/tmp/vet.txt
go test -count=1 -timeout 30m ./internal/dispatch/githubapp ./internal/dispatch/mergebot ./internal/dispatch/cievents > /work/tmp/pk.txt 2>&1; echo "PKGS EXIT $?"
grep -E -- '^(ok|FAIL|---|panic)|_test\.go:[0-9]+:' /work/tmp/pk.txt | tail -60
go test -tags e2e -count=1 -timeout 40m -v -run '^(TestCIStagedCutoverKeepsLegacyUntilOperatorFlipsAndOnRollback|TestKeylessLoginSettlesCurrentHeadsWhenTheirLegacyCIExpires)$' ./cmd/dispatch > /work/tmp/out.txt 2>&1; c=$?
echo "CUTOVER EXIT $c"
grep -E -- '^(=== RUN|--- |    --- |ok|FAIL|panic)|_test\.go:[0-9]+:' /work/tmp/out.txt | grep -v "hub's topology" | cut -c1-3000 | tail -200
