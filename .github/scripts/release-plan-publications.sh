#!/usr/bin/env bash
set -euo pipefail

test "$GITHUB_EVENT_NAME" = push
test "$GITHUB_REF" = refs/heads/main
test "$GITHUB_WORKFLOW_REF" = "$GITHUB_REPOSITORY/.github/workflows/release.yaml@refs/heads/main"
cd -- "$GITHUB_WORKSPACE"
scripts="$GITHUB_WORKSPACE/.github/scripts"
inventory="$GITHUB_WORKSPACE/.github/release-version-args.json"
notes="$RUNNER_TEMP/release-notes"
families=$(jq -er --arg mode publication -f "$scripts/changelog-families.jq" "$inventory")
targets=$("$scripts/release-push.sh" legion-targets)
infra_targets=$(jq -ce '
  .["envoy-infra"] | select(type == "array" and length > 0 and
    all(.[]; type == "string" and test("^[a-z0-9]+/[a-z0-9]+$")) and
    length == (unique | length) and index("linux/amd64") != null)
' "$GITHUB_WORKSPACE/.github/envoy-infra-targets.json")
plans=$(jq -cn --arg families "$families" --arg targets "$targets" --argjson infra "$infra_targets" \
  --arg order "$CONTRACT_ORDER" '{
  families: ($families | split("\n") | map(split("\t")[0])),
  legion_targets: ($targets | split("\n")),
  infra_targets: $infra,
  contract_order: $order
}')

record_plan() {
  local family=$1 prefix=$2 artifact=$3 file=$4 result row skip has_notes entry digest=''
  shift 4
  mkdir -p -- "${file%/*}"
  result=$("$@")
  if ! row=$(jq -Rnr --arg prefix "$prefix" '
    def flag: . == "true" or . == "false";
    [inputs | select(length > 0) | split("=") | {key: .[0], value: .[1]}] | from_entries | .tag //= ""
    | if (.notes | flag) and
         (if .skip == "false" then
            .superseded == "false" and (.version | test("\\A(0|[1-9][0-9]*)(\\.(0|[1-9][0-9]*)){2}\\z")) and
            .tag == ($prefix + .version)
          else .skip == "true" and (.superseded | flag) and .tag == "" and .notes == "false" end)
      then "\(.skip)\t\(.notes)\t\(tojson)" else error("invalid release fields") end
  ' <<< "$result"); then
    printf '::error::%s has an invalid rendered release plan.\n' "$family" >&2
    exit 1
  fi
  IFS=$'\t' read -r skip has_notes entry <<< "$row"
  if [ "$skip" = false ]; then
    if [ "$has_notes" = true ]; then
      if [ ! -f "$file" ] || [ -L "$file" ] || [ ! -s "$file" ]; then
        printf '::error::Planned release notes for %s are empty.\n' "$family" >&2
        exit 1
      fi
    else
      : > "$file"
    fi
    digest=$(sha256sum < "$file")
    digest=${digest%% *}
  fi
  plans=$(jq -c --arg family "$family" --arg prefix "$prefix" --arg artifact "$artifact" \
    --arg digest "$digest" --argjson entry "$entry" '.[$family] = ($entry + {
      family: $family, notes_artifact: $artifact, notes_sha256: $digest, tag_prefix: $prefix
    })' <<< "$plans")
  printf '%s_notes=%s\n' "$family" "$has_notes" >> "$GITHUB_OUTPUT"
}

while IFS=$'\t' read -r family prefix package artifact; do
  file="$notes/$family/release-notes.md"
  if [ "$family" = envoy_infra ]; then
    record_plan "$family" "$prefix" "$artifact" "$file" \
      "$scripts/release-plan-envoy-infra.sh" "$prefix" "$package" "$file"
  else
    raw=$(jq -er --arg family "$family" -f "$scripts/release-version-args.jq" "$inventory")
    mapfile -t args <<< "$raw"
    record_plan "$family" "$prefix" "$artifact" "$file" \
      "$scripts/release-plan.sh" "$prefix" "$package" "$file" "${args[@]}"
  fi
done <<< "$families"
printf 'plan=%s\n' "$plans" >> "$GITHUB_OUTPUT"
