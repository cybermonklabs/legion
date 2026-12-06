# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# operator-token-minters/test-rows-iam-8.sh: the rows of operator-token-minters.test.sh on Google
# IAM: a group on a standing path, the renders bucket's writers, and the broker's Workload Identity
# principal. Sourced by the test after its world and helpers; its header says what the fakes model.
# The rows:
#
#   (gp) a Policy Analyzer group path expanded to a service account is still a finding naming that
#        account; a stub that drops expanded members misses it;
#   (gr) a group holding a checked permission is a finding as the group, whatever its members: with
#        no member, with an accepted member alone (GKE's service agent), and declared by a preview
#        while every live step is refused, where the code step names it and does not pass; a copy
#        that judges a group by its members alone misses the last two (its controls);
#   (rw) the renders bucket's writers: the applier and the four writers each under its own object's
#        condition pass; a person, and a person in a group, holding storage.admin there are each a
#        finding naming the person; another account with storage.admin there, a
#        writer without its condition or with another object's, an expanded group holding a service
#        account, and a writer the preview declares without its condition are each a finding naming
#        it; an answer without the applier, an empty answer and a refused one read UNKNOWN, and so do
#        renders given without --renders-bucket or without --renders-admin; no render, no step. The
#        renders project's Cloud Run service agent holding roles/run.serviceAgent is accepted, for
#        this step alone, and printed with its role; the same agent of another project, and an
#        account of another project named service-<the renders project's number>, are findings (its
#        controls); so is a holder of storage.managedFolders.setIamPolicy alone; a run without
#        --renders-project, or whose project number cannot be read, reads UNKNOWN;
#   (wp) the broker's Workload Identity principal (principal://…/subject/ns/<ns>/sa/<name> of
#        --broker-workload) holding roles/iam.serviceAccountTokenCreator on the operator's account is
#        a finding naming the open route until INFRA-840's grant door exists, as the broker's
#        account's grant is (row o), and so is the broker's member by UID once its UID is read;
#        another namespace's principal holding the same role, and the broker's principal holding
#        another role there, are findings without that note; control: a copy that adds the note for
#        the broker's account alone misses it.

# --- (gp) An expanded group member that is a service account is still a finding. ---
if row gp; then
  base_world
  jq -n --arg member "serviceAccount:$worker_gsa" '{"group:cluster-admins@example.com": [$member]}' >"$world/groups.json"
  iam "$project_res" roles/container.admin group:cluster-admins@example.com
  run
  want_status 1 "a service account expanded from a group"
  want_text "FINDING serviceAccount:$worker_gsa:" "a service account expanded from a group"

  OPERATOR_MINTERS_GROUP_STUB=drop run
  want_status 1 "a stub that drops expanded group members"
  ! has_prefix "FINDING serviceAccount:$worker_gsa:" ||
    fail "the group-members stub still named the expanded service account"
  passed "(gp) a service account expanded from a group is a finding, which the stub control misses"
fi

