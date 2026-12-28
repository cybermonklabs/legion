# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

agent_facts() {
  item_gsa
  case "$1" in
    clusters-update) alone "$project_res" container.clusters.update ;;
    secrets-create) alone "$project_res" container.secrets.create ;;
    cloud-build)
      holder="serviceAccount:service-$number@gcp-sa-cloudbuild.iam.gserviceaccount.com"
      iam "$project_res" roles/container.admin "$holder"
      finds_with "container.serviceAccounts.createToken," " on $project_res through roles/container.admin, granted at $project_res"
      ;;
    unknown-agent)
      holder="serviceAccount:service-999999999999@container-engine-robot.iam.gserviceaccount.com"
      iam "$project_res" roles/container.admin "$holder"
      wants_start "FINDING $holder: container.serviceAccounts.createToken,"
      finds_with "" "(the service agent of project number 999999999999, none of the projects this check reads)"
      ;;
    gke-agent)
      holder=""
      prints_nothing
      iam "$project_res" roles/container.admin "serviceAccount:service-$number@container-engine-robot.iam.gserviceaccount.com"
      ;;
    member-agent)
      holder=""
      prints_nothing
      need_cluster grade-cluster
      iam "$grade_res" roles/container.admin "serviceAccount:service-222222222222@container-engine-robot.iam.gserviceaccount.com"
      ;;
    workload-identity)
      need_cluster grade-cluster
      cluster_admin grade-cluster "$(user_subject "$grade_ci")"
      owns "FINDING serviceAccount:$grade_ci: "
      add_sa operator-cluster ci runner
      iam "$grade_ci_res" roles/iam.workloadIdentityUser "serviceAccount:$project.svc.id.goog[ci/runner]"
      owns "FINDING serviceAccount:$project.svc.id.goog[ci/runner]: "
      holds operator-cluster legion "create||pods||ci|"
      finds_with "create pods in ci, so it can become system:serviceaccount:ci:runner" ""
      ;;
    deployment-manager)
      iam "$project_res" roles/deploymentmanager.editor "$holder"
      finds "deploymentmanager.deployments.create, deploymentmanager.deployments.update on $project_res through roles/deploymentmanager.editor, granted at $project_res, by which Deployment Manager creates a deployment's resources as the project's Google APIs service agent, which holds roles/editor there"
      ;;
  esac
  [ -z "$holder" ] || owns "FINDING $holder: "
}
if row bq bs cb cd ch dm; then
  shared 1 "a right held by a Google service account" agent_facts clusters-update secrets-create cloud-build unknown-agent workload-identity deployment-manager
  passed "(bq) container.clusters.update held by an agent's Google service account exits 1"
  passed "(bs) container.secrets.create held by an agent's Google service account exits 1"
  passed "(cb) another product's service agent holding roles/container.admin exits 1"
  passed "(cd) rv11: who can become the Workload Identity member of an RBAC finding's Google account exits 1 naming it"
  passed "(ch) GKE's service agent of an unknown project number holding roles/container.admin exits 1 naming the number"
  passed "(dm) an agent's Google service account that may make or change a Deployment Manager deployment exits 1 naming it and the route"
fi

if row cb ch; then
  shared 0 "GKE's own service agents holding roles/container.admin" agent_facts gke-agent member-agent
  passed "(cb) GKE's service agent holding roles/container.admin exits 0"
  passed "(ch) GKE's service agent of a fleet member's project holding roles/container.admin there exits 0"
fi

if row cb; then
  cb_agent="service-$number@gcp-sa-cloudbuild.iam.gserviceaccount.com"
  base_world
  iam "$project_res" roles/container.admin "serviceAccount:$cb_agent"
  run --service-agent "$cb_agent"
  want_status 0 "the Cloud Build service agent named by --service-agent"
  passed "(cb) another product's service agent that --service-agent names exits 0"
fi

