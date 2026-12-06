#!/usr/bin/env bash
# The check `.github/workflows/ci.yaml#pr-title` job's step runs: find-pr-payload.sh gives the
# payload of each pull request the run's event lands, and check-pr-text.sh checks the text of each.
# On a pull request that is the event's own pull request; on a merge group it is every pull
# request whose squash commit lies between main's commit under the group and the group's head, the
# entries ahead of the group's own among them, which the queue lands with the group
# (.github/ci-notes/ci.md#the-pr-title-job-what-it-checks-and-why-it-posts-nothing). Every pull
# request is checked, whatever an earlier one's verdict: check-pr-text.sh's own lines name no pull
# request, so a line before each run names the one it checks, and each that fails is named again
# in an ::error:: line after its own. It exits 1 when any failed or when find-pr-payload.sh did, and
# 0 when every one passed.
#
# Its inputs are those of find-pr-payload.sh and check-pr-text.sh, from the step's env and the
# runner's: GITHUB_EVENT_NAME, GITHUB_EVENT_PATH, GITHUB_SHA, GITHUB_REPOSITORY, RUNNER_TEMP,
# GH_TOKEN and PRIVATE_NAME_PUBLIC_ONLY. It reads nothing itself but each payload's number.
#
# Run from the checkout: .github/scripts/pr-title-check.sh
# Its merge-group case is in check-private-names.test.sh, beside check-pr-text.sh's own cases,
# whose stand-in GitHub it shares; find-pr-payload.test.sh holds the payloads it is handed.
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

payloads=$("$script_dir/find-pr-payload.sh")
failed=()
while IFS= read -r payload; do
  number=$(jq -r '.pull_request.number' "$payload")
  echo "pr-title: the text of #$number"
  if ! GITHUB_EVENT_PATH="$payload" "$script_dir/check-pr-text.sh"; then
    failed+=("$number")
    echo "::error::the text of #$number fails the check above" >&2
  fi
done <<<"$payloads"
[ "${#failed[@]}" -eq 0 ] || exit 1
