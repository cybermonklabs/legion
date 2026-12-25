#!/usr/bin/env bash
set +x
set -euo pipefail
umask 077

if [[ $# != 0 || ${DISPATCH_CHECK_DIR:-} != /* || ! -d $DISPATCH_CHECK_DIR || -L $DISPATCH_CHECK_DIR || ! -O $DISPATCH_CHECK_DIR ]]; then
  printf 'Use a new, private, absolute DISPATCH_CHECK_DIR owned by this user.\n' >&2
  exit 2
fi
case $(stat -c '%a' -- "$DISPATCH_CHECK_DIR") in
  700) ;;
  *) printf 'Give DISPATCH_CHECK_DIR mode 700.\n' >&2; exit 2 ;;
esac
for result in scenario.json staging-smoke.json scenario-error.txt playwright; do
  if [[ -e $DISPATCH_CHECK_DIR/$result || -L $DISPATCH_CHECK_DIR/$result ]]; then
    printf 'DISPATCH_CHECK_DIR already contains scenario output; use a new directory.\n' >&2
    exit 2
  fi
done

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
unset DEBUG DEBUG_FILE NODE_DEBUG NODE_DEBUG_NATIVE PWDEBUG PW_TEST_HTML_REPORT_OPEN
if ! PLAYWRIGHT_BASE_URL="${DISPATCH_URL:-}" \
  bun --no-env-file --bun run playwright test --config e2e/acceptance/production-delete-check.config.ts >/dev/null 2>&1; then
  if [[ -s $DISPATCH_CHECK_DIR/scenario-error.txt ]]; then
    cat -- "$DISPATCH_CHECK_DIR/scenario-error.txt" >&2
  else
    printf 'No scenario record: Playwright did not finish. Check the installed workspace dependencies and Chromium.\n' >&2
  fi
  exit 2
fi
if [[ ${DISPATCH_CHECK_MODE:-} == staging ]]; then
  if [[ ! -s $DISPATCH_CHECK_DIR/staging-smoke.json ]]; then
    printf 'No staging smoke record: Playwright wrote no staging-smoke.json.\n' >&2
    exit 2
  fi
  printf 'Staging smoke passed: %s\n' "$DISPATCH_CHECK_DIR/staging-smoke.json"
  exit 0
fi
if [[ ! -s $DISPATCH_CHECK_DIR/scenario.json ]]; then
  printf 'No scenario record: Playwright wrote no scenario.json.\n' >&2
  exit 2
fi
printf 'Storage read pending: %s\n' "$DISPATCH_CHECK_DIR/scenario.json"
exit 4
