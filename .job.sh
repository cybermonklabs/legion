go -C packages/envoy vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch ./cmd/dispatch-seed ./going/... ./dispatchbody/... 2>&1 | grep -v "^go: downloading" | head -300
