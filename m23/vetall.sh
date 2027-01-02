set -u -o pipefail
bad=0
step() { local n=$1; shift; echo "== $n"; "$@" > /tmp/out 2>&1; local e=$?; grep -v '^go: downloading' /tmp/out | head -200; echo "== $n: exit $e"; [ $e = 0 ] || bad=1; }
cd packages/envoy
step "vet testhooks ./..." go vet -tags testhooks ./...
step "vet plain ./..." go vet ./...
step "vet twobuild" go vet -tags "twobuild upkeepbuild testhooks" ./cmd/dispatch
step "vet memory" go vet -tags "memory testhooks" ./cmd/dispatch
step "generate" go generate ./internal/dispatch/store
step "generate leaves no diff" git diff --exit-code -U0
for f in loadtest/cluster/cluster.sh loadtest/job/ask-comparison-run.sh loadtest/replay.sh; do step "bash -n $f" bash -n $f; done
echo "== bad=$bad"; exit $bad
