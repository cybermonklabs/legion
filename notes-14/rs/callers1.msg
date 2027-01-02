scratch: what the callers test lists

Run: cd packages/envoy && go vet ./internal/dispatch/doctext/callers && echo VETTED; time go test ./internal/dispatch/doctext/callers 2>&1 | sed 's/.*testdata\/calls: //' | head -c 90000
