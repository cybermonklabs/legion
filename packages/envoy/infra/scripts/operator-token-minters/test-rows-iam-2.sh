# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

iam_writer_shared() {
  local item i=0 what="the $# IAM-writing permissions, each held on its resource by perm-<its place>"
  base_world
  for item in "$@"; do
    i=$((i + 1))
    plant_permissions "${item#*=}" "serviceAccount:perm-$i@$project.iam.gserviceaccount.com" "${item%%=*}"
  done
  run
  want_own_principals "$what"
  want_planted "$what" lines
  want_recorded "$what"
}
if row ah; then
  base_world
  iam "$project_res" roles/resourcemanager.projectIamAdmin "serviceAccount:$ci_gsa"
  run
  want_status 1 "a CI account holding roles/resourcemanager.projectIamAdmin"
  want_line "FINDING serviceAccount:$ci_gsa: resourcemanager.projects.setIamPolicy on $project_res through roles/resourcemanager.projectIamAdmin, granted at $project_res" \
    "a CI account holding roles/resourcemanager.projectIamAdmin"
  passed "(ah) a holder of roles/resourcemanager.projectIamAdmin is a finding"

  iam_writer_shared "iam.serviceAccounts.setIamPolicy=$gsa_res" "secretmanager.secrets.setIamPolicy=$signing_res" \
    "resourcemanager.organizations.setIamPolicy=$org_res" "iam.roles.update=$project_res"
  passed "(ah) a holder of each IAM-writing permission over a checked resource is a finding"
fi

member_iam_permissions=(container.namespaces.update container.serviceAccounts.update container.pods.update
  container.clusters.impersonate container.clusterRoles.bind container.clusterRoles.escalate
  container.clusterRoleBindings.create container.clusterRoleBindings.update container.roles.bind container.roles.escalate
  container.roleBindings.create container.roleBindings.update container.nodes.proxy container.mutatingWebhookConfigurations.create
  container.mutatingWebhookConfigurations.update container.validatingWebhookConfigurations.create
  container.validatingWebhookConfigurations.update container.certificateSigningRequests.approve container.clusters.update
  resourcemanager.projects.setIamPolicy
  resourcemanager.folders.setIamPolicy resourcemanager.organizations.setIamPolicy iam.serviceAccounts.setIamPolicy
  secretmanager.secrets.setIamPolicy iam.roles.update)
if row at; then
  base_world
  grade_member
  plant_permissions "$grade_res" "serviceAccount:$grade_ci" "${member_iam_permissions[@]}"
  run
  want_planted "grade-ci holding each member permission through a role of its own on the fleet member's project" lines
  passed "(at) each of the ${#member_iam_permissions[@]} member permissions, held by grade-ci on a fleet member's project through a role granting it alone, is a finding naming it"
fi

member_role_row() {
  local role_name="${1%%=*}" held="${1#*=}"
  base_world
  grade_member
  [ "$role_name" != binder ] || {
    role_name="projects/$project/roles/binder"
    role "$role_name" container.clusterRoleBindings.create container.clusterRoles.bind
  }
  iam "$grade_res" "$role_name" "serviceAccount:$grade_ci"
  run
  want_status 1 "grade-ci holding $role_name on the fleet member's project"
  want_line "FINDING serviceAccount:$grade_ci: $held on $grade_res through $role_name, granted at $grade_res" \
    "grade-ci holding $role_name on the fleet member's project"
}
if row av; then
  each member_role_row "roles/resourcemanager.projectIamAdmin=resourcemanager.projects.setIamPolicy" \
    "binder=container.clusterRoles.bind, container.clusterRoleBindings.create"
  passed "(av) grade-ci holding roles/resourcemanager.projectIamAdmin, or a role with container.clusterRoleBindings.create and container.clusterRoles.bind, on a fleet member's project exits 1"
fi

if row au; then
  base_world
  grade_member
  mkdir -p "$world/ancestors"
  jq -n '[{id: "example-grade", type: "project"}, {id: "200", type: "folder"}, {id: "100", type: "organization"}]' >"$world/ancestors/example-grade.json"
  iam "//cloudresourcemanager.googleapis.com/folders/200" roles/resourcemanager.folderIamAdmin "serviceAccount:$grade_ci"
  run
  want_status 1 "grade-ci holding roles/resourcemanager.folderIamAdmin on the folder above a fleet member's project"
  want_line "FINDING serviceAccount:$grade_ci: resourcemanager.folders.setIamPolicy on //cloudresourcemanager.googleapis.com/folders/200 through roles/resourcemanager.folderIamAdmin, granted at //cloudresourcemanager.googleapis.com/folders/200" \
    "grade-ci holding roles/resourcemanager.folderIamAdmin on the folder above a fleet member's project"
  passed "(au) a holder of setIamPolicy on the folder above a fleet member's project exits 1"
fi

if row bh; then
  new_container_rows container.mutatingWebhookConfigurations.create container.mutatingWebhookConfigurations.update \
    container.validatingWebhookConfigurations.create container.validatingWebhookConfigurations.update
  passed "(bh) container.mutatingWebhookConfigurations.create and update and container.validatingWebhookConfigurations.create and update, each held by an agent's Google service account through a role granting it alone, are each a finding naming it"
fi

if row bk; then
  new_container_rows container.certificateSigningRequests.approve
  passed "(bk) container.certificateSigningRequests.approve held by an agent's Google service account exits 1"
fi

if row bl; then
  new_container_rows gkehub.namespaces.create gkehub.namespaces.update gkehub.rbacrolebindings.create \
    gkehub.rbacrolebindings.update gkehub.membershipbindings.create gkehub.membershipbindings.update gkehub.scopes.create \
    gkehub.scopes.update gkehub.scopes.setIamPolicy gkehub.features.create gkehub.features.update
  passed "(bl) each fleet namespace, RBAC, scope and feature permission, held on the pool project by an agent's Google service account through a role granting it alone, is a finding naming it"
fi

if row bn; then
  base_world
  grade_member
  cluster_admin grade-cluster "$(user_subject "$grade_ci")"
  iam "$grade_ci_res" roles/iam.serviceAccountTokenCreator "serviceAccount:$worker_gsa"
  run
  want_status 1 "an agent's account that may mint grade-ci's token"
  want_text "FINDING serviceAccount:$worker_gsa: iam.serviceAccounts.getAccessToken," "an agent's account that may mint grade-ci's token"
  want_text " on $grade_ci_res through roles/iam.serviceAccountTokenCreator, granted at $grade_ci_res" "an agent's account that may mint grade-ci's token"
  ! has_prefix "PASS live: minters of $grade_ci, which an RBAC finding names: " || fail "the step that found worker's minting of grade-ci's token passed"
  passed "(bn) an agent's Google service account that may mint the token of grade-ci, an RBAC finding, exits 1 naming it"
fi
