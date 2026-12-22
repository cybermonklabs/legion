#!/usr/bin/env bash
# Apply one patch from the root of the test's private workspace. TypeScript
# checks the patched program using its incremental record of the clean tree.
set -euo pipefail

[ "$#" -eq 1 ] || { echo "usage: check-planted-fault.sh <fault.patch>" >&2; exit 2; }
fault=$1
checkpoint=typecheck_app_checkpoint/app.tsbuildinfo
test -s "packages/dispatch/$checkpoint"
chmod u+w "packages/dispatch/$checkpoint"

if ! changed=$(LC_ALL=C patch --batch --forward --fuzz=0 -p1 < "$fault"); then
  printf '%s\n' "$changed"
  echo "planted fault $fault does not apply to this tree" >&2
  exit 1
fi
printf '%s\n' "$changed"

check_e2e=false
check_web_test=false
while IFS= read -r line; do
  case "$line" in
    "patching file packages/dispatch/e2e/"*.ts|"patching file packages/dispatch/e2e/"*.tsx)
      check_e2e=true
      ;;
    "patching file packages/dispatch/web/src/"*.ts|"patching file packages/dispatch/web/src/"*.tsx)
      case "/${line#patching file packages/dispatch/web/src/}" in
        */__tests__/*|*.test.ts|*.test.tsx) check_web_test=true ;;
      esac
      ;;
  esac
done <<< "$changed"

status=0
started=$SECONDS
echo "type-checking planted fault $fault"
if ! (cd packages/dispatch && bun x --bun tsc -p web/tsconfig.app.json --noEmit --tsBuildInfoFile "$checkpoint"); then
  echo "planted fault $fault leaves a tree the app program does not type-check" >&2
  status=1
fi
if "$check_e2e" || "$check_web_test"; then
  if ! (cd packages/dispatch && mv typecheck_declarations .tsbuild && chmod -R u+w .tsbuild); then
    echo "planted fault $fault could not prepare TypeScript declarations" >&2
    status=1
  else
    if "$check_web_test"; then
      echo "type-checking web test patch $fault"
      if ! (cd packages/dispatch && bun x --bun tsc -p web/tsconfig.test.json --noEmit); then
        echo "planted fault $fault leaves a tree the web test program does not type-check" >&2
        status=1
      fi
    fi
    if "$check_e2e"; then
      echo "type-checking e2e patch $fault"
      if ! (cd packages/dispatch && bun x --bun tsc -p e2e/tsconfig.json --noEmit); then
        echo "planted fault $fault leaves a tree the e2e program does not type-check" >&2
        status=1
      fi
    fi
  fi
fi
printf 'type-check of %s took %d s\n' "$fault" "$((SECONDS - started))"

patch --batch --reverse --fuzz=0 -p1 < "$fault" ||
  { echo "planted fault $fault applied but does not reverse" >&2; exit 1; }
if ((status != 0)); then exit "$status"; fi
echo "planted fault $fault applies, type-checks and reverses"
