#!/usr/bin/env bash
set -euo pipefail

fail() {
  echo "model-gateway-url: LEGION_E2E_MODEL_GATEWAY_URL $*" >&2
  exit 1
}

gateway=${LEGION_E2E_MODEL_GATEWAY_URL:-}
[ -n "$gateway" ] ||
  fail "is unset: set it to the model gateway's Anthropic endpoint, the anthropic provider's baseUrl in your own ~/.omp/agent/models.yml"
case "$gateway" in
*[!A-Za-z0-9:/._~-]*) fail "holds a character other than letters, digits and :/._~-" ;;
*:) fail "ends in a colon, which YAML reads as a mapping key" ;;
https://?*) ;;
*) fail "is not an https:// URL" ;;
esac
printf '%s\n' "$gateway"
