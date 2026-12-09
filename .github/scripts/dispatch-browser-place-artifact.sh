#!/usr/bin/env bash
# Place the completed contracts or dashboard download without mixing existing outputs.
# Run from the repository root: dispatch-browser-place-artifact.sh <contracts|dashboard> <1|2>
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo 'usage: dispatch-browser-place-artifact.sh <contracts|dashboard> <1|2>' >&2
  exit 1
fi
kind=$1
attempt=$2
case "$attempt" in
  1|2) ;;
  *)
    echo '::error::artifact attempt must be 1 or 2' >&2
    exit 1
    ;;
esac

case "$kind" in
  contracts)
    from=packages/contracts/out/dispatch-e2e-contracts-$attempt
    if [ -e packages/contracts/dist ] || [ -e packages/contracts/generated ]; then
      echo "::error::contract outputs exist before $from is placed there"
      exit 1
    fi
    tar -xf "$from/dispatch-contracts.tar" -C packages/contracts
    ;;
  dashboard)
    from=packages/dispatch/out/dispatch-e2e-dashboard-$attempt
    if [ -e packages/dispatch/web/dist ]; then
      echo "::error::packages/dispatch/web/dist exists before $from is placed there"
      exit 1
    fi
    mv "$from" packages/dispatch/web/dist
    ;;
  *)
    echo '::error::artifact kind must be contracts or dashboard' >&2
    exit 1
    ;;
esac
