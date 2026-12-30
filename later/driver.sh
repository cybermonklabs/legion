#!/usr/bin/env bash
set -euo pipefail
T=/legion/scratch/tmp/tester
W=/legion/workspaces/cybermonklabs/legion/infra-8612
D=/legion/scratch/tmp/infra8612.qSP3vY/merge
L=scripts/e2e/lib
P=$(git -C "$W" rev-parse "$1^{commit}")
X=$(mktemp -d "$T/later/tree.XXXXXX")
trap 'rm -rf "$X" "$X.index" "$X.files"' EXIT
git -C "$W" archive "$P" scripts packages/envoy-client packages/dispatch/e2e packages/contracts packages/pi-shared packages/pi-envoy packages/claude-envoy packages/daemon/docker .omp-pin package.json | tar -x -C "$X"
python3 "$T/later/compose-driver.py" --repo "$W" --product "$P" --patch "$T/later/driver-overlay.patch" --dest "$X"
python3 "$T/later/integrate-fixtures.py" "$X"
python3 "$T/later/pi-child-save-wire.py" register "$X/$L"
python3 "$T/later/pi-deadline-edge-wire.py" register "$X/$L"
python3 "$T/later/pi-takeover-regressions-wire.py" register "$X/$L"
python3 "$T/later/pi-own-picture-stop-wire.py" register "$X/$L"
python3 "$T/later/pi-accepted-upgrade-wire.py" register "$X/$L"
python3 "$T/later/pi-late-card-cut-wire.py" register "$X/$L"
python3 "$T/later/claude-accepted-before-note-wire.py" register "$X/$L"
python3 "$T/later/codex-fork-topics-wire.py" "$X/$L"
python3 "$T/later/claude-fork-topics-wire.py" "$X/$L"
python3 "$T/later/codex-lost-lane-wire.py" "$X"
python3 "$T/later/codex-torn-sent-wire.py" wire "$X/$L"
python3 "$T/later/codex-role-new-wire.py" wire "$X/$L"
python3 "$T/later/claude-main-stop-wire.py" "$X/$L"
python3 "$T/later/pi-old-pod-wire.py" "$X/$L"
if [ "${TESTER_BIND_DECLARED_HOOKS:-0}" = 1 ]; then
  python3 "$T/later/resume-hook-binding-wire.py" "$X/$L"
fi
if [ "${TESTER_LOADED_ROLE_RESUME:-0}" = 1 ]; then
  [ "${TESTER_BIND_DECLARED_HOOKS:-0}" = 1 ] || { echo "REFUSED loaded-role-resume requires native declared-hook binding"; exit 1; }
  python3 "$T/later/codex-role-resume-wire.py" "$X/$L"
fi
bash -n "$X/$L/host-records-stack.sh"
if [ "${TESTER_DEFER_QUALIFICATION:-0}" = 1 ]; then
  echo "Driver composition only; bundle, selections and types MUST qualify on the runner before any host starts"
else
ln -s $D/node_modules $X/node_modules; for p in $X/packages/*; do [ -d "$D/packages/${p##*/}/node_modules" ] && [ ! -e "$p/node_modules" ] && ln -s "$D/packages/${p##*/}/node_modules" "$p/node_modules"; done; [ -e $D/scripts/node_modules ] && ln -s $D/scripts/node_modules $X/scripts/node_modules
echo "qualifying driver bundle"
bun build --target=bun --packages=external --outdir="$X/out" "$X/scripts/e2e/host-records-relay.ts" > "$X/log" 2>&1 || { cat "$X/log"; exit 1; }
echo "qualifying all matrix selections in one process"
(cd "$X" && bun "$L/host-records-validate-selections.ts" "$2")
echo "qualifying driver types"
[ -z "${TYPE_CONTROL:-}" ] || echo 'export const typeControl: number = "not a number";' >> $X/$L/host-records-command-delay.ts
entries=(e2e/host-records-relay.ts)
for extra in host-records-agent.ts host-records-pi-agent.ts host-records-codex-hub.ts host-records-row-freeze.ts host-records-pi-older-build.ts host-records-codex-container-stage.ts host-records-codex-container-orchestrator.ts host-records-codex-container-cuts.ts host-records-pi-old-pod-stage.ts host-records-pi-old-pod-controller.ts host-records-pi-child-save-hold.ts; do
  [ ! -f "$X/$L/$extra" ] || entries+=("e2e/lib/$extra")
done
rc=0; (cd $X/scripts && node --max-old-space-size=1536 $D/node_modules/typescript/bin/tsc --noEmit --skipLibCheck --strict --exactOptionalPropertyTypes false --target esnext --module preserve --moduleResolution bundler --types bun --allowImportingTsExtensions "${entries[@]}") > "$X/types.log" 2>&1 || rc=$?
echo "tsc ended with $rc, $(grep -c 'error TS' "$X/types.log" || true) errors in all files"; [ "$rc" -eq 0 ] || { cat "$X/types.log"; exit 1; }
python3 - "$X/types.log" <<'TYPES'
import sys
lines = [line for line in open(sys.argv[1]) if line.startswith('e2e/lib/host-records')]
print(''.join(lines), end='')
if lines:
    raise SystemExit(1)
print("driver types: no diagnostics")
TYPES
fi
export GIT_INDEX_FILE=$X.index; rm -f $GIT_INDEX_FILE; git -C $W read-tree $P
(cd $X && find scripts/e2e \( -name 'host-records*' -o -path '*/host-records-claude/*' -o -name codex-new-pod.sh -o -name codex-container.Dockerfile -o -name main-claude-compatibility.sh -o -name 'pi-old-pod-*' \) -type f | sort) > $X.files
paste <(while read -r f; do [ -x "$X/$f" ] && echo 100755 || echo 100644; done < $X.files) <(sed "s#^#$X/#" $X.files | git -C $W hash-object -w --stdin-paths) $X.files | awk -F'\t' '{print $1" "$2"\t"$3}' | git -C $W update-index --index-info
C=$(git -C $W commit-tree "$(git -C $W write-tree)" -p $P -m "scratch: driver with the later copies (INFRA-8612 tester)"$'\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d')
rm -f $GIT_INDEX_FILE; echo "driver $C"; echo $C > ${3:-$T/later/driver.commit}
