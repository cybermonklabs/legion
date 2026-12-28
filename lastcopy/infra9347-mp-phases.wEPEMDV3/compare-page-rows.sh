#!/usr/bin/env bash
set -euo pipefail
local=/work/.tmp/infra9347-multiprocess.M0R8lsJi
phase=/work/.tmp/infra9347-mp-phases.wEPEMDV3
repo=/work/src/legion-wt/infra-9347-multiprocess-M0R8lsJi
for variant in serial parallel; do
  flags=()
  if [[ $variant == parallel ]]; then flags=("-overlay=$phase/page-row-variant.json"); fi
  env DISPATCH_MP_PREBUILT="$local/native-servers" bash "$local/local-cases.sh" "$local" "$repo" "page-row-$variant" \
    '^TestAPageUpdateOutsideTheSchemaHasNoEffectOnEitherProcess$/^own-apply$' -parallel=4 \
    "${flags[@]}"
done
python3 - "$local/page-row-serial.jsonl" "$local/page-row-parallel.jsonl" <<'PY'
import json
import pathlib
import sys
from datetime import datetime
prefix = 'TestAPageUpdateOutsideTheSchemaHasNoEffectOnEitherProcess/own-apply/'
for p in sys.argv[1:]:
    rows = [json.loads(line) for line in pathlib.Path(p).read_text().splitlines()]
    runs = [r for r in rows if r.get('Test','').startswith(prefix) and r['Action']=='run']
    passes = [r for r in rows if r.get('Test','').startswith(prefix) and r['Action']=='pass']
    if len(runs)!=11 or len(passes)!=11 or {r['Test'] for r in runs}!={r['Test'] for r in passes}:
        raise SystemExit(f'{p}: the 11 row cases did not pass')
    lo = min(datetime.fromisoformat(r['Time']) for r in runs)
    hi = max(datetime.fromisoformat(r['Time']) for r in passes)
    print(f'{p}: direct rows only {len(passes)}/11 passed, {(hi-lo).total_seconds():.6f} s wall')
PY
