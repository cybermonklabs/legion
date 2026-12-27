#!/bin/bash
set -euo pipefail

cd "$(dirname "$0")/.."
export ENVOY_IMAGE_TAG="${ENVOY_IMAGE_TAG:-local}"
# shellcheck source=SCRIPTDIR/compose-refusal.sh
. scripts/compose-refusal.sh
if ! docker compose version >/dev/null 2>&1; then
  echo "up-dispatch.sh: docker compose cannot run (docker compose version failed); it is needed to start Dispatch, and to read its settings" >&2
  exit 1
fi
if ! command -v python3 >/dev/null; then
  echo "up-dispatch.sh: python3 is not on PATH; it reads Dispatch's settings from docker compose config" >&2
  exit 1
fi
err_file=$(mktemp)
status=0
answer=$(docker compose -f compose/dispatch.compose.yml config --format json 2>"$err_file") || status=$?
if ((status != 0)); then
  reason=$(compose_refusal "$err_file" "$status" "docker compose -f compose/dispatch.compose.yml config")
  rm -f "$err_file"
  echo "up-dispatch.sh: Compose refused compose/dispatch.compose.yml (in $PWD): $reason" >&2
  exit 1
fi
rm -f "$err_file"
read -r identity token_dir installation < <(python3 -c '
import json, sys
try:
    environment = json.load(sys.stdin)["services"]["dispatch"].get("environment") or {}
except (ValueError, KeyError, TypeError, AttributeError):
    sys.exit(2)
print("set" if environment.get("ENVOY_ACCOUNT_GOOGLE_AUDIENCE") or environment.get("ENVOY_ACCOUNT_TOKEN_FILE") or environment.get("ENVOY_ACCOUNT_TOKEN_DIR") else "unset",
    "set" if environment.get("NATS_SERVICE_TOKEN_FILE") or environment.get("ENVOY_ACCOUNT_TOKEN_DIR") else "unset",
    "set" if environment.get("ENVOY_INSTALLATION_STATE") else "unset")
' <<<"$answer" || echo failed)
if [[ "$identity" == failed ]]; then
  echo "up-dispatch.sh: could not read the dispatch service's environment from docker compose config" >&2
  exit 1
fi
if [[ "$installation" == set ]]; then
  echo "up-dispatch.sh: the env file beside compose/dispatch.compose.yml sets ENVOY_INSTALLATION_STATE: this Dispatch belongs to an installation, and only that installation's single-node.sh starts it" >&2
  exit 1
fi
if [[ "$identity" != set ]]; then
  echo "up-dispatch.sh: Compose resolves no ENVOY_ACCOUNT_GOOGLE_AUDIENCE, ENVOY_ACCOUNT_TOKEN_DIR or ENVOY_ACCOUNT_TOKEN_FILE, and Dispatch refuses to start without its identity at the Envoy listener; set one in the env file beside compose/dispatch.compose.yml (see deploy/README.md, \"Dispatch's identity at the Envoy listener\")" >&2
  exit 1
fi
if [[ "$token_dir" == set ]]; then
  refusal=$(dispatch_token_refusal <<<"$answer")
  if [[ -n "$refusal" ]]; then
    echo "up-dispatch.sh: $refusal" >&2
    exit 1
  fi
fi
docker compose -f compose/dispatch.compose.yml up -d --build
