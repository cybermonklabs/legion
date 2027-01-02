cd packages/envoy/internal/dispatch/itemblocks
go test -tags testhooks -count=1 -skip TestZZ . 2>&1 | grep -v '^go: down' | cut -c1-300 | tail -20
go test -tags testhooks -count=1 -v -timeout 15m -run TestZZ . 2>&1 | grep -E 'ZZ|^ok|^FAIL' | cut -c1-500 | head -40
echo "LOOP fuzz $(date -u +%T)"
go test -tags testhooks -run '^$' -fuzz FuzzPlaceFindsWhatSplitReadsWithoutALimit -fuzztime 960s . 2>&1 | tee /work/tmp/fz.txt | grep -E 'place_test|FAIL|^ok|PASS|Failing' | cut -c1-900 | head -20
echo "LOOP execs $(grep -oE 'execs: [0-9]+' /work/tmp/fz.txt | tail -1)"
