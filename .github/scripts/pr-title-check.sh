#!/usr/bin/env bash
# The check `.github/workflows/ci.yaml#pr-title` job's step runs: find-pr-payload.sh gives the
# payload of each pull request the run's event lands, and check-pr-text.sh checks the text of each.
# On a pull request that is the event's own pull request; on a merge group it is every pull
# request whose squash commit lies between main's commit under the group and the group's head, the
# entries ahead of the group's own among them, which the queue lands with the group. Every pull
# request is checked, whatever an earlier one's verdict: check-pr-text.sh's own lines name no pull
# request, so a line before each run names the one it checks, and each that fails is named again
# in an ::error:: line after its own. The list of payloads reaches the loop on fd 3, so a command
# the loop runs that reads stdin cannot take the rest of it.
#
# It exits 0 when the text of every pull request passed and 1 when any failed. Before that, set -e
# stops it with the status of the first command that fails outside the check of a text:
# find-pr-payload.sh's (its header lists them), or jq's when it cannot read the number of a payload
# that script wrote.
#
# Its inputs are those of find-pr-payload.sh and check-pr-text.sh, which their headers list, from
# the step's env and the runner's. It reads nothing itself but each payload's number.
#
# Run from the checkout: .github/scripts/pr-title-check.sh
# Its cases are in check-private-names.test.sh, beside check-pr-text.sh's own cases, whose stand-in
# GitHub its merge-group case shares; find-pr-payload.test.sh holds the payloads it is handed.
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

payloads=$("$script_dir/find-pr-payload.sh")
failed=()
while IFS= read -r -u 3 payload; do
  number=$(jq -r '.pull_request.number' "$payload")
  echo "pr-title: the text of #$number"
  if ! GITHUB_EVENT_PATH="$payload" "$script_dir/check-pr-text.sh"; then
    failed+=("$number")
    { printf '%s' "the text of #$number fails the check above" | ci_log_command error || exit "$?"; }
  fi
done 3<<<"$payloads"
[ "${#failed[@]}" -eq 0 ] || exit 1
