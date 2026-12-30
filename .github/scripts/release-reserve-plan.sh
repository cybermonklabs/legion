#!/usr/bin/env bash
set -euo pipefail

test "$GITHUB_EVENT_NAME" = push
test "$GITHUB_REF" = refs/heads/main
plan=$PLAN

rows=$(jq -er '
  def flag: . == "true" or . == "false";
  .families as $families
  | if (($families | type) != "array" or ($families | length) == 0 or
        ($families | length) != ($families | unique | length) or
        (($families | sort) != ([keys[] | select(. != "families" and . != "legion_targets" and
                                                . != "infra_targets" and . != "contract_order")])))
    then error("invalid reservation family list") else . end
  | [.[$families[]] as $row | $row.family] as $named
  | if $families != $named then error("invalid reservation family row") else . end
  | [. as $plan | $families[] as $family | $plan[$family]
     | if ($family | test("\\A[A-Za-z_][A-Za-z0-9_-]*\\z")) and (.superseded | flag) and (.skip | flag) and (.notes | flag) and
          (.notes_artifact | type == "string" and length > 0) and (.tag_prefix | type == "string" and length > 0) and
          (if .skip == "true" then .tag == "" and .notes == "false" and .notes_sha256 == ""
           else .superseded == "false" and (.version | test("\\A(0|[1-9][0-9]*)(\\.(0|[1-9][0-9]*)){2}\\z")) and
                .tag == (.tag_prefix + .version) and (.notes_sha256 | test("\\A[0-9a-f]{64}\\z")) end)
       then [$family, .superseded, .skip, .tag] else error("invalid frozen plan for \($family)") end]
  | .[] | @tsv
' <<< "$plan")

state_rows=''
while IFS=$'\t' read -r family superseded skip tag; do
  if [ "$superseded" = true ]; then
    state=superseded
  elif [ "$skip" = true ]; then
    state=skipped
  else
    reservation=$("$GITHUB_WORKSPACE/.github/scripts/release-create.sh" --reserve "$tag" < /dev/null)
    case "$reservation" in
      state=reserved|state=deferred) state=${reservation#state=} ;;
      *) printf '::error::%s has no recognized reservation state.\n' "$family" >&2; exit 1 ;;
    esac
  fi
  state_rows+="$family=$state"$'\n'
  printf '%s_state=%s\n' "$family" "$state" >> "$GITHUB_OUTPUT"
  if [ "$state" = deferred ]; then
    printf '### %s\n\n%s\n\n' "${tag%-v*}" 'Release deferred: workflow files on main changed before tag reservation. No package or version image was published for this family. Its changes remain unreleased for the next eligible main push.' >> "$GITHUB_STEP_SUMMARY"
  fi
done <<< "$rows"
result=$(jq -cr --arg rows "$state_rows" '
  reduce ($rows | split("\n")[] | select(length > 0) | split("=")) as [$family, $state] (
    .; .[$family].state = $state
  ) |
  .legion_embed_ready = ([.pi_envoy, .pi_legion, .claude_envoy] |
    all((.state == "reserved" or .state == "skipped") and
      (.resolved_version | type == "string" and length > 0))) |
  .worker_any_reserved = ((.legion.state == "reserved" and .legion_embed_ready) or
    ([.pi_envoy.state, .pi_legion.state, .pi_dispatch.state, .claude_envoy.state] | any(. == "reserved"))) |
  "plan=\(tojson)\nworker_any_reserved=\(.worker_any_reserved)"
' <<< "$plan")
printf '%s\n' "$result" >> "$GITHUB_OUTPUT"
