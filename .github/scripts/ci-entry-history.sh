#!/usr/bin/env bash
# ci.yaml's shared history step: read JOB and ENTRY from RUNNER_TEMP's downloaded shard plan,
# fetch the histories their groups need, and append the worker image's stamp to GITHUB_OUTPUT.
# Run from the checkout root with the run step's Bash -eo pipefail behavior, without nounset.
set -eo pipefail

plan=$RUNNER_TEMP/shard-plan/shard-plan.json
reads=$(jq -r --arg job "$JOB" --arg entry "$ENTRY" '[.[$job][] | select(.entry == $entry) | .groups[]]
  | (if any(.[]; .configuration == "x86-64-worker-image" or any(.flags[]; . == "--workspace_status_command=bazel/go/contract-order-status.sh")) then "order" else empty end),
    (if any(.[].flags[]; . == "--test_env=CI_BASE_SHA") then "base" else empty end),
    (if any(.[]; .configuration == "x86-64-worker-image") then "stamp" else empty end)' "$plan")
[ -n "$reads" ] || exit 0
head=$(git rev-parse HEAD)
base=$(jq -r .ci_base_sha "$plan")
if grep -qx order <<<"$reads"; then
  git fetch --filter=blob:none --unshallow origin "$head" refs/heads/main:refs/remotes/origin/main
fi
if grep -qx base <<<"$reads" && ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  .github/scripts/fetch-depth-if-shallow.sh --depth=1 --filter=blob:none --no-tags origin "$base"
fi
grep -qx stamp <<<"$reads" || exit 0
stamp=$(bash scripts/daemon-contract-order.sh --stamp "$head")
[ -n "$stamp" ] || { echo "::error::scripts/daemon-contract-order.sh printed no stamp for $head, whose Dockerfile requires one"; exit 1; }
echo "stamp=$stamp" >> "$GITHUB_OUTPUT"
