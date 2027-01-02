cd $TMPDIR/ow/videos-ws/packages/envoy
export GOMEMLIMIT=6GiB GOFLAGS=-p=2 GOMAXPROCS=2
gofmt -l internal/dispatch
go run -tags testhooks ./cmd/dispatch openapi 2>&1 | tail -20
echo "exit ${PIPESTATUS[0]}"
cd ../..; jj diff --stat --no-pager "glob:packages/contracts/schemas/**" | tail -1