# --- (gr) A group on a standing path is a finding as the group, whatever its members: whoever is
# added to it holds what it holds with no grant and no second person, so a group with no member
# today, or whose one member the reading accepts, is the path itself. A preview's group is the code
# step's finding too, so no group is left to a live step that may not run (every live step refused,
# as on a host with no sign-in). Controls: a copy that judges an expanded or declared group by its
# members alone, as the reading did before, misses the accepted and the declared group. ---
readonly ops_group=group:ops@example.com
group_row() {
  local script="$check"
  base_world
  case "$1" in
    *-control)
      script="$(script_copy "group-by-members-$1")"
      plant "$(dirname "$script")/operator-token-minters/checks.sh" '      case "$how" in' \
        $'      if [ "$how" = expanded ] || [ "$how" = code ]; then VERDICT=skip; return; fi\n      case "$how" in'
      ;;
  esac
  case "$1" in
    empty)
      edit "$world/groups.json" '. + {($g): []}' --arg g "$ops_group"
      iam "$gsa_res" roles/iam.serviceAccountTokenCreator "$ops_group"
      ;;
    accepted | accepted-control)
      edit "$world/groups.json" '. + {($g): [$m]}' --arg g "$ops_group" --arg m "serviceAccount:service-$number@container-engine-robot.iam.gserviceaccount.com"
      iam "$gsa_res" roles/iam.serviceAccountTokenCreator "$ops_group"
      ;;
    code | code-control)
      refuse_live
      edit "$world/preview.json" '.steps += [{op: "same", urn: "urn:pulumi:example::iam::gcp:serviceaccount/iAMMember:IAMMember::ops",
        provider: "example-provider", newState: {urn: "urn:pulumi:example::iam::gcp:serviceaccount/iAMMember:IAMMember::ops", custom: true,
        type: "gcp:serviceaccount/iAMMember:IAMMember",
        inputs: {serviceAccountId: "projects/\($p)/serviceAccounts/\($gsa)", role: "roles/iam.serviceAccountTokenCreator", member: $g}}}]' \
        --arg p "$project" --arg gsa "$gsa" --arg g "$ops_group"
      ;;
  esac
  run_script="$script" run
  local live="FINDING $ops_group: iam.serviceAccounts.getAccessToken, iam.serviceAccounts.getOpenIdToken, iam.serviceAccounts.signJwt, iam.serviceAccounts.signBlob, iam.serviceAccounts.implicitDelegation on $gsa_res through roles/iam.serviceAccountTokenCreator, granted at $gsa_res"
  local declared="FINDING $ops_group: iam.serviceAccounts.getAccessToken, iam.serviceAccounts.getOpenIdToken, iam.serviceAccounts.signJwt, iam.serviceAccounts.signBlob, iam.serviceAccounts.implicitDelegation on $gsa_res through roles/iam.serviceAccountTokenCreator, declared by urn:pulumi:example::iam::gcp:serviceaccount/iAMMember:IAMMember::ops"
  case "$1" in
    empty)
      want_status 1 "a group with no member minting the operator's token"
      want_line "$live (a group the analysis lists no member of: an empty group, or one whose members it could not read; a finding either way)" "a group with no member"
      ;;
    accepted)
      want_status 1 "a group whose one member is GKE's service agent"
      want_line "$live (a group: whoever is added to it holds this, so it is a finding whatever its members; each member is judged too)" \
        "a group whose one member is GKE's service agent"
      ! has_prefix "FINDING serviceAccount:service-$number@container-engine-robot" || fail "a group whose one member is GKE's service agent: the agent is a finding"
      ;;
    code)
      want_status 1 "a preview's group minting the operator's token, every live step refused"
      want_line "$declared (a group: whoever is added to it holds this, so it is a finding whatever its members)" "a preview's group"
      ! has_prefix "PASS code: IAM: " || fail "a preview's group: the code step passed"
      ;;
    accepted-control)
      want_status 0 "the copy judging a group by its members, on a group of GKE's service agent"
      ! has_prefix "FINDING $ops_group: " || fail "the copy judging a group by its members still named the group"
      ;;
    code-control)
      want_status 2 "the copy judging a group by its members, on a preview's group"
      ! has_prefix "FINDING $ops_group: " || fail "the copy judging a group by its members still named the declared group"
      want_text "PASS code: IAM: " "the copy judging a group by its members, on a preview's group"
      ;;
  esac
}
if row gr; then
  each group_row empty accepted code accepted-control code-control
  passed "(gr) a group holding a checked permission is a finding as the group, with no member, with an accepted member alone, and declared by a preview while every live step is refused; a copy judging a group by its members misses the last two"
fi

