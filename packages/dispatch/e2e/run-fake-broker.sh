#!/usr/bin/env bash
set -euo pipefail
broker_bin=""
if [ -n "${DISPATCH_E2E_BROKER_BIN_DIR:-}" ]; then
  broker_bin="$DISPATCH_E2E_BROKER_BIN_DIR/cipher-fake"
  [[ "$broker_bin" == /* ]] || broker_bin="$PWD/$broker_bin"
  if [ ! -x "$broker_bin" ]; then
    echo "run-fake-broker.sh: DISPATCH_E2E_BROKER_BIN_DIR=$DISPATCH_E2E_BROKER_BIN_DIR holds no executable cipher-fake" >&2
    exit 2
  fi
fi

cd "$(dirname "$0")/../../envoy"
if [ -z "$broker_bin" ]; then
  flock ./.cipher-fake-e2e.lock go build -o ./cipher-fake-e2e ./cmd/cipher-fake
  broker_bin=./cipher-fake-e2e
fi
exec "$broker_bin"
