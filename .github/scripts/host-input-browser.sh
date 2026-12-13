#!/usr/bin/env bash
set -euo pipefail

if [ "${1:-}" = finalize ]; then
  if [ "$#" -ne 4 ] || [ -z "$3" ] || [ -z "$4" ]; then
    echo 'host-input-browser.sh finalize requires <profile> <source> <out>' >&2
    exit 2
  fi
  case "$2" in
    chromium-alone|chromium-bus|firefox-alone|webkit-alone|embedder|ask-card)
      expected=(--expect "browser-$2")
      ;;
    multiprocess)
      expected=(--expect browser-multiprocess-two-builds --expect browser-multiprocess --expect browser-multiprocess-oidc)
      ;;
    *)
      echo 'host-input-browser.sh finalize requires a supported browser profile' >&2
      exit 2
      ;;
  esac
  root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
  exec python3 -B "$root/.github/scripts/host_inputs.py" finalize \
    --source "$3" --out "$4" "${expected[@]}"
fi

if [ "$#" -lt 4 ] || [ "$3" != -- ]; then
  echo 'host-input-browser.sh requires <phase> <profile> -- <native command> [args...]' >&2
  exit 2
fi
phase=$1
profile=$2
shift 3

if [ "${GITHUB_ACTIONS:-}" != true ] || [ "${LEGION_HOST_INPUTS_CAPTURE:-}" != 1 ]; then
  exec "$@"
fi
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
# An absent observer cannot replace or retry the native invocation; finalization reports no evidence.
if ! command -v python3 >/dev/null 2>&1 || [ ! -r "$root/.github/scripts/host_inputs.py" ] ||
  [ ! -r "$root/.github/scripts/host-input-exec.sh" ] || [ ! -r "$root/scripts/e2e/lib/process-tree.sh" ] ||
  [ -z "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] || [ -z "${TEST_TMPDIR:-}" ]; then
  exec "$@"
fi
exec python3 -B "$root/.github/scripts/host_inputs.py" run --phase "$phase" \
  --browser-profile "$profile" --browser-selection "${LEGION_HOST_INPUTS_BROWSER_SELECTION:-}" \
  --tree "$root/scripts/e2e/lib/process-tree.sh" \
  --out "$TEST_UNDECLARED_OUTPUTS_DIR/host-inputs/$phase.json" --context-dir "$TEST_TMPDIR" -- "$@"
