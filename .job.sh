cd packages/envoy/internal/dispatch/itemblocks
go test -tags testhooks -count=1 . 2>&1 | grep -v '^go: down' | cut -c1-300 | tail -20
for n in 1 2; do
  echo "LOOP fuzz $n $(date -u +%T)"
  rm -rf testdata/fuzz
  go test -tags testhooks -run '^$' -fuzz FuzzPlaceFindsWhatSplitReadsWithoutALimit -fuzztime 480s . 2>&1 | tee /work/tmp/fz.txt | grep -E 'place_test|FAIL|^ok|PASS|Failing' | cut -c1-900 | head -20
  echo "LOOP execs $(grep -oE 'execs: [0-9]+' /work/tmp/fz.txt | tail -1)"
done