# --- (rw) The renders bucket's writers. ---
readonly writer_a="${render_writers[0]%%=*}" object_a="${render_writers[0]#*=}" object_b="${render_writers[1]#*=}"
readonly renders_step="live: render writers of gs://$renders_bucket"
render_writer_row() {
  base_world
  case "$1" in
    clean)
      run
      want_status 0 "the applier and the four conditioned writers"
      want_text "PASS $renders_step: " "the applier and the four conditioned writers"
      ;;
    people)
      edit "$world/groups.json" '. + {"group:render-admins@example.com": ["user:admin@example.com"]}'
      iam "$renders_res" roles/storage.admin user:owner@example.com group:render-admins@example.com
      run
      want_status 1 "a person, and a person in a group, with roles/storage.admin on the bucket"
      for person in owner@example.com admin@example.com; do
        want_line "FINDING user:$person: storage.objects.create, storage.objects.delete, storage.objects.update, storage.buckets.setIamPolicy, storage.buckets.update, storage.managedFolders.setIamPolicy on $renders_res through roles/storage.admin, granted at $renders_res" \
          "$person with roles/storage.admin on the bucket"
      done
      ;;
    stranger)
      iam "$renders_res" roles/storage.admin "serviceAccount:$applier"
      run
      want_status 1 "another account with roles/storage.admin on the bucket"
      want_text "FINDING serviceAccount:$applier: storage.objects.create, storage.objects.delete, storage.objects.update, storage.buckets.setIamPolicy, storage.buckets.update, storage.managedFolders.setIamPolicy on $renders_res through roles/storage.admin" \
        "another account with roles/storage.admin on the bucket"
      ;;
    group)
      edit "$world/groups.json" '. + {"group:render-admins@example.com": ["user:admin@example.com", $m]}' --arg m "serviceAccount:$applier"
      iam "$renders_res" roles/storage.admin group:render-admins@example.com
      run
      want_status 1 "a group holding a service account"
      want_text "FINDING serviceAccount:$applier: storage.objects.create, storage.objects.delete, storage.objects.update, storage.buckets.setIamPolicy, storage.buckets.update, storage.managedFolders.setIamPolicy on $renders_res" \
        "a group holding a service account"
      ;;
    unconditioned)
      iam "$renders_res" roles/example.renderWrite "serviceAccount:$writer_a"
      run
      want_status 1 "a writer's binding without its condition"
      want_text "FINDING serviceAccount:$writer_a: storage.objects.create, storage.objects.delete on $renders_res through roles/example.renderWrite, granted at $renders_res, a render writer whose binding is not held to writes $object_a only" \
        "a writer's binding without its condition"
      ;;
    other-object)
      edit "$world/iam.json" 'map(if .members == [$m] then .condition.expression = $c else . end)' \
        --arg m "serviceAccount:$writer_a" --arg c "$(render_condition "$object_b")"
      run
      want_status 1 "a writer held to another writer's object"
      want_text "FINDING serviceAccount:$writer_a: " "a writer held to another writer's object"
      want_text "(its condition: $(render_condition "$object_b"))" "a writer held to another writer's object"
      ;;
    single-quoted)
      edit "$world/iam.json" 'map(if .members == [$m] then .condition.expression = $c else . end)' \
        --arg m "serviceAccount:$writer_a" --arg c "resource.name == 'projects/_/buckets/$renders_bucket/objects/$object_a'"
      run
      want_status 0 "a writer's condition in single quotes"
      ;;
    code)
      edit "$world/preview.json" '.steps += [
        {op: "same", urn: "urn:pulumi:example::iam::gcp:storage/bucketIAMMember:BucketIAMMember::writer-a", provider: "example-provider",
         newState: {type: "gcp:storage/bucketIAMMember:BucketIAMMember",
                    inputs: {bucket: $b, role: "roles/example.renderWrite", member: $m, condition: {expression: $c, title: "writes"}}}},
        {op: "same", urn: "urn:pulumi:example::iam::gcp:storage/bucketIAMMember:BucketIAMMember::stranger", provider: "example-provider",
         newState: {type: "gcp:storage/bucketIAMMember:BucketIAMMember",
                    inputs: {bucket: $b, role: "roles/example.renderWrite", member: $s}}}]' \
        --arg b "$renders_bucket" --arg m "serviceAccount:$writer_a" --arg c "$(render_condition "$object_a")" --arg s "serviceAccount:$applier"
      run
      want_status 1 "a preview declaring a writer the flags do not name"
      want_text "FINDING serviceAccount:$applier: storage.objects.create, storage.objects.delete on $renders_res through roles/example.renderWrite, declared by urn:pulumi:example::iam::gcp:storage/bucketIAMMember:BucketIAMMember::stranger" \
        "a preview declaring a writer the flags do not name"
      ! has_prefix "FINDING serviceAccount:$writer_a:" || fail "the declared writer under its own condition was a finding"
      ;;
    no-witness)
      unbind "$renders_res" roles/storage.admin
      run
      want_status 2 "an answer that does not list the applier"
      want_text "UNKNOWN $renders_step: the analysis does not list serviceAccount:$renders_admin" "an answer that does not list the applier"
      ;;
    empty)
      printf '%s\n' "$renders_res" >"$world/empty-analysis-of"
      run
      want_status 2 "an empty answer"
      want_text "UNKNOWN $renders_step: the analysis lists no holder of storage.objects.create" "an empty answer"
      ;;
    refused)
      printf '%s\n' "$renders_res" >"$world/refuse-analyze-of"
      run
      want_status 2 "a refused answer"
      want_text "UNKNOWN $renders_step: Policy Analyzer refused the analysis" "a refused answer"
      ;;
    no-bucket)
      local args
      mapfile -t args < <(args_without --renders-bucket)
      run_only "${args[@]}"
      want_status 2 "renders given without --renders-bucket"
      want_text "UNKNOWN live: render writers of the renders bucket: no --renders-bucket" "renders given without --renders-bucket"
      ;;
    no-admin)
      local args
      mapfile -t args < <(args_without --renders-admin)
      run_only "${args[@]}"
      want_status 2 "renders given without --renders-admin"
      want_text "UNKNOWN $renders_step: no --renders-admin" "renders given without --renders-admin"
      ;;
    cloud-run)
      iam "$project_res" roles/run.serviceAgent "serviceAccount:service-$number@serverless-robot-prod.iam.gserviceaccount.com"
      run
      want_status 0 "the renders project's Cloud Run service agent"
      want_line "ACCEPTED serviceAccount:service-$number@serverless-robot-prod.iam.gserviceaccount.com: roles/run.serviceAgent, granted at $project_res, a Google service agent of the renders bucket's project $project (number $number), accepted by $renders_step alone" \
        "the renders project's Cloud Run service agent"
      ;;
    other-agent)
      iam "$project_res" roles/run.serviceAgent "serviceAccount:service-999999999999@serverless-robot-prod.iam.gserviceaccount.com"
      run
      want_status 1 "another project's Cloud Run service agent"
      want_text "FINDING serviceAccount:service-999999999999@serverless-robot-prod.iam.gserviceaccount.com: storage.objects.create, storage.objects.delete, storage.objects.update, storage.buckets.update on $renders_res" \
        "another project's Cloud Run service agent"
      ;;
    lookalike)
      iam "$project_res" roles/run.serviceAgent "serviceAccount:service-$number@example-other.iam.gserviceaccount.com"
      run
      want_status 1 "an account named service-<number> in another project"
      want_text "FINDING serviceAccount:service-$number@example-other.iam.gserviceaccount.com: " "an account named service-<number> in another project"
      ;;
    managed-folder)
      iam "$renders_res" roles/example.folderAdmin "serviceAccount:$applier"
      run
      want_status 1 "a holder of storage.managedFolders.setIamPolicy alone"
      want_text "FINDING serviceAccount:$applier: storage.managedFolders.setIamPolicy on $renders_res through roles/example.folderAdmin" \
        "a holder of storage.managedFolders.setIamPolicy alone"
      ;;
    no-project)
      local args
      mapfile -t args < <(args_without --renders-project)
      run_only "${args[@]}"
      want_status 2 "renders given without --renders-project"
      want_text "UNKNOWN $renders_step: no --renders-project" "renders given without --renders-project"
      ;;
    project-unread)
      run --renders-project example-unread
      want_status 2 "a renders project whose number cannot be read"
      want_text "UNKNOWN $renders_step: the number of the renders bucket's project example-unread cannot be read" \
        "a renders project whose number cannot be read"
      ;;
    no-renders)
      local args
      mapfile -t args < <(args_without --rbac-render --secret-render --iam-preview)
      run_only "${args[@]}"
      ! has_prefix "$renders_step" || fail "the renders step ran with no render given"
      ;;
  esac
}
if row rw; then
  each render_writer_row clean people stranger group unconditioned other-object single-quoted code no-witness empty refused no-bucket no-admin \
    no-renders cloud-run other-agent lookalike managed-folder no-project project-unread
  passed "(rw) the renders bucket's writers are the applier, the four conditioned writers and the bucket project's own service agents; a person, a person in a group, any other holder, a writer off its condition, a declared stranger, another project's agent and a managed folder's policy writer are findings; no applier, an empty or refused answer and a missing flag or project number read UNKNOWN"
