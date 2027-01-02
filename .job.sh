V=/work/tmp/vet.txt
go -C packages/envoy vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch ./cmd/dispatch-seed ./going/... ./dispatchbody/... > $V 2>&1
grep -v "^go: downloading" $V | head -200
echo "LOOP openapi"
go -C packages/envoy run -tags testhooks ./cmd/dispatch openapi 2>&1 | grep -v "^go: downloading" | tail -5
git add -A packages >/dev/null 2>&1; git diff --cached --stat HEAD | tail -30; git diff --cached --binary HEAD | gzip -9 | base64 -w 200 | sed 's/^/OADIFF /'
git reset -q HEAD; git checkout -q packages; git clean -fdq packages
echo "LOOP small"
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$BROKER_TEST_DATABASE_URL}"
go -C packages/envoy test -tags testhooks -count=1 ./internal/dispatch/doctext ./internal/dispatch/text/mentions ./internal/dispatch/itemblocks ./internal/dispatch/text 2>&1 | grep -v "^go: downloading" | cut -c1-900 | head -100
go -C packages/envoy test -tags testhooks -count=1 ./internal/dispatch/pmdoc 2>&1 | grep -E '^ *--- FAIL|^(ok|FAIL|panic)|_test.go:[0-9]+:' | grep -v level= | cut -c1-400 | head -60
echo "LOOP new tests"
go -C packages/envoy test -tags testhooks -count=1 ./internal/dispatch/refs -run "TheCodecFinds|ClientLeft|Resolve|ShortReference" 2>&1 | grep -v "^go: downloading" | cut -c1-900 | head -60
go -C packages/envoy test -tags testhooks -count=1 ./internal/dispatch/api/tests/conversations -run 'Codec|ReadsItsText|CutsItsLines|ReplyQuote|AcrossTheSwitch|QuotesA|ABlockThatNames|InTheReading' 2>&1 | grep -v "^go: downloading" | cut -c1-900 | head -200
if ! grep -qE '^vet:|^#|FAIL' $V; then
  echo "LOOP kept blocks"
  go -C packages/envoy test -tags testhooks -count=1 -timeout 10m ./internal/dispatch/api/tests/documents -run 'Block' 2>&1 | grep -v "^go: downloading" | cut -c1-900 | head -100
  go -C packages/envoy test -tags testhooks -count=1 -timeout 10m ./internal/dispatch/docs -run 'ACopied|TheCopy|MovedBlock|MovedPost' 2>&1 | grep -v "^go: downloading" | cut -c1-900 | head -100
  echo "LOOP conversations"
  go -C packages/envoy test -tags testhooks -count=1 -timeout 25m ./internal/dispatch/api/tests/conversations 2>&1 | grep -v "^go: downloading" | cut -c1-900 | head -200
fi
