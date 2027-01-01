#!/bin/bash
# orders-run.sh <commit> <out name> <env sets separated by |> [runner options...]
set -euo pipefail
commit=$1 name=$2 sets=$3; shift 3
exec "$LEGION_REMOTE_TEST" --ref "$commit" --out "/legion/scratch/tmp/pa-10507/$name.log" --artifacts /work/out/orders --tail 160 "$@" --sh "
set -o pipefail; mkdir -p /work/out/orders; cd packages/envoy
go test -tags testhooks -c -o /tmp/orders.test ./internal/dispatch/api/tests/github || exit 9
cd internal/dispatch/api/tests/github; code=0
IFS='|'; for set in \$(printf %s '$sets'); do
echo \"ORDERS SET \$set\"
env -S \"\$set\" /tmp/orders.test -test.run '^TestEveryOrderOfThreeOverlappingReads\$' -test.parallel 256 -test.timeout 0 2>>/work/out/orders/stderr.log | tee -a /work/out/orders/orders.log || code=1
done
grep -v '^{\\|level=' /work/out/orders/stderr.log | head -c 6000; exit \$code
"
