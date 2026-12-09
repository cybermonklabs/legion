#!/usr/bin/env bash
# ci.yaml's shared history step: read JOB and ENTRY from RUNNER_TEMP's downloaded shard plan,
# fetch the git history the entry's groups read, and append the contract-order stamp to
# GITHUB_OUTPUT where a group asks for it. A group asks by its flags and by git_reads, the field
# it carries from its configuration (tools/bazelci/cmd/bazel-shards's package doc): order, or the
# workspace status command bazel/go/contract-order-status.sh, asks for HEAD's whole history and
# main's; --test_env=CI_BASE_SHA asks for the plan's base; stamp asks for the stamp, which reads
# the history order fetches. A plan with no base, or a group marked with its no-base fact
# (comparison kind none), asks for no base, and its order and stamp requests stand. A base asked
# for must be a whole commit. The script names no configuration.
# Run from the checkout root with the run step's Bash -eo pipefail behavior, without nounset.
set -eo pipefail

plan=$RUNNER_TEMP/shard-plan/shard-plan.json
reads=$(jq -r --arg job "$JOB" --arg entry "$ENTRY" '(.comparison.kind // "commit") as $comparison
  | [.[$job][] | select(.entry == $entry) | .groups[]]
  | (if any(.[]; any((.git_reads // [])[]; . == "order") or any(.flags[]; . == "--workspace_status_command=bazel/go/contract-order-status.sh")) then "order" else empty end),
    (if $comparison != "none" and any(.[]; (.comparison.kind // "commit") != "none" and any(.flags[]; . == "--test_env=CI_BASE_SHA")) then "base" else empty end),
    (if any(.[] | (.git_reads // [])[]; . == "stamp") then "stamp" else empty end)' "$plan")
[ -n "$reads" ] || exit 0
head=$(git rev-parse HEAD)
base=$(jq -r '.ci_base_sha // ""' "$plan")
if grep -qx base <<<"$reads" && ! [[ $base =~ ^[0-9a-f]{40}$ ]]; then
  echo "::error::the shard plan's ci_base_sha is '$base', not a whole commit, and a group of $JOB $ENTRY reads the base"
  exit 1
fi
if grep -qx order <<<"$reads"; then
  git fetch --filter=blob:none --unshallow origin "$head" refs/heads/main:refs/remotes/origin/main
fi
if grep -qx base <<<"$reads" && ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  .github/scripts/fetch-depth-if-shallow.sh --depth=1 --filter=blob:none --no-tags origin "$base"
fi
grep -qx stamp <<<"$reads" || exit 0
stamp=$(bash scripts/daemon-contract-order.sh --stamp "$head")
[ -n "$stamp" ] || { echo "::error::scripts/daemon-contract-order.sh printed no stamp for $head, whose group's git_reads asks for one"; exit 1; }
echo "stamp=$stamp" >> "$GITHUB_OUTPUT"
