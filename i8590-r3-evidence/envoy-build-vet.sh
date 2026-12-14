set -uo pipefail
printf 'BUILD_VET_HEAD=%s\n' "$(git rev-parse HEAD)"
rc=0
for module in packages/envoy packages/envoy/infra; do
  GOFLAGS=-p=4 go -C "$module" build ./... >"$RUNNER_TEMP/build.log" 2>&1
  b=$?
  echo "BUILD $module exit=$b"
  ((b == 0)) || { tail -40 "$RUNNER_TEMP/build.log"; rc=1; }
  GOFLAGS=-p=4 go -C "$module" vet ./... >"$RUNNER_TEMP/vet.log" 2>&1
  v=$?
  echo "VET $module exit=$v"
  ((v == 0)) || { tail -60 "$RUNNER_TEMP/vet.log"; rc=1; }
  GOFLAGS=-p=4 go -C "$module" vet -tags e2e ./... >"$RUNNER_TEMP/vet-e2e.log" 2>&1
  e=$?
  echo "VET e2e $module exit=$e"
  ((e == 0)) || { tail -60 "$RUNNER_TEMP/vet-e2e.log"; rc=1; }
done
echo "BUILD_VET_EXIT=$rc"
exit "$rc"
