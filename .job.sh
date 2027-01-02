export GOFLAGS=
cd packages/envoy/internal/dispatch/itemblocks
go test -tags testhooks -count=1 -run TestZZ . 2>&1 | grep -v '^go: down' | cut -c1-300 | head -120
for n in 1 2 3; do
  echo "LOOP fuzz $n $(date -u +%T)"
  rm -rf testdata/fuzz
  go test -tags testhooks -run '^$' -fuzz FuzzPlaceFindsWhatSplitReadsAtItsFirstTry -fuzztime 400s . 2>&1 | grep -E 'placeFrom|FAIL|^ok|PASS|Failing' | cut -c1-900 | head -20
done
