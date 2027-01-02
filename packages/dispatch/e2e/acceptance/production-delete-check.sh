#!/usr/bin/env bash
set +x
set -euo pipefail
umask 077

case ${DISPATCH_CHECK_MODE-deployment} in
  deployment|test) ;;
  *) printf 'Invalid scenario mode.\n' >&2; exit 2 ;;
esac

if [[ $# != 0 || ${DISPATCH_CHECK_DIR:-} != /* || ! -d $DISPATCH_CHECK_DIR || -L $DISPATCH_CHECK_DIR || ! -O $DISPATCH_CHECK_DIR ]]; then
  printf 'Use a new, private, absolute DISPATCH_CHECK_DIR owned by this user.\n' >&2
  exit 2
fi
case $(stat -c '%a' -- "$DISPATCH_CHECK_DIR") in
  700) ;;
  *) printf 'Give DISPATCH_CHECK_DIR mode 700.\n' >&2; exit 2 ;;
esac
for result in scenario.json scenario-error.txt playwright; do
  if [[ -e $DISPATCH_CHECK_DIR/$result || -L $DISPATCH_CHECK_DIR/$result ]]; then
    printf 'DISPATCH_CHECK_DIR already contains scenario output; use a new directory.\n' >&2
    exit 2
  fi
done

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
source e2e/acceptance/production-process-env.sh
browser_env=()
base_process_env browser_env
production_session_env browser_env
production_route_env browser_env
append_process_env browser_env DISPATCH_CHECK_PROJECT \
  DISPATCH_CHECK_CONTROL DISPATCH_CHECK_TEST_COMPACTION DISPATCH_CHECK_CHROMIUM_EXECUTABLE \
  DISPATCH_CHECK_S1_TAG DISPATCH_CHECK_S1_DIGEST DISPATCH_CHECK_S2_TAG DISPATCH_CHECK_S2_DIGEST \
  DISPATCH_CHECK_S2_COMMIT DISPATCH_CHECK_S2_MERGE_COMMIT DISPATCH_CHECK_SERVED_COMMIT DISPATCH_CHECK_SERVED_DIGEST \
  KUBECONFIG CLOUDSDK_CONFIG CLOUDSDK_CORE_PROJECT GOOGLE_APPLICATION_CREDENTIALS \
  GIT_DIR GIT_WORK_TREE GIT_CONFIG_GLOBAL GIT_CONFIG_NOSYSTEM \
  DISPATCH_E2E_PORT DISPATCH_E2E_REUSE_SERVERS DEV_SIGNIN_LOGIN \
  COMMAND_ONE_FIXTURE FIXTURE_BUN FIXTURE_TEST \
  PLAYWRIGHT_BROWSERS_PATH PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS CI
if [[ ${DISPATCH_CHECK_MODE:-deployment} == test ]]; then
  if [[ -v DISPATCH_CHECK_DATABASE_URL ]]; then browser_env+=("DISPATCH_CHECK_DATABASE_URL=$DISPATCH_CHECK_DATABASE_URL"); fi
  if [[ -v DATABASE_URL ]]; then browser_env+=("DATABASE_URL=$DATABASE_URL"); fi
else
  if [[ -v DISPATCH_CHECK_BEARER ]]; then browser_env+=("DISPATCH_CHECK_BEARER=$DISPATCH_CHECK_BEARER"); fi
  if [[ -v DISPATCH_CHECK_DATABASE_URL ]]; then browser_env+=(DISPATCH_CHECK_DATABASE_URL=); fi
fi
if ! env -i "${browser_env[@]}" PLAYWRIGHT_BASE_URL="${DISPATCH_URL:-}" \
  bun --no-env-file --bun run playwright test --config e2e/acceptance/production-delete-check.config.ts >/dev/null 2>&1; then
  if [[ -s $DISPATCH_CHECK_DIR/scenario-error.txt ]]; then
    cat -- "$DISPATCH_CHECK_DIR/scenario-error.txt" >&2
  else
    printf 'No scenario record: Playwright did not finish. Check the installed workspace dependencies and Chromium.\n' >&2
  fi
  exit 2
fi
if [[ ! -s $DISPATCH_CHECK_DIR/scenario.json ]]; then
  printf 'No scenario record: Playwright wrote no scenario.json.\n' >&2
  exit 2
fi
printf 'Storage read pending: %s\n' "$DISPATCH_CHECK_DIR/scenario.json"
exit 4
