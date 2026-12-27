#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd -P)
exec python3 "$here/single-node-lifecycle.py" "$@"
