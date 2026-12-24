#!/usr/bin/env bash
set -euo pipefail
readme=packages/envoy/cmd/dispatch/README.md
status=0
for f in packages/envoy/internal/dispatch/store/migrations/*.up.sql; do
  name=$(basename "$f")
  grep -qF "$name" "$readme" || { echo "README names no $name"; status=1; }
done
exit "$status"
