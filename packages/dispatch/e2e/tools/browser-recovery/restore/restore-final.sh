#!/usr/bin/env bash
set -euo pipefail
inputs=$1
out=/work/mainwatch
base=6aad29e32c440c9bcfb50eaf155a82f9d375d913
mkdir -p "$out"
test "$(git rev-parse HEAD)" = "$base"
git apply "$inputs/b0-final.patch"
git add --pathspec-from-file="$inputs/paths"
echo "base=$base tree=$(git write-tree)"
test "$(git write-tree)" = dba8a65dc0499bd45548205c96fc375481b61071
: "${LEGION_TEST_PG_DSN:?}" "${DISPATCH_TEST_DATABASE_URL:?}"
command -v psql
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
scratch=$(mktemp -d "$RUNNER_TEMP/cache-negative.XXXXXXXX")
python3 - "$scratch" <<'PY'
import json,sys,pathlib
scratch=pathlib.Path(sys.argv[1]);src=pathlib.Path('packages/envoy/internal/dispatch/api/database_test_hooks.go').resolve();code=src.read_text();plant=scratch/'database_test_hooks.go'
for fault in ('s.owedVersionTexts.Clear()', 's.sessionRecords.clear()'):
    assert code.count(fault)==1
    code=code.replace(fault,'')
plant.write_text(code);(scratch/'overlay.json').write_text(json.dumps({'Replace':{str(src):str(plant)}}))
PY
rc=0
(
 cd packages/envoy
 status=0
 go test -count=1 -v -overlay="$scratch/overlay.json" ./internal/dispatch/api -run '^TestForget(ReadsTheRestoredArtifactVersionText|RecordsTheSessionOwnerAgain)$' >"$out/negative.log" 2>&1 || status=$?
 cat "$out/negative.log"
 [[ $status == 1 ]] && grep -F 'version 1 block text =' "$out/negative.log" && grep -F 'Text from the previous row.' "$out/negative.log" && grep -F 'owner row exists = false' "$out/negative.log" || exit 1
) || rc=1
(
 cd packages/envoy
 go test -count=1 -v ./internal/dispatch/api -run '^(TestForget.*|TestDatabaseForgetIsAuthenticatedAndTestOnly)$' 2>&1 | tee "$out/cache.log" &&
 test "$(grep -c '^--- PASS: TestForget' "$out/cache.log")" = 5 && grep -F -- "--- PASS: TestDatabaseForgetIsAuthenticatedAndTestOnly" "$out/cache.log"
) || rc=1
(
 cd packages/envoy
 go test -count=1 -v -tags multiprocess ./cmd/dispatch -run '^TestTheForgetHookReadsAgainOnBothProcessesAndKeepsTheirConnections$' 2>&1 | tee "$out/two.log" &&
 grep -F -- '--- PASS: TestTheForgetHookReadsAgainOnBothProcessesAndKeepsTheirConnections' "$out/two.log"
) || rc=1
(
 cd packages/dispatch
 bun run build:contracts &&
 bun test --timeout 60000 e2e/__tests__/block-state.test.ts e2e/__tests__/lane-cost.test.ts e2e/__tests__/check-slow-rows.test.ts 2>&1 | tee "$out/rows.log" &&
 grep -F '(pass) restore calls stay in server totals' "$out/rows.log" &&
 ! grep -Ei 'skip(ped)?[ ):]|skipped the tests|0 tests across' "$out/rows.log"
) || rc=1
exit "$rc"
