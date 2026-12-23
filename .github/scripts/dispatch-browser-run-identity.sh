#!/usr/bin/env bash
set -euo pipefail

identity="${LEGION_BROWSER_IDENTITY_FILE:-${RUNNER_TEMP:-}/run-identity.env}"
if [ -n "$identity" ] && [ -f "$identity" ]; then
  while IFS='=' read -r name value; do
    case $name in
      GITHUB_RUN_ID | GITHUB_RUN_ATTEMPT | GITHUB_JOB | RUNNER_NAME | GITHUB_SHA) export "$name=$value" ;;
    esac
  done < "$identity"
fi
exec "$@"
