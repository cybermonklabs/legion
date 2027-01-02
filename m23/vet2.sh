set -u -o pipefail
bad=0
step() { local n=$1; shift; echo "== $n"; "$@" > /tmp/out 2>&1; local e=$?; grep -v '^go: downloading' /tmp/out | head -200; echo "== $n: exit $e"; [ $e = 0 ] || bad=1; }
vets() {
bad=0; echo "== at $(git rev-parse HEAD)"
step "vet testhooks ./..." go vet -tags testhooks ./...
step "vet plain ./..." go vet ./...
step "vet twobuild" go vet -tags "twobuild upkeepbuild testhooks" ./cmd/dispatch
step "vet memory" go vet -tags "memory testhooks" ./cmd/dispatch
step "generate" go generate ./internal/dispatch/store
step "generate leaves no diff" git diff --exit-code -U0
for f in loadtest/cluster/cluster.sh loadtest/job/ask-comparison-run.sh loadtest/replay.sh; do step "bash -n $f" bash -n $f; done
echo "== $1 bad=$bad"; [ $bad = 0 ] || all=1
}
all=0; cd packages/envoy; vets pair
git checkout -q -f . ; git cat-file -e "@@OWN@@^{commit}" 2>/dev/null || git fetch -q --depth 1 https://github.com/cybermonklabs/legion @@OWN@@ || { echo "== own not fetched"; exit 1; }
git checkout -q -f @@OWN@@ && vets own; echo "== all=$all"; exit $all
