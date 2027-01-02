#!/usr/bin/env bash
set -euo pipefail

legacy_group=$(cat <<'GROUP'
release-packages-${{ github.event_name == 'push' && ((endsWith(github.event.head_commit.message, fromJSON('"\nRelease-Lane: urgent"')) || endsWith(github.event.head_commit.message, fromJSON('"\nRelease-Lane: urgent\n"')) || endsWith(github.event.head_commit.message, fromJSON('"\nRelease-Lane: urgent\r"')) || endsWith(github.event.head_commit.message, fromJSON('"\nRelease-Lane: urgent\r\n"'))) && 'main-urgent' || 'main') || github.run_id }}
GROUP
)
signature() {
  local key=$1 sum
  sum=$(sha256sum) || return
  jq -nc --arg key "$key" --arg value "${sum%% *}" '$ARGS.named'
}
make_index() {
  local file json job
  shopt -s nullglob
  for file in .github/workflows/*.y*ml .github/actions/*/action.y*ml; do
    json=$(yq -e -o=json 'explode(.)' "$file") || return
    jq -c --arg path "$file" '{key:$path,value:.}' <<<"$json" || return
    case $file in
      .github/workflows/worker-image.yaml)
        for job in publish publish_dispatch publish_claude; do
          jq -cS --arg job "$job" '{defaults,env,job:(.jobs[$job] | {defaults,env,steps})}' <<<"$json" |
            signature "package/$job" || return
        done
        jq -cS '[.jobs.publish_worker.steps[] | select((.id // .name) |
          IN("worker_version","dist_held","dist_archive","dist_layout","dist_attest_source","dist_attest",
             "Publish the attested distribution version tag"))]' <<<"$json" |
          signature worker/distribution || return
        jq -cS '[.jobs.publish_worker.steps[] | select(.id |
          IN("worker_bundles","worker_bundle_names","worker_attest_source"))]' <<<"$json" |
          signature worker/installed-bundle-scan || return ;;
    esac
  done
}

