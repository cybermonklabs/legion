set -uo pipefail
R=$PWD
export GOFLAGS=-buildvcs=false GOWORK=off
echo "== build"; (cd packages/envoy && go build ./... 2>&1 | head -150)
echo "== vet"; (cd packages/envoy && go vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch/... ./cmd/dispatch-seed/... 2>&1 | head -300)
echo "== generate"; (cd packages/envoy && go generate ./internal/dispatch/store 2>&1 | tail -20)
echo "== contracts"; grep -n '"\(generate\|openapi\|build:schemas\)[^"]*"' packages/contracts/package.json packages/dispatch/package.json package.json | head
echo "== gazelle"; mkdir -p /work/gz && GOBIN=/work/gz go install github.com/bazelbuild/bazelisk@v1.27.0 2>&1 | tail -3
(export PATH=/work/gz:$PATH; timeout 1500 bazelisk run //:gazelle 2>&1 | tail -25)
echo "== status"; git status --short | head -60
echo "== patch"; git add -A; git diff --cached | gzip -9 | base64 -w 200 | sed 's/^/PATCH:/'
echo "== end"
