[ -w /proc/$PPID/fd/1 ] && [ -z "${DIRECT:-}" ] && { export DIRECT=1; exec >/proc/$PPID/fd/1 2>&1; }
echo "== build"; (cd packages/envoy && go build ./... 2>&1 | head -200)
echo "== vet"; (cd packages/envoy && go vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch/... ./cmd/dispatch-seed/... 2>&1 | grep -v '^# ' | head -300)
echo "== vet multiprocess"; (cd packages/envoy && go vet -tags testhooks,multiprocess ./cmd/dispatch/ 2>&1 | grep -v "^# " | head -60)
echo "== generate"; (cd packages/envoy && go generate ./internal/dispatch/store 2>&1 | tail -20)
echo "== gazelle"; (export PATH=/work/tmp/gz:$PATH; timeout 1500 bazelisk run //:gazelle 2>&1 | tail -6)
git add -A; echo "== status"; git status --short | head -60
git diff --cached | gzip -9 | base64 -w 200 | sed 's/^/P@TCH /'
