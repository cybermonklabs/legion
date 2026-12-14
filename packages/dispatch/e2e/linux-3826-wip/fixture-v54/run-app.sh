#!/usr/bin/env bash
# Every row and every control runs, whatever an earlier step gave; the exit names each failed step.
ROOT="$PWD"
INPUT=/work/native-edge
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
export DISPATCH_E2E_PROCESSES=2
export DISPATCH_E2E_RUM_FIXTURE=1
export INBOX_OPEN_FORCED=on
export FORCED_ITERATIONS="${FORCED_ITERATIONS:-3}"
POSITIVE_ROWS=(
  none
  visible-image-offscreen-text visible-image-scroll-back
  staged-selection-in-paragraph staged-focused-caret
  visible-b-after-scroll visible-b-after-resize visible-b-after-fade image-b-after-load
  no-target-b-after-scroll release-selection release-focus clipped-release
)
STAGED_ROWS=(staged-selection-in-paragraph staged-focused-caret)
# The React-owned holders' rows: a picture refreshed while no open waits, and a decision reopened
# A->B->A in one document with its card and footer kept.
HOLDER_ROWS=(picture-refresh-no-open decision-reopen-still-mounted)
grep_of() {
  local IFS='|'
  printf 'under (%s)$' "$*"
}
failed=()
step() {
  local name=$1
  shift
  "$@"
  local result=$?
  printf 'step %s: exit %s\n' "$name" "$result"
  [[ "$result" -eq 0 ]] || failed+=("$name")
}
playwright() {
  bunx playwright test --config=e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output="/work/out/$1" --grep "$2" e2e/inbox-open-forced.multiprocess.e2e.ts
}
# A removal control must fail the row's positive assertion; its records are then checked as a control.
control() {
  local name=$1 grep=$2
  FORCED_ITERATIONS=1 playwright "$name" "$grep"
  local result=$?
  if [[ "$result" -eq 0 ]]; then
    printf '%s control unexpectedly passed\n' "$name"
    return 1
  fi
  printf '%s control failed its positive assertion as required: exit %s\n' "$name" "$result"
}

mkdir -p /work/out
git -C "$ROOT" rev-parse HEAD | tee /work/out/product-head.txt
cp "$INPUT/packages/dispatch/e2e/inbox-open-forced.multiprocess.e2e.ts" "$ROOT/packages/dispatch/e2e/inbox-open-forced.multiprocess.e2e.ts" || exit "$?"
git -C "$ROOT" apply "$INPUT/overlay.patch" || exit "$?"
cp "$INPUT/overlay.patch" /work/out/ || exit "$?"
sha256sum "$INPUT/overlay.patch" "$INPUT/layout-removal.patch" "$INPUT/eligibility.patch" "$INPUT/check.ts" "$INPUT/packages/dispatch/e2e/inbox-open-forced.multiprocess.e2e.ts" | tee /work/out/inputs.sha256
bun install --frozen-lockfile || exit "$?"
cd "$ROOT/packages/dispatch" || exit "$?"
bun run build:contracts || exit "$?"
bun run build:web || exit "$?"

step positive playwright positive "$(grep_of "${POSITIVE_ROWS[@]}")"
step positive-check bun "$INPUT/check.ts" /work/out/positive native "${POSITIVE_ROWS[@]}"
# The holder rule must refuse a stale tag's paint and another element's paint, and each holder
# row's check must refuse a changed node, a tag written with no open waiting and a stale entry.
step holder-control bun "$INPUT/check.ts" --self-test
step holder playwright holder "$(grep_of "${HOLDER_ROWS[@]}")"
step holder-check bun "$INPUT/check.ts" /work/out/holder native "${HOLDER_ROWS[@]}"
step excluded playwright excluded 'under staged-excluded-layout-control$'
step excluded-check bun "$INPUT/check.ts" /work/out/excluded excluded staged-excluded-layout-control

git -C "$ROOT" apply "$INPUT/layout-removal.patch" || exit "$?"
bun run build:web || exit "$?"
step layout-removal control layout-removal "$(grep_of "${STAGED_ROWS[@]}")"
step layout-removal-check bun "$INPUT/check.ts" /work/out/layout-removal layout-removal "${STAGED_ROWS[@]}"
git -C "$ROOT" apply -R "$INPUT/layout-removal.patch" || exit "$?"

git -C "$ROOT" apply "$INPUT/eligibility.patch" || exit "$?"
bun run build:web || exit "$?"
step eligibility control eligibility 'under none$'
step eligibility-check bun "$INPUT/check.ts" /work/out/eligibility estimate none

if [[ "${#failed[@]}" -gt 0 ]]; then
  printf 'failed steps: %s\n' "${failed[*]}"
  exit 1
fi
printf '%s\n' 'every row and control gave its required result'
