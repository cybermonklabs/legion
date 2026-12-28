#!/usr/bin/env bash
set -euo pipefail
# Delegate to the shared fronted-pack-skills.sh (reads plugin name from package.json).
exec "$(cd "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/../../.." && pwd -P)/scripts/fronted-pack-skills.sh" "$@"
