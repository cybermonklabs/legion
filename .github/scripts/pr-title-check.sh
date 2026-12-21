#!/usr/bin/env bash
# Check each pull request in queue order so a bad title on an earlier entry cannot escape the
# group's verdict. Read the payload list on fd 3 so a check that reads stdin cannot consume it.
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

payloads=$("$script_dir/find-pr-payload.sh")
failed=()
while IFS= read -r -u 3 payload; do
  number=$(jq -r '.pull_request.number' "$payload")
  echo "pr-title: the title of #$number"
  if ! GITHUB_EVENT_PATH="$payload" "$script_dir/check-pr-text.sh"; then
    failed+=("$number")
    echo "::error::the title of #$number fails the check above" >&2
  fi
done 3<<<"$payloads"
[ "${#failed[@]}" -eq 0 ] || exit 1