fi

# --- (wp) The broker's Workload Identity principal on the operator's account. A deployment binds it
# while the broker does not yet run as its account; it mints the operator's token as the broker's
# account does, with no second person approving each use, so it is a finding as that grant is, and
# names the open route as that grant's does, by its subject form and by its member by UID once the
# broker's UID is read. The control drops the principal's note. ---
broker_principal_of() {
  printf 'principal://iam.googleapis.com/projects/%s/locations/global/workloadIdentityPools/%s.svc.id.goog/subject/ns/%s/sa/%s' \
    "$number" "$project" "$1" "$2"
}
readonly principal_mints="iam.serviceAccounts.getAccessToken, iam.serviceAccounts.getOpenIdToken, iam.serviceAccounts.signJwt, iam.serviceAccounts.signBlob, iam.serviceAccounts.implicitDelegation on $gsa_res through roles/iam.serviceAccountTokenCreator, granted at $gsa_res"
readonly principal_note=", the secrets broker's minting grant: it mints the operator's token with no second person approving each use, an open route until INFRA-840's grant door exists"
broker_principal_row() {
  local copy
  base_world
  case "$1" in
    broker | broker-control)
      iam "$gsa_res" roles/iam.serviceAccountTokenCreator "$(broker_principal_of secrets-broker secrets-broker)"
      if [ "$1" = broker ]; then
        run
        want_status 1 "the broker's principal minting the operator's token"
        want_line "FINDING $(broker_principal_of secrets-broker secrets-broker): $principal_mints$principal_note" \
          "the broker's principal minting the operator's token"
      else
        copy="$(script_copy broker-principal-unnoted)"
        plant "$(dirname "$copy")/operator-token-minters/checks.sh" \
          '      if { { [ -n "$BROKER" ] && [ "$member" = "serviceAccount:$BROKER" ]; } || broker_principal "$member"; } &&' \
          '      if { [ -n "$BROKER" ] && [ "$member" = "serviceAccount:$BROKER" ]; } &&'
        run_script="$copy" run
        want_status 1 "the copy without the principal's note"
        want_line "FINDING $(broker_principal_of secrets-broker secrets-broker): $principal_mints" "the copy without the principal's note"
        ! has_line "FINDING $(broker_principal_of secrets-broker secrets-broker): $principal_mints$principal_note" ||
          fail "the copy without the principal's note still named the open route"
      fi
      ;;
    broker-uid)
      uid_world
      iam "$gsa_res" roles/iam.serviceAccountTokenCreator "$uid_U"
      run
      want_status 1 "the broker's member by UID minting the operator's token"
      want_line "FINDING $uid_U: $principal_mints$principal_note" "the broker's member by UID minting the operator's token"
      ;;
    other-namespace)
      iam "$gsa_res" roles/iam.serviceAccountTokenCreator "$(broker_principal_of legion worker)"
      run
      want_status 1 "another namespace's principal minting the operator's token"
      want_line "FINDING $(broker_principal_of legion worker): $principal_mints" "another namespace's principal minting the operator's token"
      ;;
    other-role)
      iam "$gsa_res" roles/iam.serviceAccountKeyAdmin "$(broker_principal_of secrets-broker secrets-broker)"
      run
      want_status 1 "the broker's principal holding another role on the operator's account"
      want_text "FINDING $(broker_principal_of secrets-broker secrets-broker): " "the broker's principal holding another role on the operator's account"
      ! awk -v p="FINDING $(broker_principal_of secrets-broker secrets-broker): " -v s="$principal_note" \
        'index($0, p) == 1 && index($0, s) > 0 { found = 1 } END { exit !found }' <<<"$output" ||
        fail "the broker's principal holding another role named the minting grant's open route"
      ;;
  esac
}
if row wp; then
  each broker_principal_row broker broker-uid other-namespace other-role broker-control
  passed "(wp) the broker's Workload Identity principal minting the operator's token is a finding naming the open route until INFRA-840's grant door exists, by its subject form and by its member by UID, as are another namespace's principal (no such note) and the broker's holding another role; a copy without the principal's note misses it"
fi
