wip: the seam, its control, the splice, and a vet of every user

Run: git fetch -q --depth 5 https://github.com/cybermonklabs/legion f9bad7533c303a6a28156b9f286b6d1ecdb67691; cd packages/envoy && go test -tags testhooks ./internal/dispatch/doctext/... 2>&1 | cut -c1-900 | head -80; echo "== the code before"; git checkout -q HEAD~2 -- internal/dispatch/pmdoc/pieces.go internal/dispatch/doctext/doctext.go; go test -tags testhooks -skip WithoutSourceOrPlace ./internal/dispatch/doctext 2>&1 | cut -c1-260 | head -60; git checkout -q -f f9bad7533c303a6a28156b9f286b6d1ecdb67691; echo "== the splice"; go vet -tags testhooks ./internal/dispatch/pmdoc/ ./internal/dispatch/doctext/... && echo VETTED; go test -tags testhooks ./internal/dispatch/doctext/... 2>&1 | cut -c1-900 | head -400; git checkout -q -f 83f08f07482a44d81a5f1169f9821d880cd17605; echo "== vet of all"; go vet -tags testhooks ./internal/dispatch/... ./cmd/... ./loadtest/... 2>&1 | tail -30 && echo VETTED ALL

Omp-Session: 01a2d4a7-0be4-7f1f-8d9e-f5616fe2b56b
Legion-Role: implementer
