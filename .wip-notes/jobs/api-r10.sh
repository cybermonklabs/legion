set -uo pipefail
ROOT=$(pwd); OUT=/work/out; mkdir -p "$OUT" /work/tmp
failures=0
echo "TESTED HEAD $(git rev-parse HEAD)"
git diff --quiet HEAD || { echo "DIRTY TREE"; exit 3; }
[ -n "${DISPATCH_TEST_DATABASE_URL:-}" ] || { echo "NO DISPATCH_TEST_DATABASE_URL"; exit 3; }
export BROKER_TEST_DATABASE_URL=${BROKER_TEST_DATABASE_URL:-$DISPATCH_TEST_DATABASE_URL}
cd packages/envoy
NAMES='__NAMES__'
summary() { grep -E '^(--- (PASS|FAIL|SKIP)|ok |FAIL|panic)' "$1" | grep -v '^    ' | awk '{print $1, $2}' | sort | uniq -c | sort -rn | head -8; }
go test -v -p 2 ./internal/dispatch/api/ ./internal/dispatch/refs/ -run "^(${NAMES})\$" -count=1 > "$OUT/named.txt" 2>&1; nrc=$?
echo "NAMED-EXIT $nrc"
echo "NAMED top-level pass $(grep -c '^--- PASS' "$OUT/named.txt") fail $(grep -c '^--- FAIL' "$OUT/named.txt") skip $(grep -c '^--- SKIP' "$OUT/named.txt")"
grep '^--- ' "$OUT/named.txt" | sed -E 's/ \([0-9.]+s\)//'
[ $nrc -eq 0 ] || failures=$((failures+1))
S=$(grep -ho '^func Test[A-Za-z0-9_]*' internal/dispatch/api/sight*_test.go | sed 's/func //' | sort -u | paste -sd'|')
go test -v -p 2 ./internal/dispatch/api/ -run "^(${S})\$" -count=1 > "$OUT/sight.txt" 2>&1; src=$?
echo "SIGHT-EXIT $src"
echo "SIGHT top-level pass $(grep -c '^--- PASS' "$OUT/sight.txt") fail $(grep -c '^--- FAIL' "$OUT/sight.txt") skip $(grep -c '^--- SKIP' "$OUT/sight.txt")"
[ $src -eq 0 ] || failures=$((failures+1))
echo "=== OPENAPI"
go build -o /work/tmp/envoy-dispatch ./cmd/dispatch && (cd "$ROOT" && /work/tmp/envoy-dispatch openapi --check) > "$OUT/openapi.txt" 2>&1; orc=$?
echo "OPENAPI-CHECK-EXIT $orc"; [ $orc -eq 0 ] || { head -c 1500 "$OUT/openapi.txt"; failures=$((failures+1)); }
python3 - "$ROOT/packages/contracts/schemas/dispatch-openapi-v2/components/schemas/ReferencedByCountV2.json" <<'PY'
import json, sys
p = sys.argv[1]; d = json.load(open(p)); d.pop("required"); open(p, "w").write(json.dumps(d, indent=2) + "\n")
PY
(cd "$ROOT" && /work/tmp/envoy-dispatch openapi --check) > "$OUT/ctl-openapi.txt" 2>&1; oc=$?
echo "CONTROL openapi-required-dropped EXIT $oc"; head -c 400 "$OUT/ctl-openapi.txt"; echo
[ $oc -ne 0 ] || { echo "CONTROL openapi-required-dropped DID NOT FAIL"; failures=$((failures+1)); }
git -C "$ROOT" checkout -q -- . && git -C "$ROOT" diff --quiet HEAD && echo "CONTROL openapi-required-dropped REVERTED"
while IFS=$'\t' read -r name package tests removes; do
  [ -n "$name" ] || continue
  echo "=== CONTROL $name: $removes"
  git -C "$ROOT" apply "/work/tmp/controls/$name.patch" || { echo "CONTROL $name: PATCH DID NOT APPLY"; failures=$((failures+1)); continue; }
  git -C "$ROOT" diff --stat | cat
  go test -p 1 "$package" -run "^(${tests})\$" -count=1 > "$OUT/ctl-$name.txt" 2>&1; c=$?
  echo "CONTROL $name EXIT $c"
  grep -E '^\s*--- FAIL|_test\.go:[0-9]+: ' "$OUT/ctl-$name.txt" | grep -v storetest | sed -E 's/^ +//' | cut -c1-300 | head -6
  if grep -qE 'build failed|\[setup failed\]|cannot use|undefined:' "$OUT/ctl-$name.txt"; then echo "CONTROL $name DID NOT BUILD"; failures=$((failures+1));
  elif [ $c -eq 0 ]; then echo "CONTROL $name DID NOT FAIL"; failures=$((failures+1)); fi
  git -C "$ROOT" checkout -q -- . && git -C "$ROOT" diff --quiet HEAD && echo "CONTROL $name REVERTED"
done < /work/tmp/controls/controls.tsv
echo "FAILURES $failures"
[ "$failures" -eq 0 ]
