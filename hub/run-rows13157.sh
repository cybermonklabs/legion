#!/bin/bash
# run-rows13157.sh <head> [<prev>]: the tester's e6cdd38d rows, spliced into a copy of the head's
# registration-retry.test.ts, run at <head> and with main d1915a4e's production files.
set -u
H=/legion/scratch/tmp/infra9352-tester/hub
P=$H/head13157/packages
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
HEAD=$1
PREV=${2:-}
MAIN=d1915a4eb8458c1b1530c965b74af921f317b907
R=$H/rows-${HEAD:0:8}${SUFFIX:-}; rm -rf "$R"; mkdir -p "$R"
PROD="pi-envoy/extensions/envoy.ts pi-envoy/src/registration-state.ts pi-envoy/src/role-topics.ts pi-envoy/src/subject-fates.ts envoy-client/src/relay-registration.ts envoy-client/src/consumer-delivery.ts"
set_code() { for f in $PROD; do git -C "$REPO" cat-file -e "$1:packages/$f" 2>/dev/null && git -C "$REPO" show "$1:packages/$f" > "$P/$f"; done; }
at_head() { for f in $PROD pi-envoy/extensions/registration-retry.test.ts; do git -C "$REPO" show "$HEAD:packages/$f" | cmp -s - "$P/$f" || return 1; done; }
for f in $(git -C "$REPO" diff --name-only "$MAIN" "$HEAD" -- packages/pi-envoy packages/envoy-client packages/pi-shared packages/contracts packages/test-fixtures); do
  [ -e "$REPO/.git" ] || true
  git -C "$REPO" show "$HEAD:$f" > "$H/head13157/$f" 2>/dev/null || rm -f "$H/head13157/$f"
done
set_code "$HEAD"
at_head || { echo "tree not at head" > "$R/results.txt"; exit 1; }
python3 - "$P/pi-envoy/extensions/registration-retry.test.ts" "$H/tester-rows-13157.ts" "$P/pi-envoy/extensions/tester-registration-retry.test.ts" <<'PY'
import sys
src, rows, out = (open(sys.argv[1]).read(), open(sys.argv[2]).read(), sys.argv[3])
end = "\n  });\n});\n"
assert src.endswith(end), "the file no longer ends with its describe's close"
open(out, "w").write(src[: -len(end)] + "\n" + rows + end)
PY
run() {
  (cd "$P/pi-envoy" && timeout 900 bun test --timeout 50000 --reporter=junit --reporter-outfile="$R/$1.xml" extensions/tester-registration-retry.test.ts -t "${FILTER:-tester [0-9]}") > "$R/$1.log" 2>&1
  echo "$1 exit=$? $(date -u +%T)" >> "$R/results.txt"
}
run head
if [ -n "$PREV" ]; then set_code "$PREV"; run prev; fi
set_code "$MAIN"; run main
set_code "$HEAD"; at_head && echo "production files back at the head" >> "$R/results.txt"
rm -f "$P/pi-envoy/extensions/tester-registration-retry.test.ts"
grep -h 'TESTER-ROW' "$R/head.log" | sed 's/^/head /' >> "$R/results.txt"
[ -n "$PREV" ] && grep -h 'TESTER-ROW' "$R/prev.log" | sed 's/^/prev /' >> "$R/results.txt"
grep -h 'TESTER-ROW' "$R/main.log" | sed 's/^/main /' >> "$R/results.txt"
