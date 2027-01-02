cd $TMPDIR/ow/videos-ws/packages/envoy
export GOMEMLIMIT=6GiB GOFLAGS=-p=2 GOMAXPROCS=2
go run -tags testhooks ./cmd/dispatch openapi 2>&1 | tail -20
echo "openapi exit ${PIPESTATUS[0]}"
cd ../contracts && bun run gen:api 2>&1 | tail -3; bun run gen:go 2>&1 | tail -3
cd ../dispatch && bun run contributions 2>&1 | tail -3
cd ../..; jj st --no-pager | grep -vE "schemas|\.go$" | head -80
bash $TMPDIR/ow/types3.sh 2>&1 | tail -30 | cut -c1-260
for p in contracts envoy-client pi-envoy claude-envoy pi-legion; do echo "== typecheck $p"; (cd packages/$p && bun run typecheck 2>&1 | tail -8 | cut -c1-240); done
