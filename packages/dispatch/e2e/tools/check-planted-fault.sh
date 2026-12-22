#!/usr/bin/env bash
# Apply one patch from the root of the test's private workspace. TypeScript
# checks the patched program using its incremental record of the clean tree.
set -euo pipefail

[ "$#" -eq 1 ] || { echo "usage: check-planted-fault.sh <fault.patch>" >&2; exit 2; }
fault=$1
checkpoint=typecheck_app_checkpoint/app.tsbuildinfo
test -s "packages/dispatch/$checkpoint"
chmod u+w "packages/dispatch/$checkpoint"

patch --batch --forward --fuzz=0 -p1 < "$fault" ||
  { echo "planted fault $fault does not apply to this tree" >&2; exit 1; }

status=0
started=$SECONDS
echo "type-checking planted fault $fault"
(cd packages/dispatch && bun x --bun tsc -p web/tsconfig.app.json --noEmit --tsBuildInfoFile "$checkpoint") || status=$?
printf 'type-check of %s took %d s\n' "$fault" "$((SECONDS - started))"

patch --batch --reverse --fuzz=0 -p1 < "$fault" ||
  { echo "planted fault $fault applied but does not reverse" >&2; exit 1; }
if ((status != 0)); then
  echo "planted fault $fault leaves a tree the app program does not type-check" >&2
  exit 1
fi
echo "planted fault $fault applies, type-checks and reverses"
