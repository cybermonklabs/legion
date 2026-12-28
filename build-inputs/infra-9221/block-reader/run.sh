#!/usr/bin/env bash
set -euo pipefail
proof=/work/restore-block-reader
mkdir -p "$proof"
[[ $(git rev-parse HEAD) == 5eb12397759e43a6139db335698f513648b22461 ]]
[[ -z $(git status --porcelain) ]]
git apply --index "$RT_INPUTS/block-reader.patch"
[[ $(git write-tree) == 3e1be3965cd297cfda058ccb4fb76eb68ffe51cb ]]
git diff --cached --check
printf 'base=%s\ntree=%s\n' "$(git rev-parse HEAD)" "$(git write-tree)" | tee "$proof/inputs.txt"
sha256sum "$RT_INPUTS/"* | tee -a "$proof/inputs.txt"

file=packages/envoy/internal/dispatch/pmdoc/version_read.go
control=TestAChangeOfTheTreeReadsAsAChangeOfTheBlocksHoldingIt
unchanged=TestTwoSpellingsOfOneTreeReadTheSame
python3 - "$file" <<'PY'
from pathlib import Path
import sys

path = Path(sys.argv[1])
source = path.read_text()
needle = 'return sameBlockReading(r.nodes[i], other.nodes[j])'
assert source.count(needle) == 1
path.write_text(source.replace(needle, 'return true'))
PY
set +e
go -C packages/envoy test -p 1 -parallel 2 -count=1 -json -run "^($control|$unchanged)$" ./internal/dispatch/pmdoc > "$proof/control.jsonl"
control_status=$?
set -e
[[ "$control_status" == 1 ]]
python3 - "$proof/control.jsonl" "$control" "$unchanged" <<'PY'
import json
import sys

path, changed, unchanged = sys.argv[1:]
with open(path) as stream:
    rows = [json.loads(line) for line in stream]
assert any(r.get('Action') == 'fail' and r.get('Test') == changed for r in rows)
assert any(r.get('Action') == 'pass' and r.get('Test') == unchanged for r in rows)
assert any('same true, want false' in r.get('Output', '') for r in rows), 'comparison failure was not observed'
print('control: changed blocks reported equal and failed; equivalent spellings passed')
PY
git restore --worktree -- "$file"
git diff --exit-code
[[ $(git write-tree) == 3e1be3965cd297cfda058ccb4fb76eb68ffe51cb ]]

selected=$(jq -er '.pmdoc | if length == 8 then join("|") else error("unexpected population") end' "$RT_INPUTS/tests.json")
status=0
go -C packages/envoy test -p 1 -parallel 2 -count=1 -json -run "^($selected)$" ./internal/dispatch/pmdoc > "$proof/pmdoc.jsonl" || status=$?
python3 - "$RT_INPUTS/tests.json" "$proof/pmdoc.jsonl" "$status" <<'PY'
import json
import sys

with open(sys.argv[1]) as wanted, open(sys.argv[2]) as log:
    expected = set(json.load(wanted)['pmdoc'])
    rows = [json.loads(line) for line in log]
passed = {r['Test'] for r in rows if r.get('Action') == 'pass' and 'Test' in r and '/' not in r['Test']}
unexpected = [r.get('Test', '<package>') for r in rows if r.get('Action') in {'fail', 'skip'}]
print(f'{len(expected)} required; {len(expected & passed)} passed; missing {sorted(expected - passed)}; failures/skips {unexpected}')
assert int(sys.argv[3]) == 0 and len(expected) == 8 and expected == passed and not unexpected
PY
