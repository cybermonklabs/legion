#!/bin/bash
# run-rows-9fa7.sh: the tester's rows (hub/tester-rows-13157.ts) spliced into a copy of 9fa77274's
# registration-retry.test.ts, run at the head and with main a1e28d8b's envoy.ts.
set -u
H=/legion/scratch/tmp/infra9352-tester/hub
P=$H/head9fa7/packages
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
HEAD=9fa77274b39054508b02f5432ed91d433884de53
MAIN=a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7
F=pi-envoy/extensions/envoy.ts
R=$H/rows-9fa77274; rm -rf "$R"; mkdir -p "$R"
set_code() { git -C "$REPO" show "$1:packages/$F" > "$P/$F"; }
at_head() { git -C "$REPO" show "$HEAD:packages/$F" | cmp -s - "$P/$F"; }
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
set_code "$MAIN"; run main
set_code "$HEAD"; at_head && echo "envoy.ts back at the head" >> "$R/results.txt"
rm -f "$P/pi-envoy/extensions/tester-registration-retry.test.ts"
grep -h 'TESTER-ROW' "$R/head.log" | sed 's/^/head /' >> "$R/results.txt"
grep -h 'TESTER-ROW' "$R/main.log" | sed 's/^/main /' >> "$R/results.txt"
