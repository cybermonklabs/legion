#!/bin/bash
# usage: compile.sh <ref> <tag>   builds and vets envoy, then renders the OpenAPI documents into update.patch
read -r -d '' CMD <<'C'
mkdir -p /work/art; cd packages/envoy; s=0
go build ./... || s=1
if [ $s = 0 ]; then
go vet -tags testhooks ./dispatchops/... ./dispatchwire/... ./internal/dispatch/app/... ./internal/dispatch/api/... ./internal/dispatch/deliveryrank/... ./internal/dispatch/platform/... || s=1
go run -tags testhooks ./cmd/dispatch openapi || s=1
git add -A . ../contracts; git diff --cached > /work/art/update.patch; wc -c /work/art/update.patch
fi
exit $s
C
exec "$LEGION_REMOTE_TEST" --ref "$1" --cpus 14 --mem 28Gi --artifacts /work/art --out "$TMPDIR/pc/build/$2.log" --tail 120 --sh "$CMD"