if ! failures=$(make_index | jq -rs --arg old_group "$legacy_group" '
  def release: ".github/workflows/release.yaml";
  def listener: ".github/workflows/release-envoy-listener.yaml";
  def infra: ".github/workflows/release-envoy-infra.yaml";
  def worker: ".github/workflows/worker-image.yaml";
  def backfill: ".github/workflows/dispatch-grant-backfill.yaml";
  def at($file;$message): "::error::\($file):1: \($message)";
  def queue($name): {group:$name,"cancel-in-progress":false,queue:"max"};
  def group: .concurrency | if type=="object" then .group else . end | . // "" | tostring | ascii_downcase;
  def normalize: gsub("[[:space:]]+";" ") | sub("^ ";"") | sub(" $";"");
  def credentialed($job;$doc):
    (($job.permissions // $doc.permissions // {}) | if type=="object" then any(.[]; . == "write") else . == "write-all" end) or
    any([$job,$doc.env][] | .. | strings;
      test("(?i)secrets\\s*(\\.\\s*(deploy_key|private_name_terms)\\b|\\[\\s*[\"\u0027](deploy_key|private_name_terms)[\"\u0027]\\s*\\])|tojson\\s*\\(\\s*secrets\\s*\\)"));
  def upload: (.uses // "" | ascii_downcase | split("@")[0]) == "actions/upload-artifact";
  def artifact_pin: "actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9";
  def receipt:
    .uses == artifact_pin and .name == "Keep the worker reservation receipt for exact-job recovery" and
    .if == "steps.worker_receipt.outcome == '\''success'\''" and ."continue-on-error" == true and
    (has("env") or has("run") | not) and
    .with == {name:"worker-reservation-${{ github.run_id }}-${{ github.run_attempt }}",
              path:"${{ runner.temp }}/worker-reservation.json", "if-no-files-found":"error"};
  def helpers:
    ["release-package-notes", "release-legion-artifacts", "release-worker-tip", "release-worker-draft", "release-distribution"];
  def join_continuations: gsub("\\\\\\n"; "");
  # The generic scanner joins quoted fragments into one command word. Count
  # those spellings too, then require a canonical invocation for each mention.
  def helper_mentions($name):
    [(.run // "" | join_continuations | gsub("[\"\u0027\\\\]";"") | scan("\($name)\\.sh"))] | length;
  def matches_helper($name): helper_mentions($name) > 0;
  def steps: (.steps // [])[];
  def holder_scopes($file;$name):
    if $file==worker and ($name | IN("publish","publish_dispatch","publish_claude")) then {contents:"write","id-token":"write"}
    elif $file==worker and $name=="publish_worker" then {contents:"write",packages:"write",attestations:"write","id-token":"write"}
    elif $file==backfill and $name=="reserve_releases" then {contents:"write"}
    else null end;
  def step_key:
    if has("id") then .id
    elif .name=="Publish the attested distribution version tag" then .name
    else "" end;
  def unique_site($job;$step):
    ($step|step_key) as $key |
    $key!="" and ([$job|steps|select(step_key==$key)]|length)==1;
  def helper_modes($file;$job;$id;$name):
    if $name=="release-package-notes" and $file==worker then
      ({
        "publish/pi_envoy_notes_origin":["origin pi-envoy"],
        "publish/pi_legion_notes_origin":["origin pi-legion"],
        "publish/pi_envoy_notes":["verify pi-envoy"],
        "publish/pi_legion_notes":["verify pi-legion"],
        "publish/pi_envoy":["verify pi-envoy","prepare pi-envoy"],
        "publish/pi_legion":["verify pi-legion","prepare pi-legion"],
        "publish_dispatch/pi_dispatch_origins":["origin pi-dispatch"],
        "publish_dispatch/pi_dispatch_notes":["verify pi-dispatch"],
        "publish_dispatch/pi_dispatch":["verify pi-dispatch","prepare pi-dispatch"],
        "publish_claude/claude_notes_origin":["origin claude-envoy"],
        "publish_claude/claude_notes":["verify claude-envoy"],
        "publish_claude/claude":["verify claude-envoy"],
        "publish/codex_notes_origin":["origin codex-envoy"],
        "publish/codex_notes":["verify codex-envoy"],
        "publish/codex":["verify codex-envoy","prepare codex-envoy"],
        "publish/pi_cipher_notes_origin":["origin pi-cipher"],
        "publish/pi_cipher_notes":["verify pi-cipher"],
        "publish/pi_cipher":["verify pi-cipher","prepare pi-cipher"],
        "publish/claude_code_cipher_notes_origin":["origin claude-code-cipher"],
        "publish/claude_code_cipher_notes":["verify claude-code-cipher"],
        "publish/claude_code_cipher":["verify claude-code-cipher","prepare claude-code-cipher"],
        "publish/codex_cipher_notes_origin":["origin codex-cipher"],
        "publish/codex_cipher_notes":["verify codex-cipher"],
        "publish/codex_cipher":["verify codex-cipher","prepare codex-cipher"],
        "publish/claude_code_dispatch_notes_origin":["origin claude-code-dispatch"],
        "publish/claude_code_dispatch_notes":["verify claude-code-dispatch"],
        "publish/claude_code_dispatch":["verify claude-code-dispatch","prepare claude-code-dispatch"],
        "publish/codex_dispatch_notes_origin":["origin codex-dispatch"],
        "publish/codex_dispatch_notes":["verify codex-dispatch"],
        "publish/codex_dispatch":["verify codex-dispatch","prepare codex-dispatch"],
        "publish_claude/claude_release":["prepare claude-envoy"]
      } | .[$job+"/"+$id] // [])
    elif $file==worker and $job=="publish_worker" then
      if $name=="release-legion-artifacts" then
        {select_legion_assets:["select"],legion_assets:["verify"]}[$id] // []
      elif $name=="release-worker-draft" then
        if $id=="legion_finish" then ["finish"]
        elif $id|IN("worker_attest_source","legion_attest_source","worker_release_attest_source","worker","legion_release")
        then ["guard-unpublished"] else [] end
      elif $name=="release-worker-tip" and ($id|IN("worker_source","worker_version","repaired")) then [""]
      elif $name=="release-distribution" then
        {dist_held:["check"],dist_layout:["layout"],dist_attest_source:["attest"],
         "Publish the attested distribution version tag":["publish"]}[$id] // []
      else [] end
    elif $file==backfill and $job=="reserve_releases" and $id=="reserve" and $name=="release-worker-tip" then [""]
    else [] end;
  def helper_apply($file;$job;$name;$step):
    helper_modes($file;$job;($step|step_key);$name) as $modes |
    ("\"\\$(?:GITHUB_WORKSPACE|\\{GITHUB_WORKSPACE\\})/\\.github/scripts/\($name)\\.sh\"") as $path |
    ($modes|length)>0 and ($step|helper_mentions($name))==($modes|length) and
    (if $modes==[""] then
      ([$step.run | join_continuations | scan($path+"(?=[[:blank:]]*\\))")] | length)==1
    else
      [$step.run | join_continuations |
        scan($path+"[[:blank:]]+("+($modes|unique|join("|"))+")(?=[[:space:];&|)]|$)") | .[0]]==$modes
    end);
  def local_action($doc;$uses):
    ($uses | sub("^\\./"; "")) as $base |
    $doc[$base+"/action.yml"] // $doc[$base+"/action.yaml"] // error("cannot read credentialed composite action \($uses)");
  def composite_steps($doc;$items;$seen):
    if ($seen | length) > 12 then error("composite actions exceed credential-validation depth") else
      $items[]? as $step | ($step.uses // "") as $uses |
      $step,
      (if ($uses | startswith("./")) and ($seen | index($uses) | not) then
         (local_action($doc;$uses).runs.steps // []) as $nested |
         composite_steps($doc;$nested;$seen+[$uses])
       else empty end)
    end;
  def scope($job;$expected): ($job.permissions==$expected and $job."cache-mode"=="none");
  def readiness:
    [
    "!cancelled() && steps.validated.outcome == '\''success'\'' && steps.source.outcome == '\''success'\'' &&",
    "needs.freshness.result == '\''success'\'' && fromJSON(inputs.builds).daemon_rollback.result == '\''success'\'' &&",
    "steps.source.outputs.current == '\''true'\'' && steps.source.outputs.pi_envoy == '\''true'\'' &&",
    "steps.source.outputs.pi_legion == '\''true'\'' && steps.source.outputs.pi_dispatch == '\''true'\'' && steps.source.outputs.claude == '\''true'\'' &&",
    "((env.LEGION_STATE == '\''skipped'\'' && env.PREVIOUS != '\''0.0.0'\'') ||",
    "(env.LEGION_STATE == '\''reserved'\'' && fromJSON(inputs.builds).worker_image.result == '\''success'\'' &&",
    "fromJSON(env.RELEASE_PACKAGE_PLAN).legion_embed_ready)) &&",
    "(env.PI_ENVOY_STATE == '\''skipped'\'' || (env.PI_ENVOY_STATE == '\''reserved'\'' && steps.pi_envoy.outcome == '\''success'\'')) &&",
    "(env.PI_LEGION_STATE == '\''skipped'\'' || (env.PI_LEGION_STATE == '\''reserved'\'' && steps.pi_legion.outcome == '\''success'\'')) &&",
    "(env.PI_DISPATCH_STATE == '\''skipped'\'' || (env.PI_DISPATCH_STATE == '\''reserved'\'' &&",
    "needs.publish_dispatch.result == '\''success'\'' && needs.publish_dispatch.outputs.published == '\''true'\'')) &&",
    "(env.CLAUDE_STATE == '\''skipped'\'' ||",
    "(env.CLAUDE_STATE == '\''reserved'\'' && steps.claude_package.outcome == '\''success'\'' &&",
    "needs.publish_claude.result == '\''success'\'' && needs.publish_claude.outputs.published == '\''true'\''))"
    ] | join(" ");
  def publish_ready:
    "[[ $CHECKED_TIP =~ ^[0-9a-f]{40}$ && $WORKER_RELEASE_KEY =~ ^[0-9a-f]{40}$ ]]\n" +
    "printf '\''ready=true\\ntip=%s\\nrelease_key=%s\\n'\'' \"$CHECKED_TIP\" \"$WORKER_RELEASE_KEY\" >> \"$GITHUB_OUTPUT\"\n";
  def unpublished_guard: "\"$GITHUB_WORKSPACE/.github/scripts/release-worker-draft.sh\" guard-unpublished \"legion-v$LEGION\"";
  def main_tip_guard: "test \"$(\"$GITHUB_WORKSPACE/.github/scripts/release-worker-tip.sh\")\" = true";
  def bound_tip: .env.CHECKED_TIP == "${{ needs.publish.outputs.worker_tip }}";
  def includes_cancel_check: .if | normalize | startswith("!cancelled() &&");
  def reader:
    .permissions == {contents:"read"} and
    (has("environment") or has("secrets") or has("concurrency") | not) and
    (tostring | test("(?i)secrets\\s*(\\.|\\[)|tojson\\s*\\(\\s*secrets") | not) and
    all(.steps[] | select((.uses // "") | test("(?i)^actions/checkout@")); .with."persist-credentials" == false) and
    (.steps[-1] | .run == ".github/scripts/release-push.sh no-credential" and (has("if") | not));
  def proof_subjects:
    {
      worker_attest:{"subject-name":"${{ env.WORKER_IMAGE }}","subject-digest":"${{ env.WORKER_DIGEST }}"},
      legion_attest:{"subject-path":"assets/*.tar.gz"},
      worker_release_attest:{"subject-path":"${{ runner.temp }}/worker-release-binding.json"},
      legion_draft_attest:{"subject-path":"${{ runner.temp }}/worker-draft-receipt.json"},
      dist_attest:{"subject-name":"${{ env.DIST_IMAGE }}","subject-digest":"${{ env.DIST_DIGEST }}"}
    };
  def proof_action: "actions/attest-build-provenance@4d101475d8b20a2381f78447822ac1eab6504dd8";
  # Exact canonical step inventories admit only the reviewed shell bodies,
  # actions, conditions and inputs. Unsupported shell spellings fail closed.
  def package_signatures: {
    "package/publish":"2ecd9c82254b127374ca3e8048aa631dadb57d830163fd16f0120d48854be672",
    "package/publish_dispatch":"443373919937f29a34cc340eb6ffd16e27bcc21d7ca71c40352a8ca5b88d0ccc",
    "package/publish_claude":"7dc8ff6e51d1ed13cfc815f8689de88fb9d94736ebe6a7bba0c47928a757a680"
  };
  def uses_terms:
    any(.. | strings;
      test("(?i)secrets\\s*(\\.\\s*private_name_terms\\b|\\[\\s*[\"\u0027]private_name_terms[\"\u0027]\\s*\\])|tojson\\s*\\(\\s*secrets\\s*\\)"));
  (if length == 0 then error("release credential policy enumerated no workflow or action inputs") else from_entries end) as $doc |
  ($doc[release] // {}) as $release |
  ($doc[worker] // {}) as $worker |
  ($doc[backfill] // {}) as $backfill |
  ([$worker.jobs.publish_dispatch?, $release.jobs.notice_baseline?, $backfill.on.workflow_call.inputs.notices?] | any(.[]; .!=null)) as $modern |
  ($release.jobs.plan_and_reserve // {}) as $planning |
  ({
    (worker+"/publish"):"release-publish-worker",
    (worker+"/publish_worker"):"release-publish-legion",
    (listener+"/publish"):"release-publish-listener",
    (infra+"/publish"):"release-publish-infra"
  } + (if $modern then {
    (release+"/publish"):"release-production",
    (release+"/repair_worker_alias"):"release-publish-legion",
    (worker+"/publish_dispatch"):"release-publish-pi-dispatch",
    (worker+"/publish_claude"):"release-publish-claude-envoy",
    (listener+"/publish_test_images"):"release-publish-test-images"
  } else {} end)) as $holders |
  (
    ($release.concurrency // {}) as $outer |
    if $outer != (if $modern then queue($old_group|sub("^release-packages-";"release-packages-build-")|sub("\\|\\| \u0027main\u0027\\)";"|| github.sha)"))
                  else {group:$old_group,"cancel-in-progress":false} end) then
      if $modern then at(release;"release.yaml must keep the exact separate urgent and ordinary build lanes, with ordinary builds keyed by commit, no cancellation and the full queue")
      else at(release;"release.yaml must hold one fixed group for push runs, a second fixed group for push runs whose commit message ends with the line Release-Lane: urgent, neither of which cancels the running one and each keeping only the newest waiting one (cancel-in-progress: false, no queue), and a group by run id for each manual run") end
    else empty end
  ), (
    ($backfill.on.workflow_call // {}) as $call |
    if $modern then
      if ($call | keys) != ["inputs","outputs"] or $call.inputs != {notices:{type:"string",required:true}} or
         $planning.needs != ["notice_baseline","notice_previous","notice_current"] or
         $planning.with != {notices:"${{ toJSON(needs) }}"} then
        at(backfill;"planning must accept only its own read-only notice evidence from the locked caller")
      else empty end
    else
      (if ($call|keys)!=["outputs"] then at(backfill;"job '\''plan_releases'\'' planning may declare only workflow_call outputs, no inputs or secrets") else empty end),
      (if ($planning | has("needs") or has("with")) then at(release;"job '\''plan_and_reserve'\'' must call planning with contents: write only, a planning-compatible cache ceiling, no secrets, dependencies, inputs or matrix") else empty end)
    end
  ), (
    $doc | to_entries[] | select(.key | startswith(".github/workflows/")) | . as $flow |
    ($flow.value.jobs // {}) | to_entries[] | . as $node | $node.value as $job | ($job | group) as $group |
    ($flow.key+"/"+$node.key) as $slot |
    (if ($group | contains("release-publish-")) and $holders[$slot] != $group then
      at($flow.key;"job '\''\($node.key)'\'' must not hold a signer'\''s queue; each signer'\''s job '\''publish'\'' alone holds its own, and the worker'\''s publish_worker alone holds release-publish-legion")
    elif ($group | contains("release-packages-")) and $holders[$slot] != $group then
      at($flow.key;"job '\''\($node.key)'\'' must not hold the group of release.yaml'\''s runs, which only a whole run holds")
    elif $modern and $holders[$slot]!=null and $job.concurrency!=queue($holders[$slot]) then
      at($flow.key;"job '\''\($node.key)'\'' must hold \($holders[$slot]) without cancellation and with a full queue")
    elif ($job.uses // "" | IN("./.github/workflows/worker-image.yaml","./.github/workflows/release-envoy-infra.yaml","./.github/workflows/release-envoy-listener.yaml")) and
      ($job|has("concurrency")) and ($slot != (release+"/publish") or ($modern|not)) then
      at($flow.key;"job '\''\($node.key)'\'' must call the signer from its production workflow with only its allowed scopes")
    else empty end),
    (if credentialed($job;$flow.value) then
       ($job | steps) as $step |
       (if ($step | upload) and
           (($modern and $flow.key==backfill and $node.key=="reserve_releases" and scope($job;{contents:"write"}) and ($step|receipt))|not) then
         at($flow.key;"job '\''\($node.key)'\'' may upload only the exact reservation receipt with its pinned action")
       else empty end),
       (helpers[] as $helper | select($step | matches_helper($helper)) |
          holder_scopes($flow.key;$node.key) as $expected |
          if ($modern|not) or $expected==null or (scope($job;$expected)|not) or
             (unique_site($job;$step)|not) or (helper_apply($flow.key;$node.key;$helper;$step)|not) then
            at($flow.key;"job '\''\($node.key)'\'' has an unauthorized \($helper) operation or credential scope; approved helper step IDs must be unique")
          else empty end),
       (if ($step.uses // "" | startswith("./")) then
          ($step.uses as $uses | (local_action($doc;$uses).runs.steps // []) as $nested |
           composite_steps($doc;$nested;[$uses]) |
           . as $child | if upload or any(helpers[]; . as $h | $child | matches_helper($h)) then
             at($flow.key;"job '\''\($node.key)'\'' may not invoke an extended credential capability through a composite action")
           else empty end)
        else empty end)
     else empty end)
  ), (
    if $modern then
    (if $release.jobs.publish.uses==("./"+worker) and $release.jobs.publish.with=={builds:"${{ toJSON(needs) }}"} and
        $release.jobs.publish.concurrency==queue("release-production") and
        ([ $doc | to_entries[] | select(.key|startswith(".github/workflows/")) | . as $flow |
           .value.jobs // {} | to_entries[] | select(.value.uses == ("./"+worker)) | $flow.key+"/"+.key ] == [release+"/publish"])
     then empty else at(release;"publication must call worker-image.yaml only from the locked publish job") end),
      ($worker.jobs.publish_worker // {}) as $signer |
      ($worker.jobs.publish // {}) as $publish |
      ($worker.jobs.publish_claude // {}) as $pair |
      ($worker.jobs.freshness // {}) as $freshness |
      ($backfill.jobs.reserve_releases // {}) as $reserve |
      (if scope($freshness;{contents:"read"}) and ($freshness | (has("environment") or has("secrets") or has("needs") or has("concurrency"))|not) and
        ($freshness.steps[-1] | .run==".github/scripts/release-push.sh no-credential" and (has("if")|not)) then empty
       else at(worker;"freshness must finish read-only before any publication credential is used") end),
      (if ($release.jobs.notice_baseline | reader) and
        all([["notice_previous","needs.notice_baseline.outputs.baseline"],["notice_current","github.sha"]][];
          .[0] as $id | .[1] as $commit | $release.jobs[$id] |
          .permissions=={contents:"read"} and .needs=="notice_baseline" and
          .uses=="./.github/workflows/release-worker-notice.yaml" and .with=={commit:"${{ \($commit) }}"} and
          (has("environment") or has("secrets") or has("concurrency") | not)) and
        ($doc[".github/workflows/release-worker-notice.yaml"] |
          .permissions=={} and (.on|keys)==["workflow_call"] and
          .on.workflow_call.inputs=={commit:{type:"string",required:true}} and
          (.jobs|keys)==["measure"] and (.jobs.measure|reader) and .jobs.measure."cache-mode"=="read") and
        ($doc[".github/workflows/release-sibling-freshness.yaml"] |
          .permissions=={} and (.on|keys)==["workflow_call"] and (.jobs|keys)==["freshness"] and
          (.jobs.freshness|reader) and .jobs.freshness."cache-mode"=="none") then empty
       else at(release;"notice and sibling proof callers may only run in the authorized read-only build scopes") end),
      (if $backfill.jobs.plan_releases.outputs.artifact_attempt=="${{ github.run_attempt }}" and
        any($reserve.steps[]; .id=="reserve" and .env.PLAN_ATTEMPT=="${{ needs.plan_releases.outputs.artifact_attempt }}" and
          (.run | contains("release-current-source.sh\" --newer-reservations")))
     then empty else at(backfill;"reservation retries must compare the original planning attempt and recheck newer tags") end),
    (if $publish.needs==["freshness","publish_claude","publish_dispatch"] and
         $publish.outputs=={worker:"${{ steps.worker_ready.outputs.ready }}",worker_tip:"${{ steps.worker_ready.outputs.tip }}",worker_release_key:"${{ steps.worker_ready.outputs.release_key }}"} and
         $pair.outputs.published=="${{ steps.claude_release.outcome == '\''success'\'' }}" and
         $pair.needs=="freshness" and
     $worker.jobs.publish_dispatch.outputs=={published:"${{ steps.verified_pi_dispatch.outcome == '\''success'\'' && steps.pi_dispatch.outcome == '\''success'\'' && steps.pi_dispatch.outputs.published == '\''true'\'' }}"} and
         any($pair.steps[]; .id=="claude_release" and
           (.if|normalize)=="!cancelled() && steps.source.outcome == '\''success'\'' && steps.source.outputs.claude == '\''true'\'' && steps.claude.outcome == '\''success'\''") and
         any($publish.steps[]; .id=="worker_ready" and (.if|normalize)==readiness and
            .env=={CHECKED_TIP:"${{ needs.freshness.outputs.tip }}",WORKER_RELEASE_KEY:"${{ needs.freshness.outputs.worker_release_key }}"} and
            .run==publish_ready) then empty
       else at(worker;"publish must return checked-tip and release-key readiness only after rollback and the verified Dispatch and Claude results") end),
      (if all(package_signatures | to_entries[]; $doc[.key]==.value) and
         all(["publish_dispatch","publish_claude"][]; $worker.jobs[.] |
           .needs=="freshness" and scope(.;{contents:"write","id-token":"write"}) and
           .environment=={name:"release",deployment:false}) then empty
       else at(worker;"each independent package writer requires its own valid source before the approved publication steps; the package step inventory does not match") end),
  (if ($worker | uses_terms | not) then empty
   else at(worker;"the worker workflow must not use private-name credentials") end),
      (if $doc["worker/installed-bundle-scan"]=="28f56e1e36877dd8488119fdfc81200b11598a80f40b95bbe625955937451ced" then empty
       else at(worker;"worker provenance requires the exact installed Claude and Codex checks, inputs and predecessor") end),
      (if $signer.needs=="publish" and
         ($signer.if|normalize)=="always() && !cancelled() && (needs.publish.result == '\''success'\'' || needs.publish.result == '\''failure'\'') && needs.publish.outputs.worker == '\''true'\''" and
         any($signer.steps[]; .id=="worker_source" and .env.CHECKED_TIP=="${{ needs.publish.outputs.worker_tip }}" and .env.WORKER_RELEASE_KEY=="${{ needs.publish.outputs.worker_release_key }}") then empty
       else at(worker;"worker writes require uncancelled verified readiness and the relayed tip and release key") end),
      (if all(["worker_attest_source","legion_attest_source","worker_release_attest_source"][];
         . as $id | any($signer.steps[]; .id==$id and .env.CHECKED_TIP=="${{ needs.publish.outputs.worker_tip }}" and
            .run=="\"$GITHUB_WORKSPACE/.github/scripts/release-worker-draft.sh\" guard-unpublished \"legion-v$LEGION\"\n")) and
         all([["worker_attest","worker_attest_source"],["legion_attest","legion_attest_source"],["worker_release_attest","worker_release_attest_source"]][];
         . as $names | any($signer.steps[]; .id==$names[0] and (.if|normalize|endswith("steps.\($names[1]).outcome == '\''success'\''")))) then empty
       else at(worker;"each worker or archive attestation requires the real successful unpublished-tip readback") end),
      (if
         any($signer.steps[]; .id=="worker" and bound_tip and includes_cancel_check and (.run|startswith(unpublished_guard + "\n"))) and
         any($signer.steps[]; .id=="legion_release" and bound_tip and includes_cancel_check and
           (.run | split("\n") | index(unpublished_guard) as $guard |
            [to_entries[] | select(.value|contains("release-create.sh\" --worker-draft ")) | .key] as $writes |
            $guard!=null and ($writes|length)==1 and $guard<$writes[0])) and
         any($signer.steps[]; .id=="legion_finish" and bound_tip and includes_cancel_check and
           (.run|endswith("\"$GITHUB_WORKSPACE/.github/scripts/release-worker-draft.sh\" finish \"legion-v$LEGION\" \"$DRAFT_ID\" assets/*\n"))) and
         all(["worker_version","repaired"][]; . as $id | any($signer.steps[];
           .id==$id and bound_tip and includes_cancel_check and (.run|startswith(main_tip_guard + "\n")))) and
         any($signer.steps[]; .name=="Publish the attested distribution version tag" and bound_tip and includes_cancel_check and
           .run=="\"$GITHUB_WORKSPACE/.github/scripts/release-distribution.sh\" publish")
       then empty else at(worker;"each final worker, release and distribution write must use the relayed tip and its real live guard") end),
      (if ([$signer.steps[] | select((.uses // "") | ascii_downcase | startswith("actions/attest-build-provenance@"))] as $proofs |
        ($proofs | length)==(proof_subjects|length) and all($proofs[]; .uses==proof_action) and
        ($proofs | map({key:.id,value:.with}) | from_entries)==proof_subjects) and
        ($release.jobs.dist_build | .name=="dist_build / dist_build" and .permissions=={contents:"read"} and
          .outputs.origin=="${{ steps.origin.outputs.origin }}") and
        $doc["worker/distribution"]=="85d4cb6d6448f6c25beca2073cd6a37459572ca2363ddd2fc6b97641fa2d2925" and
        any($signer.steps[]; .id=="dist_archive" and
          .uses=="actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333" and
          .with."artifact-ids"=="${{ steps.dist_held.outputs.ids }}" and
          .with."digest-mismatch"=="error" and .with."skip-decompress"==true) then empty
       else at(worker;"worker provenance subjects and distribution artifact identities must match the approved signer inputs") end),
      (if ([$reserve | steps | select(upload)] | length)==1 and any($reserve | steps; receipt) then empty
       else at(backfill;"the exact worker reservation receipt must be kept from its original reservation job") end)
    else empty end
  )
'); then
  printf '::error::Could not read the native release credential policy inputs.\n' >&2
  exit 1
fi
if [[ -n $failures ]]; then
  printf '%s\n' "$failures" >&2
  exit 1
fi
