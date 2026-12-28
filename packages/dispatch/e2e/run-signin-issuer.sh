#!/usr/bin/env bash
set -euo pipefail
: "${DISPATCH_E2E_SIGNIN_AS:?DISPATCH_E2E_SIGNIN_AS must name the person the dev OIDC issuer signs in}"
: "${DISPATCH_E2E_SIGNIN_CLIENT_ID:?DISPATCH_E2E_SIGNIN_CLIENT_ID must name the Dispatch client at the dev OIDC issuer}"
: "${DISPATCH_E2E_SIGNIN_CLIENT_SECRET:?DISPATCH_E2E_SIGNIN_CLIENT_SECRET must give the secret of that client}"
: "${DISPATCH_E2E_SIGNIN_GROUP:?DISPATCH_E2E_SIGNIN_GROUP must name the sign-in pool group the Dispatch servers admit}"
if [ -n "${DISPATCH_E2E_SIGNIN_ISSUER_PORT:-}" ]; then
  echo "run-signin-issuer.sh: the dev OIDC issuer serves on a port the OS chooses; unset DISPATCH_E2E_SIGNIN_ISSUER_PORT" >&2
  exit 2
fi
secret="$DISPATCH_E2E_SIGNIN_CLIENT_SECRET"
client_id="$DISPATCH_E2E_SIGNIN_CLIENT_ID"
person="$DISPATCH_E2E_SIGNIN_AS"
group="$DISPATCH_E2E_SIGNIN_GROUP"
callback="${DISPATCH_E2E_SIGNIN_CALLBACK:-http://127.0.0.1/auth/callback}"
unset DISPATCH_E2E_SIGNIN_CLIENT_SECRET
issuer_bin="${DISPATCH_E2E_ISSUER_BIN:-}"
if [ -n "$issuer_bin" ]; then
  [[ "$issuer_bin" == /* ]] || issuer_bin="$PWD/$issuer_bin"
  if [ ! -x "$issuer_bin" ]; then
    echo "run-signin-issuer.sh: DISPATCH_E2E_ISSUER_BIN=$DISPATCH_E2E_ISSUER_BIN is not an executable file" >&2
    exit 2
  fi
fi

cd "$(dirname "$0")/../../envoy"
if [ -z "$issuer_bin" ]; then
  flock ./.dev-oidc-issuer-e2e.lock go build -o ./dev-oidc-issuer-e2e ./cmd/dev-oidc-issuer
  issuer_bin=./dev-oidc-issuer-e2e
fi
exec "$issuer_bin" \
  --code-flow "$client_id="<(printf '%s' "$secret")"=$callback" \
  --sign-in-as "$person" \
  --sign-in-group "$group"
