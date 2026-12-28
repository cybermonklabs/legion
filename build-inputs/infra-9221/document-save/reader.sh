set -euo pipefail
proof=$1
pm=$PWD/packages/envoy/internal/dispatch/pmdoc
exe=$(mktemp -d "$TMPDIR/compare-read.XXXXXXXX")
python3 - "$pm" "$proof" <<'PY'
from pathlib import Path
import sys,json
pm,proof=map(Path,sys.argv[1:]);fp=pm/'linkify.go'
for mode,src in [('baseline', 'baseline-linkify.go'),('broken','broken-linkify.go')]:
 d={str(fp):str(proof/src)}
 if mode=='broken':d[str(pm/'trigger_marker_test.go')]=str(proof/'trigger_marker_test.go')
 (proof/(mode+'.json')).write_text(json.dumps({'Replace':d}))
(proof/'control.json').write_text(json.dumps({'Replace':{str(pm/'trigger_marker_test.go'):str(proof/'trigger_marker_test.go')}}))
PY
if go -C packages/envoy test -count=1 -v -overlay="$proof/broken.json" -run '^TestTriggerMarkerControl$' ./internal/dispatch/pmdoc > "$proof/marker-failure.log" 2>&1; then exit 1; fi
grep -F 'marker interval "http://host\n" got false want true' "$proof/marker-failure.log"
go -C packages/envoy test -count=1 -v -overlay="$proof/control.json" -run '^TestTriggerMarkerControl$' ./internal/dispatch/pmdoc > "$proof/marker-pass.log" 2>&1
grep -F -- '--- PASS: TestTriggerMarkerControl' "$proof/marker-pass.log"
[[ ! -e $pm/timed_positioned_test.go ]]
cp "$proof/timed_positioned_test.go" "$pm/timed_positioned_test.go"
go -C packages/envoy test -c -overlay="$proof/baseline.json" -o "$exe/before" ./internal/dispatch/pmdoc
go -C packages/envoy test -c -o "$exe/after" ./internal/dispatch/pmdoc
sha256sum "$exe/before" "$exe/after" | tee "$proof/binaries.txt"
for pair in before-1 after-1 after-2 before-2; do
 "$exe/${pair%-*}" -test.count=1 -test.v -test.run '^TestTimedPositionedReads$' > "$proof/$pair.log"
 grep -F -- '--- PASS: TestTimedPositionedReads' "$proof/$pair.log"
done
cd packages/envoy
: "${DISPATCH_TEST_DATABASE_URL:?}"
failed=0
for package in pmdoc refs docs api text; do
  tests=$(jq -er --arg p "$package" '.[$p] | if length > 0 then join("|") else error("empty population") end' "$proof/tests.json")
  go test -p 1 -parallel 2 -count=1 -json -run "^($tests)$" "./internal/dispatch/$package" > "$proof/$package.jsonl" || failed=1
  python3 - "$proof/tests.json" "$proof/$package.jsonl" "$package" <<'PY' || failed=1
import json,sys
cases=set(json.load(open(sys.argv[1]))[sys.argv[3]])
rows=[json.loads(x) for x in open(sys.argv[2])]
passed={r.get('Test') for r in rows if r.get('Action')=='pass'}
bad=[r.get('Test') for r in rows if r.get('Action') in ('fail','skip')]
print(sys.argv[3],len(cases), 'required,',len(cases&passed),'passed,missing',sorted(cases-passed),'other failures or skips',bad)
if not cases or cases-passed or bad: sys.exit(1)
PY
done
printf "%s\n" "$failed" > "$proof/reader-suite.exit"
