scratch: the splice with paths and counts

Run: cd packages/envoy && go vet -tags testhooks ./internal/dispatch/doctext/... ./internal/dispatch/pmdoc && echo VETTED && go test -tags testhooks ./internal/dispatch/doctext/... 2>&1 | head -c 20000; go test -tags testhooks ./internal/dispatch/pmdoc -run 'Source|Version|Piece|Layout|Listing|Task|Splice' 2>&1 | tail -c 6000
