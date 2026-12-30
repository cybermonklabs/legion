#!/usr/bin/env bash
set -euo pipefail
root=$PWD
out=$RUNNER_TEMP/resume-driver-qualification
mkdir -p "$out"
: "${HOST_KIND:?}" "${CASES:?}"
for e in ${EXTRA:-}; do export "${e?}"; done
bun build --target=bun --packages=external --outdir="$out/bundle" scripts/e2e/host-records-relay.ts > "$out/bundle.log" 2>&1 || { cat "$out/bundle.log"; exit 1; }
printf '%s|%s|%s|%s|%s|%s|\n' this-job "$HOST_KIND" "${BASE:-}" "${VERSION:-}" "${EXTRA:-}" "$CASES" > "$out/matrix.txt"
bun scripts/e2e/lib/host-records-validate-selections.ts "$out/matrix.txt" > "$out/selections.log" 2>&1 || { cat "$out/selections.log"; exit 1; }
read -ra wanted <<< "$CASES"
grep -qE "^${#wanted[@]} schedules selected " "$out/selections.log" || { cat "$out/selections.log"; echo "Expected ${#wanted[@]} selected schedules"; exit 1; }
entries=(e2e/host-records-relay.ts)
for extra in agent pi-agent codex-hub row-freeze pi-older-build codex-container-stage codex-container-orchestrator codex-container-cuts pi-old-pod-stage pi-old-pod-controller pi-child-save-hold pi-thread-hold; do
  [ ! -f "scripts/e2e/lib/host-records-$extra.ts" ] || entries+=("e2e/lib/host-records-$extra.ts")
done
rc=0
(cd scripts && node --max-old-space-size=2048 ../node_modules/typescript/bin/tsc --noEmit --skipLibCheck --strict --exactOptionalPropertyTypes false --target esnext --module preserve --moduleResolution bundler --types bun --allowImportingTsExtensions "${entries[@]}") > "$out/types.log" 2>&1 || rc=$?
[ "$rc" -eq 0 ] || { cat "$out/types.log"; exit 1; }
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
grep -q 'host-records-driver-type-control.*TS2322' "$out/type-control.log" || { cat "$out/type-control.log"; exit 1; }
echo 'type negative control: expected incompatible assignment rejected'
[ -z "$(git status --porcelain -- scripts packages)" ] || { git status --porcelain -- scripts packages; echo 'Qualification changed the tested tree'; exit 1; }
python3 - "$out" "${#wanted[@]}" "${entries[@]}" <<'PY'
import hashlib, json, subprocess, sys
from pathlib import Path
out, selectors, entries = Path(sys.argv[1]), int(sys.argv[2]), sys.argv[3:]
paths = ['scripts/e2e/host-records-relay.ts', *sorted(map(str, Path('scripts/e2e/lib').glob('host-records*')))]
hooks = Path('packages/claude-envoy/codex/hooks/hooks.json')
if hooks.is_file():
    paths.append(str(hooks))
(out / 'qualification.json').write_text(json.dumps({
    'commit': subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip(),
    'bundle': 'pass', 'selectors': selectors, 'typeEntries': entries, 'driverTypeDiagnostics': 0,
    'typeNegativeControl': 'TS2322',
    'sources': {p: hashlib.sha256(Path(p).read_bytes()).hexdigest() for p in paths if Path(p).is_file()},
}, indent=2) + '\n')
PY
cat "$out/selections.log"
