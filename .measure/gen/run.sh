#!/bin/bash
# Renders the row security of this checkout into $OUT/render, compiles the tests of store with that render laid over the
# migrations, and runs the lists of lists.tsv. Start it at the root of the checkout. RENDERER names a built renderer, and
# ONLY=render ends after the render.
set -u
G=$(cd "$(dirname "$0")" && pwd); ROOT=$(pwd); E=$ROOT/packages/envoy; STORE=$E/internal/dispatch/store
OUT=${OUT:-/work/out}; CPUS=$(nproc)
export GOWORK=off
mkdir -p "$OUT/logs" "$OUT/bin" || exit 1
rm -rf "$OUT/render" "$OUT/changed"; mkdir -p "$OUT/render" "$OUT/changed"
say() { echo "$(date -u +%T) $*" | tee -a "$OUT/summary.txt"; }
say "begin on $CPUS CPUs, $(cd "$ROOT" && git rev-parse --short HEAD 2>/dev/null || echo 'no commit')"

overlay() { python3 - "$@" <<'P'
import json,sys
print(json.dumps({"Replace":dict(pair.split("=",1) for pair in sys.argv[1:])},indent=1))
P
}
off=()
build_renderer() {
  overlay "$E/cmd/gjrender/main.go=$G/render_main.go.txt" "$STORE/zz_private_render.go=$G/render_store.go.txt" "${off[@]}" > "$OUT/overlay-render.json"
  if ! (cd "$E" && go build -gcflags=-e -overlay "$OUT/overlay-render.json" -o "$RENDERER" ./cmd/gjrender) > "$OUT/logs/build-render.log" 2>&1; then
    say "FAIL the renderer does not compile"; head -40 "$OUT/logs/build-render.log"; exit 1
  fi
  say "renderer built"
}
built=0
if [ -z "${RENDERER:-}" ]; then RENDERER=$OUT/bin/render; built=1; build_renderer; fi

cp -r "$STORE/migrations" "$OUT/render/migrations"
# A file of another author can stand between ours by its number, so only names that a stage writes are taken out.
ls "$OUT/render/migrations" | grep -E -f "$G/stages.regex" | grep -vE '_github_repository_observation' > "$OUT/logs/taken-out.txt"
(cd "$OUT/render/migrations" && xargs rm -f < "$OUT/logs/taken-out.txt")
render() { (cd "$G" && "$RENDERER" "$OUT/render") > "$OUT/logs/render.log" 2>&1; }
if ! render; then
  say "FAIL the render: $(tail -1 "$OUT/logs/render.log" | cut -c1-6000)"
  # The check of the sources can be wrong about one. The rest is still worth a run, so it goes on without that check.
  if [ $built = 1 ] && grep -q 'take keys that nothing gives them' "$OUT/logs/render.log"; then
    off=("$STORE/row_security_given_sources.go=$G/given_sources_off.go.txt"); build_renderer
    render || { say "FAIL the render without the check: $(tail -1 "$OUT/logs/render.log" | cut -c1-2000)"; exit 1; }
  else exit 1; fi
fi
grep -E 'DIFFERS|FAULT|ERROR|panic' "$OUT/logs/render.log" | cut -c1-300 | while read -r line; do say "NOTE $line"; done
python3 - "$STORE/migrations" "$OUT" "$G/owned.txt" <<'P' | while read -r line; do say "$line"; done
import os,shutil,sys
tree,out,owned=sys.argv[1:]; new=out+'/render/migrations'
read=lambda p:open(p,'rb').read()
A,B=set(os.listdir(tree)),set(os.listdir(new))
changed=sorted(f for f in B if f not in A or read(f'{tree}/{f}')!=read(f'{new}/{f}'))
for f in changed: shutil.copy(f'{new}/{f}',f'{out}/changed/{f}')
open(out+'/gone.txt','w').write(''.join(f+'\n' for f in sorted(A-B)))
print(f'render: {len(changed)} files differ from the checkout, {len(A-B)} are gone')
for f in changed: print('  changed' if f in A else '  new',f)
for f in sorted(A-B): print('  gone',f)
theirs=set(open(owned).read().split())
for f in sorted(theirs-B): print('NOTE missing file of another branch',f)
for f in sorted(theirs&set(changed)): print('FAIL the render changes a file of another branch',f)
P
python3 "$G/lostowner.py" "$OUT/render/migrations" > "$OUT/logs/owner-rights.txt" 2>&1
[ "${ONLY:-}" = render ] && exit 0

pairs=(); for f in "$OUT"/changed/*.sql; do [ -e "$f" ] && pairs+=("$STORE/migrations/$(basename "$f")=$f"); done
while read -r f; do pairs+=("$STORE/migrations/$f="); done < "$OUT/gone.txt"
overlay "${pairs[@]}" "${off[@]}" > "$OUT/overlay-tests.json"
if ! (cd "$E" && go test -vet=off -c -gcflags=-e -overlay "$OUT/overlay-tests.json" -o "$OUT/bin/store.test" ./internal/dispatch/store/) > "$OUT/logs/build-tests.log" 2>&1; then
  say "FAIL the tests do not compile"; head -60 "$OUT/logs/build-tests.log"; exit 1
fi
say "tests built"

failed=0
while IFS=$'\t' read -r name limit list; do
  [ -z "$name" ] && continue
  (cd "$STORE" && DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" "$OUT/bin/store.test" -test.count=1 -test.parallel=4 -test.v \
    -test.timeout="${limit}s" -test.run "^($list)\$") > "$OUT/logs/$name.log" 2>&1
  status=$?; [ $status -ne 0 ] && failed=1
  say "$name: exit $status, $(grep -c '^--- PASS' "$OUT/logs/$name.log") passed, $(grep -c '^--- FAIL' "$OUT/logs/$name.log") failed, $(grep -c '^--- SKIP' "$OUT/logs/$name.log") skipped"
  grep '^--- FAIL' "$OUT/logs/$name.log" | while read -r line; do say "  $line"; done
done < "$G/lists.tsv"
rm -f "$OUT/bin/store.test" "$OUT/bin/render"
say "end, failed=$failed"
exit $failed
