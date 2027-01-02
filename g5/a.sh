set -u
cd packages/envoy; go mod download >/dev/null 2>&1
go build ./... > /tmp/b 2>&1; echo "A build exit $?"; grep -v "^go: " /tmp/b | head -40 | sed 's/^/A   /'
for g in testhooks "" twobuild "testhooks multiprocess"; do go vet -tags "$g" ./internal/dispatch/delivery/... ./internal/dispatch/store/... ./cmd/dispatch/... > /tmp/b 2>&1; echo "A vet4 [$g] exit $?"; grep -v "^go: \|^#" /tmp/b | cut -c1-260 | head -60 | sed 's/^/A   /'; done
for g in testhooks "" twobuild "testhooks multiprocess"; do go vet -tags "$g" ./... > /tmp/b 2>&1; echo "A vetall [$g] exit $?"; grep -v "^go: \|^#" /tmp/b | cut -c1-260 | head -60 | sed 's/^/A   /'; done
