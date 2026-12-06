#!/usr/bin/env bash
# Produce a successful merge-group-work record through WK5's real writer and classifier, for the
# selector and replacement-caller harnesses. Reuse the canonical work rig, not a second writer.
# Usage: ci-replacement-record.test-helper.sh <record path> [<selection base> <event base> <head>]
# Remaining arguments are changes output assignments handed to the real changes-outputs writer.
set -euo pipefail
wk_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
out=$1
shift
selection=${1:-3333333333333333333333333333333333333333}
event=${2:-6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1}
head=${3:-6e0db2eea80679b38125c53b1e5b428a8f0ea3d9}
if [ "$#" -gt 0 ]; then shift 3; fi
wk_root=$(mktemp -d)
trap 'rm -rf "$wk_root"' EXIT
# shellcheck source=.github/scripts/test-lib.sh
source "$wk_dir/test-lib.sh"
# shellcheck source=.github/scripts/ci-ok-replace-work-test-lib.sh
source "$wk_dir/ci-ok-replace-work-test-lib.sh"
wk_case 'WK5: producing the selector record with distinct recorded bases' >&2
wk_changes_base=$selection wk_base_sha=$event wk_head_sha=$head
wk_before small
wk_serve "$wk_fa"
wk_before_artifact "$@"
wk_verdict
if [ "$wk_status" -ne 0 ] || [ ! -f "$wk_root/state/merge-group-work/merge-group-work.json" ]; then
  printf '%s\n' "$wk_err" >&2
  echo "WK5 produced no merge-group-work record" >&2
  exit 1
fi
mkdir -p "$(dirname "$out")"
cp "$wk_root/state/merge-group-work/merge-group-work.json" "$out"
jq -e --arg base "$selection" --arg event "$event" --arg head "$head" \
  '.base_sha == $base and .event_base_sha == $event and .head_sha == $head and .changes.outputs.base == $base' "$out" > /dev/null
printf 'WK5: wrote %s (base_sha=%s event_base_sha=%s head_sha=%s)\n' "$out" "$selection" "$event" "$head" >&2
