#!/usr/bin/env bash
set -euo pipefail

log=${1:?usage: check.sh <inner log> <inner args>...}
grep -Fqx 'declared tool and user env reached the inner' "$log" || {
  echo "check.sh: the inner log lacks the declared-tool proof line" >&2
  exit 1
}
