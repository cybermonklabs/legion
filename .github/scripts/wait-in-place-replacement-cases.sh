#!/usr/bin/env bash
# Sourced by wait-in-place.test.sh. W1 inventories the real callers; W2-W4 reuse that harness's
# HTTP server, fake clock, browser_run/fallback_run, real-classifier observer and assertions.
# No browser suite or installer runs. The selector record is produced through the existing WK5
# writer rig; only the selector's prior-run class lookup uses its existing fixture classifier.
run_replacement_callers() {
  local ci=$repo_root/.github/workflows/ci.yaml inventory=$work/replacement-inventory.json
  local base=$SHA_BASE event_base=4444444444444444444444444444444444444444
  local head=$SHA_HEAD ref=$QUEUE_REF record=$work/replacement-record/zip-15805860071/merge-group-work.json
  local canonical=$repo_root/tests/ci/ci-ok-replace
  local old_head=6e0db2eea80679b38125c53b1e5b428a8f0ea3d9
  local old_ref=refs/heads/gh-readonly-queue/main/pr-6861-6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1
  python3 "$script_dir/wait-in-place-replacement.test.py" "$ci" > "$inventory"
  echo 'case: W1 replacement callers and wait locations, derived from workflow structure'
  check 'W1: five callers' "$(is "$(jq '.callers | length' "$inventory")" 5)"
  check 'W1: seven wait locations' "$(is "$(jq '.locations | length' "$inventory")" 7)"
  check 'W1: only the two browser subsets are request-only' \
    "$(is "$(jq -c '[.callers[] | select(.request_only) | .id] | sort' "$inventory")" '["dispatch-browser-pr","dispatch-references"]')"
  local id value request_only
  while IFS=$'\t' read -r id request_only value; do
    if [ "$request_only" = true ]; then
      check "W1: $id keeps its empty default" "$(is "$value" '')"
    else
      check "W1: $id passes the recorded merge-group-base" "$(is "$value" '${{ needs.changes.outputs.merge_group_base }}')"
    fi
  done < <(jq -r '.callers[] | [.id, .request_only, .value] | @tsv' "$inventory")

  # Execute the real WK5 writer with B != H1, not a hand-edited work-record fixture.
  "$script_dir/ci-replacement-record.test-helper.sh" "$record" "$base" "$event_base" "$old_head" \
    test=true dispatch_browser=true tool_fallback=true matched_filters=all
  cp "$script_dir/testdata/ci-replacement/artifacts-one.json" "$work/replacement-record/artifacts.json"
  printf '{}\n' > "$work/replacement-filters.yaml"
  local -a accepted=(--event workflow_dispatch --ref "$old_ref" --sha "$old_head" --actor 'github-actions[bot]'
    --input job=test --input replaces-run=47251097814 --input attempt=1
    --replaced-run "$script_dir/testdata/ci-replacement/run-47251097814.json"
    --replaced-jobs "$canonical/jobs-47251097814.json" --work-record "$work/replacement-record/artifacts.json"
    --classifier "$script_dir/testdata/ci-replacement/classes-47251097814.json")
  "$script_dir/ci_router_outputs.py" "$ci" --filters "$work/replacement-filters.yaml" "${accepted[@]}" \
    > "$work/accepted-replacement.out"
  check 'W2: the real selector accepts the writer-produced selection base' \
    "$(is "$(grep -x "merge_group_base=$base" "$work/accepted-replacement.out")" "merge_group_base=$base")"
  check 'W2: the real selector keeps the distinct event base' \
    "$(is "$(grep -x "merge_group_event_base=$event_base" "$work/accepted-replacement.out")" "merge_group_event_base=$event_base")"

  local row caller job step matrix command producer mode tree got ran key pid named consumer
  local -a select_args eval_args producers args env_values
  while IFS= read -r row; do
    caller=$(jq -r .caller <<< "$row") job=$(jq -r .job <<< "$row") step=$(jq -r .step <<< "$row")
    matrix=$(jq -c .matrix <<< "$row") command=$(jq -r .command <<< "$row")
    select_args=(--caller "$caller" --called-job "$job")
    while IFS= read -r value; do select_args+=(--matrix "$value"); done < <(jq -r '.matrix | to_entries[] | "\(.key)=\(.value)"' <<< "$row")
    # The run: body is parsed as bash parses it: a backslash-newline joins lines before splitting.
    mapfile -d '' -t args < <(python3 -c 'import shlex,sys; sys.stdout.buffer.write(b"\0".join(s.encode() for s in shlex.split(sys.argv[1].replace("\\\n", ""))[1:])+b"\0")' "$command")
    producers=()
    if [[ $caller == tool-fallback* ]]; then producers=(ci-images); else
      local at
      for ((at=0; at<${#args[@]}; at++)); do
        if [ "${args[$at]}" = --producer ]; then producers+=("${args[$((at+1))]}"); fi
      done
    fi
    tree=$work/missing-$caller
    if [ ! -f "$tree/.github/workflows/ci.yaml" ]; then
      mkdir -p "$tree/.github/workflows"
      cp "$repo_root/.github/workflows/"*.yaml "$tree/.github/workflows/"
      CALLER=$caller yq -i 'del(.jobs[strenv(CALLER)].with["merge-group-base"])' "$tree/.github/workflows/ci.yaml"
    fi
    for producer in "${producers[@]}"; do
      for mode in W2 W3 W4-group W4-request W4-failure; do
        new_case "$mode $caller/$job$matrix upstream=$producer"
        if [[ $caller == tool-fallback* ]]; then
          fallback_run "$caller"
          key=ci pid=$ID_CI named='ci-images / ci-images'
        else
          consumer=shard
          if [ "${#producers[@]}" -eq 1 ]; then consumer=multiprocess; fi
          browser_run "$consumer" "$caller"
          key=$producer named="$caller / $producer"
          pid=$ID_BIN
          [ "$producer" = binaries ] || pid=$ID_DASH
          if [ "$producer" = binaries ]; then ready dashboard; else ready binaries; fi
          scen "job consumer $c_consumer '$caller / $job' fixture=jobs-47131170834-browser.json@$c_consumer"
          scen 'set consumer -100000 status=in_progress conclusion=null started_at=-30 completed_at=null'
        fi
        local fixture=job-144773559520-cancelled-outside.json
        if [ "$mode" = W4-failure ]; then fixture=$canonical/job-143634541770.json; fi
        scen "job $key $pid '$named' fixture=$fixture"
        scen "set $key -100000 status=in_progress conclusion=null started_at=-40 completed_at=null"
        if [ "$mode" = W4-failure ]; then
          ends "$key" 20 failure
          scen "annotations $key $canonical/annotations-143634541770.json" "log $key $canonical/job-143634541770.log"
        else
          ends "$key" 20 cancelled
          scen "annotations $key annotations-144773559520.json" "log $key log-144773559520.txt"
        fi
        eval_args=(--event workflow_dispatch --ref "$ref" --sha "$head" --input "job=$caller"
          --step-outputs "scope=$work/accepted-replacement.out")
        local workflow=$ci
        case $mode in
          W3) workflow=$tree/.github/workflows/ci.yaml ;;
          W4-group) eval_args=(--event merge_group --ref "$ref" --sha "$head" --base "$base" --group-base "$event_base") ;;
          W4-request) eval_args=(--event workflow_dispatch --ref refs/heads/feature --sha "$head" --input "job=$caller"); workflow=$tree/.github/workflows/ci.yaml ;;
        esac
        ran=$("$script_dir/ci_router_outputs.py" "$workflow" --filters "$work/replacement-filters.yaml" \
          "${eval_args[@]}" "${select_args[@]}" --step-if "$step")
        check "$c_name: the real wait step is reachable" "$(is "$ran" true)"
        got=$("$script_dir/ci_router_outputs.py" "$workflow" --filters "$work/replacement-filters.yaml" \
          "${eval_args[@]}" "${select_args[@]}" --step-env "$step")
        c_minutes=$(jq -r .minutes <<< "$row") c_args=("${args[@]}")
        c_event=workflow_dispatch c_ref=$ref
        [ "$mode" != W4-group ] || c_event=merge_group
        [ "$mode" != W4-request ] || c_ref=refs/heads/feature
        c_flag=$(jq -r '.WAIT_MERGE_GROUP_WORK // ""' <<< "$got")
        mapfile -t env_values < <(jq -r 'to_entries[] | select(.key != "GH_TOKEN" and .key != "WAIT_CHECK_RUN_ID") | "\(.key)=\(.value)"' <<< "$got")
        c_env+=("${env_values[@]}")
        real_classifier
        run_case
        case $mode in W2 | W4-group) expect_marker "$named" ;; *) expect_failure "$named" ;; esac
        expect_exit_by 49
        if [ "$mode" = W2 ] || [ "$mode" = W4-group ] || [ "$mode" = W4-failure ]; then
          expect_classify_calls 1
          expect 'the real classifier reads producer evidence' "$(tf jq -e 'any(.route == "annotations")' "$case_dir/reqs.json")"
        else expect_classify_calls 0; fi
        expect_no_survivors
      done
    done
  done < <(jq -c '.paths[]' "$inventory")
}
