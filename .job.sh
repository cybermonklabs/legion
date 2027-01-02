V=/work/tmp/vet.txt
go -C packages/envoy vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch ./cmd/dispatch-seed ./going/... ./dispatchbody/... > $V 2>&1
grep -v "^go: downloading" $V | head -200
echo "LOOP small"
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$BROKER_TEST_DATABASE_URL}"
go -C packages/envoy test -tags testhooks -count=1 ./internal/dispatch/doctext ./internal/dispatch/text/mentions ./internal/dispatch/itemblocks 2>&1 | grep -v "^go: downloading" | cut -c1-900 | head -100
echo "LOOP new tests"
go -C packages/envoy test -tags testhooks -count=1 ./internal/dispatch/api/tests/conversations -run 'Codec|ReadsItsText|CutsItsLines|ReplyQuote|QuotesA|ABlockThatNames|InTheReading' 2>&1 | grep -v "^go: downloading" | cut -c1-900 | head -200
echo "LOOP refs"
go -C packages/envoy test -tags testhooks -count=1 ./internal/dispatch/refs 2>&1 | grep -v "^go: downloading" | cut -c1-900 | head -300