if row dm; then
  base_world
  iam "$project_res" roles/deploymentmanager.editor "serviceAccount:$worker_gsa"
  dm_copy="$temporary_dir/copy-without-dm-$$"
  rm -rf "$dm_copy"
  mkdir -p "$dm_copy"
  cp "$check" "$dm_copy/operator-token-minters.sh"
  cp -r --no-preserve=mode "$(dirname "$check")/operator-token-minters" "$dm_copy/"
  sed -i '/^live_iam dm$/d' "$dm_copy/operator-token-minters/step-gke-iam.sh"
  ! grep -qx 'live_iam dm' "$dm_copy/operator-token-minters/step-gke-iam.sh" || fail "the test could not take the step out of its copy"
  run_script="$dm_copy/operator-token-minters.sh" run
  want_status 0 "the holder of roles/deploymentmanager.editor, read by a copy without the step"
  passed "(dm) a copy of the check without the Deployment Manager step misses its holder"
fi

readonly dm_step="live: Deployment Manager on project $project"
unread_facts() {
  case "$1" in
    refused-analysis)
      : >"$world/refuse-analyze"
      wants_start "UNKNOWN $dm_step: Policy Analyzer refused the analysis"
      owns "UNKNOWN live: "
      ;;
    misspelt)
      edit_roles '.["roles/deploymentmanager.editor"] -= ["deploymentmanager.deployments.update"]'
      wants "UNKNOWN permission names: deploymentmanager.deployments.update is not in roles/deploymentmanager.editor's includedPermissions, so no check that names it can find a holder"
      ;;
    not-json)
      printf '%s\n' 'not JSON' >"$world/describe/role-roles%2Fiam.serviceAccountUser"
      wants_with "UNKNOWN permission names: gcloud iam roles describe roles/iam.serviceAccountUser answered no JSON role: jq: parse error: " \
        "Invalid numeric literal at line 1, column 4"
      ;;
  esac
}
if row dh; then
  shared 2 "a role's description that is not JSON" unread_facts not-json
  ! has_prefix "PASS permission names: " || fail "a role's description that is not JSON: the permission names passed"
  passed "(dh) a role's description that is not JSON reads UNKNOWN in the permission names naming jq's parse error, exit 2"
fi

if row dm; then
  shared 2 "a permission name that its role does not hold, or a refused analysis" unread_facts misspelt refused-analysis
  passed "(dm) a permission name that its role does not hold reads UNKNOWN"
  passed "(dm) a refused analysis reads UNKNOWN in the Deployment Manager step"
fi

if row dj; then
  base_world
  dj_what="a Policy Analyzer answer that is not JSON"
  dj_bin="$temporary_dir/dj-bin"
  rm -rf "$dj_bin"
  mkdir -p "$dj_bin"
  printf '#!%s\nfor arg in "$@"; do\n  case "$arg" in --full-resource-name=%q | --full-resource-name=%q) echo "not JSON"; exit 0 ;; esac\ndone\nexec %q "$@"\n' \
    "$BASH" "$gsa_res" "$sql_res" "$fake_bin/gcloud" >"$dj_bin/gcloud"
  chmod +x "$dj_bin/gcloud"
  printf 'PATH=%q:"$PATH"\nexec bash %q "$@"\n' "$dj_bin" "$check" >"$temporary_dir/check-dj.sh"
  run_script="$temporary_dir/check-dj.sh" run
  want_status 2 "$dj_what"
  for dj_step in "live: minters of $gsa" "live: hold writers: Cloud SQL users of example-instance"; do
    want_line_with "UNKNOWN $dj_step: the analysis is not the JSON Policy Analyzer answers: jq: parse error: " \
      "Invalid numeric literal at line 1, column 4" "$dj_what ($dj_step)"
    ! has_prefix "PASS $dj_step: " || fail "$dj_what: the step $dj_step passed"
  done
  for dj_step in "live: GKE IAM on project $project" "live: Deployment Manager on project $project" \
    "live: minters of the broker account $broker" \
    "live: who can register a cluster to, or write namespaces and RBAC on, the fleet of project $project" \
    "live: hold writers: Secret example-db/broker-db-login" "live: hold writers: the broker program's state in gs://example-state" \
    "live: hold writers: the signing key hold-signing-example"; do
    want_text "PASS $dj_step: " "$dj_what, beside it: $dj_step"
  done
  passed "(dj) a Policy Analyzer answer that is not JSON for the operator's account and for the broker's instance reads UNKNOWN in each of those steps naming jq's parse error, the other analyses passing, exit 2"
fi
