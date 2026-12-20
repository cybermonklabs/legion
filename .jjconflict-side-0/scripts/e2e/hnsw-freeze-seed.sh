#!/usr/bin/env bash
# cf-seed: the unmodified --scale 1 corpus, completed persisted fills, head and main controls.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
exec bash "$root/scripts/e2e/lib/hnsw-freeze.sh" seed "$@"
