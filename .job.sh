V=/work/tmp/vet.txt
go -C packages/envoy vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch ./cmd/dispatch-seed ./going/... ./dispatchbody/... > $V 2>&1
grep -v "^go: downloading" $V | head -200
echo "LOOP small"
go -C packages/envoy test -tags testhooks -count=1 ./internal/dispatch/doctext ./internal/dispatch/text/... ./internal/dispatch/itemblocks 2>&1 | grep -v "^go: downloading" | cut -c1-900 | head -200
