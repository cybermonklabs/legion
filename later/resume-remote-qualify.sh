#!/usr/bin/env bash
set -euo pipefail
root=$PWD
out=$RUNNER_TEMP/resume-driver-qualification
mkdir -p "$out"
bun build --target=bun --packages=external --outdir="$out/bundle" scripts/e2e/host-records-relay.ts > "$out/bundle.log" 2>&1 || { cat "$out/bundle.log"; exit 1; }
printf '%s\n' 'loaded-fork-resume|codex||||follows/loaded-fork-resume|' 'loaded-new-resume|codex||||follows/loaded-new-resume|' > "$out/matrix.txt"
bun scripts/e2e/lib/host-records-validate-selections.ts "$out/matrix.txt" > "$out/selections.log" 2>&1 || { cat "$out/selections.log"; exit 1; }
rc=0
(cd scripts && node --max-old-space-size=2048 ../node_modules/typescript/bin/tsc --noEmit --skipLibCheck --strict --exactOptionalPropertyTypes false --target esnext --module preserve --moduleResolution bundler --types bun --allowImportingTsExtensions e2e/host-records-relay.ts) > "$out/types.log" 2>&1 || rc=$?
[ "$rc" -le 2 ] || { cat "$out/types.log"; exit 1; }
python3 - "$out/types.log" <<'PY'
from pathlib import Path
import sys
rows = [line for line in Path(sys.argv[1]).read_text().splitlines() if line.startswith(('e2e/lib/host-records', 'e2e/host-records'))]
if rows:
    print('\n'.join(rows))
    raise SystemExit('Driver has type diagnostics')
print('driver types: no diagnostics')
PY
control=$(mktemp "$root/scripts/e2e/lib/host-records-driver-type-control.XXXXXX.ts")
printf '%s\n' 'export const wrong: number = "not a number";' > "$control"
control_rc=0
(cd scripts && node --max-old-space-size=256 ../node_modules/typescript/bin/tsc --noEmit --skipLibCheck --target esnext --module preserve --moduleResolution bundler --types bun "e2e/lib/${control##*/}") > "$out/type-control.log" 2>&1 || control_rc=$?
rm -f "$control"
[ "$control_rc" -eq 2 ] || { cat "$out/type-control.log"; exit 1; }
python3 - "$out/type-control.log" <<'PY'
from pathlib import Path
import sys
lines = Path(sys.argv[1]).read_text().splitlines()
assert any('host-records-driver-type-control' in x and 'TS2322' in x for x in lines), lines
print('type negative control: expected incompatible assignment rejected')
PY
python3 - "$out" <<'PY'
import hashlib,json,subprocess,sys
from pathlib import Path
out=Path(sys.argv[1])
paths=['scripts/e2e/host-records-relay.ts','scripts/e2e/lib/host-records-codex-host.ts','scripts/e2e/lib/host-records-codex-fork-topics.ts','scripts/e2e/lib/host-records-codex-scenarios.ts','packages/claude-envoy/codex/hooks/hooks.json']
(out/'qualification.json').write_text(json.dumps({'commit':subprocess.check_output(['git','rev-parse','HEAD'],text=True).strip(),'bundle':'pass','selectors':2,'driverTypeDiagnostics':0,'typeNegativeControl':'TS2322','sources':{p:hashlib.sha256(Path(p).read_bytes()).hexdigest() for p in paths}},indent=2)+'\n')
PY
cat "$out/selections.log" "$out/qualification.json"
