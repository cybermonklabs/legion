#!/usr/bin/env bash
# CONTROL_EVIDENCE_ROOT/bep.json is the completed positive invocation's BEP, not a fixture.
set -euo pipefail
: "${CONTROL_EVIDENCE_ROOT:?set CONTROL_EVIDENCE_ROOT to the completed run directory}"
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
exec python3 "$script_dir/server_stop.py"
