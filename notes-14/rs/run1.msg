wip: the fixes for the review, second try

Run: cd packages/envoy && go vet -tags testhooks ./internal/dispatch/pmdoc/ ./internal/dispatch/doctext/... ./internal/dispatch/docs/ ./internal/dispatch/api/core/ ./internal/dispatch/api/documents/ ./cmd/dispatch/ && echo VETTED; go test -tags testhooks ./internal/dispatch/doctext/... ; go test -tags testhooks ./cmd/dispatch -run 'EditorCode|Codec|Setting|ConfigCheck|GoCode|OnWithout'; echo "== the code before"; git checkout -q HEAD~1 -- internal/dispatch/pmdoc/pieces.go internal/dispatch/doctext/doctext.go internal/dispatch/doctext/doctexttest/codec.go internal/dispatch/api/documents cmd/dispatch/boot_config_documents.go cmd/dispatch/document_codec.go cmd/dispatch/startup_services.go; go test -tags testhooks ./internal/dispatch/doctext/... 2>&1 | cut -c1-400 | head -60; go test -tags testhooks ./cmd/dispatch -run 'EditorCode|Codec|Setting|ConfigCheck|GoCode|OnWithout' 2>&1 | cut -c1-400 | head -40

Omp-Session: 01a2d4a7-0be4-7f1f-8d9e-f5616fe2b56b
Legion-Role: implementer
