#!/usr/bin/env bash
# ci.yaml's lint preparation, after ci-entry-history.sh and before bazel-shards run.
# B is the changes job's base in the downloaded plan; S keeps the old lint job's event
# expression, independent of boundary P (H's first parent). Fetch missing commits blobless,
# then read the exact comparison blobs while origin can still supply promisor objects.
# The collector itself disables lazy fetch and reads only objects already in the clone.
set -euo pipefail
shopt -s inherit_errexit

head=$(git rev-parse --verify HEAD)
base=$(jq -er .ci_base_sha "$RUNNER_TEMP/shard-plan/shard-plan.json")
event=$GITHUB_EVENT_NAME
shell_base=${SHELLCHECK_BASE:-}
if [ -z "$shell_base" ]; then
  case "$event" in
    merge_group|workflow_dispatch) shell_base=$base ;;
  esac
fi
# The only workflow_call caller is large-pr-lanes.yaml's pull_request_review approval.
# Preserve its changed-file S and non-pull_request boundary mode, using the collector's
# explicit called-workflow event rather than pretending the approval is a pull_request.
if [ "$event" = pull_request_review ]; then event=workflow_call; fi

parent=''
if [ "$event" = pull_request ]; then
  # rev-parse H^1 hides a shallow H's parent, but its commit header still records P.
  commit=$(git cat-file commit "$head")
  while IFS= read -r line && [ -n "$line" ]; do
    if [[ $line == 'parent '* ]]; then parent=${line#parent }; break; fi
  done <<< "$commit"
  : "${parent:?the checked-out pull_request commit must record boundary P}"
fi

fetch=()
for sha in "$base" "$shell_base" "$parent"; do
  [ -n "$sha" ] || continue
  if GIT_NO_LAZY_FETCH=1 git cat-file -e "$sha^{commit}" 2>/dev/null; then continue; fi
  if [[ " ${fetch[*]} " != *" $sha "* ]]; then fetch+=("$sha"); fi
done
if [ "${#fetch[@]}" -gt 0 ]; then
  .github/scripts/fetch-depth-if-shallow.sh --depth=1 --filter=blob:none --no-tags origin "${fetch[@]}"
fi

# H's complete blobs came from actions/checkout, which sets no filter. The history step's
# blob:none fetch is insufficient for B's root attributes, S's attributes and tool manifest,
# and P's generated outputs and move records. Read these now, not inside the isolated collector.
blobs=$(
  git ls-tree -r --format='%(objectname)' "$base" -- .gitattributes
  if [ -n "$shell_base" ]; then
    git ls-tree -r -z "$shell_base" |
      while IFS=$'\t' read -r -d '' meta path; do
        case "$path" in
          .gitattributes|*/.gitattributes|.github/ci-tools.yaml) printf '%s\n' "${meta##* }" ;;
        esac
      done
  fi
  if [ -n "$parent" ]; then
    git ls-tree -r -z "$parent" -- packages/envoy/.golangci-boundaries.yml packages/envoy/internal/dispatch/tables/lint-packages.txt tools/moves/registry/ |
      while IFS=$'\t' read -r -d '' meta path; do
        case "$path" in
          packages/envoy/.golangci-boundaries.yml|packages/envoy/internal/dispatch/tables/lint-packages.txt|tools/moves/registry/*/manifest.json)
            printf '%s\n' "${meta##* }" ;;
        esac
      done
  fi
)
while IFS= read -r blob; do
  [ -n "$blob" ] || continue
  git cat-file blob "$blob" > /dev/null
done < <(sort -u <<< "$blobs")

shell_args=()
if [ -n "$shell_base" ]; then shell_args=(--shellcheck-base "$shell_base"); fi
# As in every Bazel step, keep OIDC request variables out of build events.
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
bazel run --config=ci //tools/bazelci/cmd/lint-inputs -- collect \
  --head "$head" --base "$base" "${shell_args[@]}" --event "$event" \
  --mode-helper "$GITHUB_WORKSPACE/.github/scripts/dispatch-modules-mode.sh" \
  --out "$RUNNER_TEMP/lint-inputs"
printf 'LEGION_LINT_INPUTS_DIR=%s/lint-inputs\n' "$RUNNER_TEMP" >> "$GITHUB_ENV"
