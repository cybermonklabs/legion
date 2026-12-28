#!/usr/bin/env bash
set -euo pipefail
root=/work/.tmp/infra9347-mp-gomax.buPMvxjM
log=/work/.tmp/infra9347-multiprocess.M0R8lsJi/gomax-native-instrument.jsonl
python3 -B - "$root/read-gomax-pair.py" "$log" <<'PY'
import json, re, runpy, sys
from pathlib import Path
reader = runpy.run_path(sys.argv[1])
rows = [json.loads(line) for line in Path(sys.argv[2]).read_text().splitlines()]
assert any(row['Action']=='pass' and row.get('Test') is None for row in rows)
text = ''.join(row.get('Output','') for row in rows)
assert len(re.findall(r'mp_phase kind=child_log .*stage=prepare-startup .*gomaxprocs=2 .*arm=2',text))==3
clone = re.search(r'mp_phase kind=clone case="[^"]+" database=(\S+)',text)
assert clone
body = re.search(r'phase="stale-schema-case" start_ns=(\d+) end_ns=(\d+)',text)
assert body
spans = re.findall(r'mp_phase kind=ready .*?start_ns=(\d+) listening_seen_ns=\d+ end_ns=(\d+)',text)
assert len(spans)==3
reader['samples'](text,clone[1],tuple(map(int,body.groups())),[tuple(map(int,span)) for span in spans])
print('Real local execution: three effective GOMAXPROCS=2 children, three readiness marks, all stale stages passed.')
PY
