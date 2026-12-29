#!/usr/bin/env bash
set -euo pipefail
exec "$(cd "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/../../.." && pwd -P)/scripts/fronted-pack-skills.sh" "$@"
