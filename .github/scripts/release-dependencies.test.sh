#!/usr/bin/env bash
set -euo pipefail

scripts=$(cd -- "$(dirname -- "$0")" && pwd)
flows=$scripts/../workflows
mode=${1:?behavior group}
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/release-dependencies.XXXXXXXX")
js=("${RELEASE_TEST_JS:-bun}")
if [[ ${js[0]} == bun ]]; then js+=(--no-install); fi
yq -e -o=json '.jobs' "$flows/worker-image.yaml" > "$work/worker.json"
yq -e -o=json '.jobs' "$flows/release.yaml" > "$work/release.json"
yq -e -o=json '.jobs' "$flows/release-envoy-infra.yaml" > "$work/infra.json"
plan=$(jq -cn '
  def ready($name): {state:"reserved",tag:($name+"-v1.2.3"),version:"1.2.3",resolved_version:"1.2.3",previous:"1.2.2",notes:"false"};
  {legion:ready("legion"),pi_envoy:ready("pi-envoy"),pi_legion:ready("pi-legion"),pi_dispatch:ready("pi-dispatch"),claude_envoy:ready("claude-envoy"),
   codex_envoy:ready("codex-envoy"),pi_cipher:ready("pi-cipher"),claude_code_cipher:ready("claude-code-cipher"),codex_cipher:ready("codex-cipher"),claude_code_dispatch:ready("claude-code-dispatch"),codex_dispatch:ready("codex-dispatch"),
   worker_eligible:true,worker_proof_failed:false,legion_embed_ready:true}')
printf -v digits '%064d' 0
builds=$(jq -cn --arg plan "$plan" --arg digest "sha256:$digits" '
  def ok: {result:"success",outputs:{}};
  ["plan_and_reserve","daemon_rollback","legion_build","worker_image","dist_build","pi_envoy_build","pi_legion_build","pi_dispatch_build","claude_envoy_build",
   "codex_envoy_build","pi_cipher_build","claude_code_cipher_build","codex_cipher_build","claude_code_dispatch_build","codex_dispatch_build",
   "envoy_image_build","merge_window_docker","merge_proofs_docker","intake_receiver_docker","envoy_archive_build",
   "infra_check","infra_build","nats_hub_build","postgres_fixture_build"] |
  map({key:.,value:ok}) | from_entries |
  .plan_and_reserve.outputs={plan:$plan,planned:"true",worker_any_reserved:"true",legion_state:"reserved",legion_envoy_state:"reserved",envoy_infra_state:"reserved"} |
  .worker_image.outputs={version:"1.2.3",pi_dispatch_version:"1.2.3",pi_legion_version:"1.2.3",pi_envoy_version:"1.2.3",image:"ghcr.io/example/release-worker",digest:$digest,artifact_attempt:"1"}')
base=$(jq -cn --arg plan "$plan" --argjson builds "$builds" '
  def passed: {outcome:"success",outputs:{}};
  {github:{event_name:"push",ref:"refs/heads/main",token:"fixture"},runner:{temp:"fixture"},secrets:{},
   inputs:{builds:($builds|tojson),version:"1.2.3",infra_version:"1.2.3",provider_identity:"",nats_digest:"fixture",postgres_digest:"fixture"},
   env:{LEGION_STATE:"reserved",PI_ENVOY_STATE:"reserved",PI_LEGION_STATE:"reserved",CLAUDE_STATE:"reserved",PI_DISPATCH_STATE:"reserved",
     CODEX_STATE:"reserved",PI_CIPHER_STATE:"reserved",CLAUDE_CODE_CIPHER_STATE:"reserved",CODEX_CIPHER_STATE:"reserved",CLAUDE_CODE_DISPATCH_STATE:"reserved",CODEX_DISPATCH_STATE:"reserved",
     PREVIOUS:"1.2.2",RELEASE_PACKAGE_PLAN:$plan,VERSION:"1.2.3"},
   needs:($builds+{freshness:{result:"success",outputs:{}},publish:{result:"success",outputs:{worker:"true"}},
     publish_claude:{result:"success",outputs:{published:"true"}},
     publish_dispatch:{result:"success",outputs:{published:"true"}},
     publish_indexes:{result:"success",outputs:{digest:"fixture"}}}),
   steps:(["validated","source","npm","pi_envoy_package","pi_legion_package","pi_dispatch_package","verified_pi_dispatch",
     "claude_package","codex_package","pi_cipher_package","claude_code_cipher_package","codex_cipher_package","claude_code_dispatch_package","codex_dispatch_package","claude","codex","pi_envoy","pi_legion","pi_dispatch_notes",
     "worker_registry","worker_source","worker_origin","worker_archive","held","worker_layout","worker_bundle_names","worker_attest","worker_version",
     "select_legion_assets","legion_assets","legion_held","archives_scan","legion_attest","legion_finish","worker_release_attest","dist_held","dist_archive","dist_layout","dist_attest_source","dist_attest",
     "version_tag","provenance_source","postgres","postgres_attest","nats"]|map({key:.,value:passed})|from_entries)} |
   .steps.source.outputs={current:"true",pi_envoy:"true",pi_legion:"true",pi_dispatch:"true",claude:"true",codex:"true",pi_cipher:"true",claude_code_cipher:"true",codex_cipher:"true",claude_code_dispatch:"true",codex_dispatch:"true",stale:"false",proof_failed:"false"} |
   .steps.worker_source.outputs.current="true" | .steps.worker_source.outputs.release_state="missing" |
   .env.WORKER_DIGEST="fixture" | .steps.worker_bundle_names.outputs.digest="fixture" |
   .steps.version_tag.outputs.ready="true" | .steps.provenance_source.outputs.current="true"')

step() {
  local workflow=$1 job=$2 id=$3 field=$4
  jq -er --arg job "$job" --arg id "$id" --arg field "$field" '
    .[$job].steps[] | select((.id // .name) == $id) | .[$field]' "$work/$workflow.json"
}
assert_gate() {
  local wanted=$1 workflow=$2 job=$3 id=$4 context=$5 expr
  if [[ $id == job ]]; then
    expr=$(jq -er --arg job "$job" '.[$job].if' "$work/$workflow.json")
  else
    expr=$(step "$workflow" "$job" "$id" if)
  fi
  jq -cn --arg expr "$expr" --argjson context "$context" --argjson cancelled "${cancelled:-false}" \
    '{conditions:{gate:$expr},context:$context,cancelled:$cancelled}' |
    "${js[@]}" "$scripts/worker-bindings.mjs" --evaluate |
    jq -e --argjson wanted "$wanted" '.gate==$wanted' >/dev/null || {
      printf 'FAIL %s %s/%s/%s wanted %s\n' "$mode" "$workflow" "$job" "$id" "$wanted" >&2; exit 1;
    }
}
fail_step() { jq -c --arg key "$1" '.steps[$key].outcome="failure"' <<< "$base"; }
withheld() {
  local job=$1 id=$2 context=$3 independent_job=$4 independent_id=$5
  assert_gate true worker "$job" "$id" "$base"
  assert_gate false worker "$job" "$id" "$context"
  assert_gate true worker "$independent_job" "$independent_id" "$context"
}

case $mode in
  dispatch-deadline|claude-deadline)
    if [[ $mode == dispatch-deadline ]]; then
      affected=publish_dispatch independent=publish_claude worker_expected=false
    else
      affected=publish_claude independent=publish_dispatch worker_expected=false
    fi
    for ending in failure cancelled; do
      context=$(jq -c --arg name "$affected" --arg ending "$ending" '.needs[$name]={result:$ending,outputs:{published:"true"}}' <<< "$base")
      assert_gate "$worker_expected" worker publish worker_ready "$context"
      worker_context=$(jq -c --arg ready "$worker_expected" '.needs.publish.outputs.worker=$ready' <<< "$context")
      assert_gate "$worker_expected" worker publish_worker job "$worker_context"
      assert_gate true worker "$independent" job "$context"
      if [[ $mode == claude-deadline ]]; then
        skipped=$(jq -c '.env.CLAUDE_STATE="skipped" | .inputs.builds |= (fromjson | .plan_and_reserve.outputs.plan |= (fromjson | .claude_envoy.state="skipped" | tojson) | tojson)' <<< "$context")
        assert_gate true worker publish worker_ready "$skipped"
        assert_gate true worker publish_worker job "$skipped"
      fi
    done
    cancelled=true assert_gate false worker publish_worker job "$base"
    context=$(jq -c '.needs.publish={result:"cancelled",outputs:{}}' <<< "$base")
    assert_gate false worker publish_worker job "$context" ;;
  shared-plan)
    validate=$(step worker publish validated run)
    for job in publish_dispatch publish_claude; do [[ $(step worker "$job" validated run) == "$validate" ]]; done
    GITHUB_SHA=0123456789012345678901234567890123456789 BUILDS="$builds" PLAN="$plan" bash -eo pipefail -c "$validate"
    # A failed or malformed worker build cannot invalidate an independent package result.
    for fault in '.worker_image.result="failure"' 'del(.worker_image.outputs.digest)' '.dist_build.result="failure"'; do
      changed=$(jq -c "$fault" <<< "$builds")
      BUILDS="$changed" PLAN="$plan" bash -eo pipefail -c "$validate"
      context=$(jq -c --arg builds "$changed" '.inputs.builds=$builds' <<< "$base")
      for family in codex pi_cipher claude_code_cipher codex_cipher claude_code_dispatch codex_dispatch; do
        for target in "${family}_package" "$family"; do
          assert_gate true worker publish "$target" "$context"
          assert_gate false worker publish "$target" "$(jq -c '.steps.source.outcome="failure"' <<< "$context")"
        done
      done
    done
    # Report an isolated planning or reservation fault even when there is no publisher job.
    for family in codex_envoy pi_cipher claude_code_cipher codex_cipher claude_code_dispatch codex_dispatch; do
      for mixed in false true; do
        context=$(jq -c --arg family "$family" --arg mixed "$mixed" '
          .needs.plan_and_reserve.outputs |= (.worker_any_reserved=$mixed | .[$family+"_state"]="failed") |
          .needs.daemon_rollback.result="skipped"' <<< "$base")
        assert_gate true release report_listener_reservation_failure job "$context"
        assert_gate "$mixed" release publish job "$context"
      done
    done
    assert_gate false release report_listener_reservation_failure job "$base"
    # A package source fault with a successful shared proof must isolate exactly one writer.
    for failed in codex pi_cipher claude_code_cipher codex_cipher claude_code_dispatch codex_dispatch; do
      context=$(jq -c --arg failed "$failed" '.steps.source.outputs[$failed]="false"' <<< "$base")
      for family in codex pi_cipher claude_code_cipher codex_cipher claude_code_dispatch codex_dispatch; do
        wanted=true
        if [[ $family == "$failed" ]]; then wanted=false; fi
        assert_gate "$wanted" worker publish "${family}_package" "$context"
        assert_gate "$wanted" worker publish "$family" "$context"
      done
    done
    bad=$(jq -c '.worker_eligible="true"' <<< "$plan")
    if GITHUB_SHA=0123456789012345678901234567890123456789 BUILDS="$builds" PLAN="$bad" bash -eo pipefail -c "$validate"; then exit 1; fi
    assert_gate false worker publish_worker job "$(jq -c '.needs.publish={result:"failure",outputs:{}}' <<< "$base")"
    assert_gate true release infra_publish job "$base" ;;
  build-output)
    validate=$(step worker publish_worker worker_build run)
    GITHUB_REPOSITORY=example/release GITHUB_RUN_ATTEMPT=1 BUILDS="$builds" PLAN="$plan" bash -eo pipefail -c "$validate"
    for mutation in 'del(.worker_image.outputs.digest)' '.worker_image.outputs.version="0.0.1"'; do
      if GITHUB_REPOSITORY=example/release GITHUB_RUN_ATTEMPT=1 BUILDS="$(jq -c "$mutation" <<< "$builds")" PLAN="$plan" bash -eo pipefail -c "$validate"; then exit 1; fi
    done
    source=0123456789012345678901234567890123456789
    archive_plan=$(jq -c --arg key "$digits" '.legion_archive_key=$key | .legion_targets=["linux/amd64","linux/arm64"]' <<< "$plan")
    outputs=$(jq -cn --arg source "$source" --arg key "$digits" '
      ["amd64","arm64"] | to_entries | map(.value as $arch |
      {key:("linux_"+$arch),value:({target:("linux/"+$arch),key:$key,id:(.key+1|tostring),digest:$key,run:"100",
        attempt:"1",source:$source,name:("legion-assets-"+$key+"-1-linux-"+$arch+".tar.gz")}|tojson)}) | from_entries')
    select=$(step worker publish_worker select_legion_assets run)
    run_select() {
      GITHUB_SHA="$source" GITHUB_RUN_ID=100 GITHUB_RUN_ATTEMPT=1 RUNNER_TEMP="$work" GITHUB_WORKSPACE="$(dirname -- "$flows")/.." \
        GITHUB_OUTPUT="$work/archives.out" PLAN="$archive_plan" MATRIX_OUTPUTS="$1" bash -eo pipefail -c "$select"
    }
    run_select "$outputs"
    grep -Fxq 'ids=1,2' "$work/archives.out"
    for mutation in 'del(.linux_arm64)' '.linux_arm64="invalid archive origin"'; do
      if run_select "$(jq -c "$mutation" <<< "$outputs")"; then exit 1; fi
    done
    withheld publish_worker download_legion_assets "$(fail_step select_legion_assets)" publish pi_envoy ;;
  package-builds)
    withheld publish pi_envoy "$(fail_step pi_envoy_package)" publish pi_legion
    withheld publish worker_ready "$(fail_step claude_package)" publish pi_envoy
    withheld publish_dispatch pi_dispatch "$(fail_step verified_pi_dispatch)" publish pi_envoy ;;
  dispatch-publication)
    for input in verified_pi_dispatch pi_dispatch_notes; do
      context=$(jq -c --arg input "$input" '.steps[$input].outcome="failure" | .env.RELEASE_PACKAGE_PLAN |= (fromjson | .pi_dispatch.notes="true" | tojson)' <<< "$base")
      healthy=$(jq -c '.env.RELEASE_PACKAGE_PLAN |= (fromjson | .pi_dispatch.notes="true" | tojson)' <<< "$base")
      assert_gate true worker publish_dispatch pi_dispatch "$healthy"
      assert_gate false worker publish_dispatch pi_dispatch "$context"

      context=$(jq -c '.needs.publish_dispatch={result:"failure",outputs:{}}' <<< "$context")
      assert_gate false worker publish worker_ready "$context"
      assert_gate true worker publish pi_envoy "$context"
    done ;;
  archives)
    withheld publish worker_ready "$(jq -c '.inputs.builds |= (fromjson | .worker_image.result="failure" | tojson)' <<< "$base")" publish pi_envoy
    withheld publish_worker worker_origin "$(jq -c '.inputs.builds |= (fromjson | .worker_image.result="failure" | tojson)' <<< "$base")" publish pi_envoy
    assert_gate false release envoy_publish job "$(jq -c '.needs.intake_receiver_docker.result="failure"' <<< "$base")" ;;
  infrastructure)
    for build in infra_check infra_build nats_hub_build postgres_fixture_build; do
      context=$(jq -c --arg build "$build" '.needs[$build].result="failure"' <<< "$base")
      assert_gate true release infra_publish job "$context"
      assert_gate true release envoy_publish job "$context"
    done ;;
  package-publication)
    withheld publish pi_legion "$(fail_step pi_legion_package)" publish pi_envoy
    withheld publish worker_ready "$(fail_step pi_legion)" publish pi_envoy
    withheld publish_claude claude "$(fail_step claude_package)" publish pi_envoy ;;
  worker-signing)
    withheld publish_worker worker "$(fail_step worker_attest)" publish pi_envoy
    withheld publish_worker worker_source "$(fail_step worker_layout)" publish pi_envoy ;;
  legion-release)
    withheld publish_worker worker_source "$(fail_step worker_layout)" publish pi_envoy
    withheld publish_worker worker_layout "$(fail_step worker_archive)" publish pi_envoy
    withheld publish_worker dist_held "$(fail_step worker_version)" publish pi_envoy
    context=$(jq -c '.inputs.builds |= (fromjson | .plan_and_reserve.outputs.plan |= (fromjson | .legion.notes="true" | tojson) | tojson)' <<< "$base")
    assert_gate true worker publish_worker legion_draft_body "$base"
    assert_gate false worker publish_worker legion_draft_body "$context" ;;
  moved-tip)
    report='Report a worker failure after independent publication'
    context=$(jq -c '.steps.source.outputs.stale="true" | .steps.source.outputs.current="false"' <<< "$base")
    withheld publish worker_ready "$context" publish pi_envoy
    assert_gate true worker publish "$report" "$context"
    assert_gate false worker publish "$report" "$base"
    assert_gate false worker publish_worker job "$(jq -c '.needs.publish={result:"failure",outputs:{}}' <<< "$context")"
    mkdir -p "$work/.github/scripts"
    printf '#!/usr/bin/env bash\necho false\n' > "$work/.github/scripts/release-worker-tip.sh"
    chmod +x "$work/.github/scripts/release-worker-tip.sh"
    script=$(step worker publish "$report" run)
    if PROOF_FAILED=false STALE=true bash -eo pipefail -c "$script" 2> "$work/package-reporter"; then exit 1; fi
    script=$(step worker publish_worker worker_source run)
    if GITHUB_WORKSPACE="$work" GITHUB_OUTPUT="$work/output" bash -eo pipefail -c "$script" 2> "$work/signer-reporter"; then exit 1; fi
    grep -Fq 'Main advanced after the worker input proof' "$work/package-reporter"
    grep -Fq 'Main advanced after the worker input proof' "$work/signer-reporter"
    grep -Fxq 'current=false' "$work/output" ;;
  postgres-isolation|postgres-publication)
    assert_gate true infra publish_postgres job "$base"
    context=$(jq -c '.inputs.postgres_digest=""' <<< "$base")
    assert_gate false infra publish_postgres job "$context"
    assert_gate true infra publish job "$context"
    context=$(jq -c '.inputs.infra_version="" | .inputs.nats_digest=""' <<< "$base")
    assert_gate false infra publish job "$context"
    assert_gate true infra publish_postgres job "$context" ;;
  *) exit 2 ;;
esac
printf 'PASS %s workflow boundaries\n' "$mode"
