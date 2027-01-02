scratch: the callers test and the CI selection

Run: cd packages/envoy && go vet ./internal/dispatch/doctext/callers && echo VETTED; go test ./internal/dispatch/doctext/callers 2>&1 | head -c 20000; cd ../..; python3 .github/scripts/ci_selector_dropped_tests_test.py 2>&1 | tail -15; cd packages/envoy; printf 'package docs\n\nimport "github.com/sjawhar/envoy/internal/dispatch/pmdoc"\n\nfunc planted() { _, _ = pmdoc.ParseRendering("") }\n' > internal/dispatch/docs/planted.go; echo "== planted"; go test ./internal/dispatch/doctext/callers 2>&1 | head -c 3000
