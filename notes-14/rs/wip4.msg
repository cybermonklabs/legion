wip: the splice on the repaired seam

Run: cd packages/envoy && go vet -tags testhooks ./internal/dispatch/pmdoc/ ./internal/dispatch/doctext/... && echo VETTED; go test -tags testhooks ./internal/dispatch/doctext/... 2>&1 | cut -c1-600 | head -400; go test -tags testhooks ./internal/dispatch/pmdoc -run 'Source|Version|Piece|Layout|Listing|Task|Splice'

Omp-Session: 01a2d4a7-0be4-7f1f-8d9e-f5616fe2b56b
Legion-Role: implementer
