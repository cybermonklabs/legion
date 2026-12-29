# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

member_iam_permissions=(container.namespaces.update container.serviceAccounts.update container.pods.update
  container.clusters.impersonate container.clusterRoles.bind container.clusterRoles.escalate
  container.clusterRoleBindings.create container.clusterRoleBindings.update container.roles.bind container.roles.escalate
  container.roleBindings.create container.roleBindings.update container.nodes.proxy container.mutatingWebhookConfigurations.create
  container.mutatingWebhookConfigurations.update container.validatingWebhookConfigurations.create
  container.validatingWebhookConfigurations.update container.certificateSigningRequests.approve container.clusters.update
  resourcemanager.projects.setIamPolicy
  resourcemanager.folders.setIamPolicy resourcemanager.organizations.setIamPolicy iam.serviceAccounts.setIamPolicy
  secretmanager.secrets.setIamPolicy iam.roles.update)

gsa_facts() {
  local webhook
  item_gsa
  case "$1" in
    project-iam-admin)
      iam "$project_res" roles/resourcemanager.projectIamAdmin "$holder"
      finds "resourcemanager.projects.setIamPolicy on $project_res through roles/resourcemanager.projectIamAdmin, granted at $project_res"
      ;;
    account-policy) alone "$gsa_res" iam.serviceAccounts.setIamPolicy ;;
    key-policy) alone "$signing_res" secretmanager.secrets.setIamPolicy ;;
    organization-policy) alone "$org_res" resourcemanager.organizations.setIamPolicy ;;
    role-update) alone "$project_res" iam.roles.update ;;
    webhooks)
      for webhook in mutating validating; do
        alone "$project_res" "container.${webhook}WebhookConfigurations.create" "container.${webhook}WebhookConfigurations.update"
      done
      ;;
    approve) alone "$project_res" container.certificateSigningRequests.approve ;;
    fleet)
      alone "$project_res" gkehub.namespaces.create gkehub.namespaces.update gkehub.rbacrolebindings.create \
        gkehub.rbacrolebindings.update gkehub.membershipbindings.create gkehub.membershipbindings.update gkehub.scopes.create \
        gkehub.scopes.update gkehub.scopes.setIamPolicy gkehub.features.create gkehub.features.update
      ;;
  esac
  owns "FINDING $holder: "
}
member_facts() {
  need_cluster grade-cluster
  item_gsa example-grade
  case "$1" in
    each-permission) alone "$grade_res" "${member_iam_permissions[@]}" ;;
    project-iam-admin)
      iam "$grade_res" roles/resourcemanager.projectIamAdmin "$holder"
      finds "resourcemanager.projects.setIamPolicy on $grade_res through roles/resourcemanager.projectIamAdmin, granted at $grade_res"
      ;;
    binder)
      role "projects/$project/roles/binder" container.clusterRoleBindings.create container.clusterRoles.bind
      iam "$grade_res" "projects/$project/roles/binder" "$holder"
      finds "container.clusterRoles.bind, container.clusterRoleBindings.create on $grade_res through projects/$project/roles/binder, granted at $grade_res"
      ;;
    minter)
      item_gsa
      cluster_admin grade-cluster "$(user_subject "$grade_ci")"
      iam "$grade_ci_res" roles/iam.serviceAccountTokenCreator "$holder"
      finds_with "iam.serviceAccounts.getAccessToken," " on $grade_ci_res through roles/iam.serviceAccountTokenCreator, granted at $grade_ci_res"
      owns "FINDING serviceAccount:$grade_ci: "
      ;;
    folder-iam-admin)
      mkdir -p "$world/ancestors"
      jq -n '[{id: "example-grade", type: "project"}, {id: "200", type: "folder"}, {id: "100", type: "organization"}]' >"$world/ancestors/example-grade.json"
      iam "//cloudresourcemanager.googleapis.com/folders/200" roles/resourcemanager.folderIamAdmin "$holder"
      finds "resourcemanager.folders.setIamPolicy on //cloudresourcemanager.googleapis.com/folders/200 through roles/resourcemanager.folderIamAdmin, granted at //cloudresourcemanager.googleapis.com/folders/200"
      ;;
  esac
  owns "FINDING $holder: "
}
if row ah bh bk bl; then
  shared 1 "a right held by a Google service account" gsa_facts project-iam-admin account-policy key-policy organization-policy role-update \
    webhooks approve fleet
  passed "(ah) a holder of roles/resourcemanager.projectIamAdmin is a finding"
  passed "(ah) a holder of each IAM-writing permission over a checked resource is a finding"
  passed "(bh) container.mutatingWebhookConfigurations.create and update and container.validatingWebhookConfigurations.create and update, each held by an agent's Google service account through a role granting it alone, are each a finding naming it"
  passed "(bk) container.certificateSigningRequests.approve held by an agent's Google service account exits 1"
  passed "(bl) each fleet namespace, RBAC, scope and feature permission, held on the pool project by an agent's Google service account through a role granting it alone, is a finding naming it"
fi

if row at av au; then
  shared 1 "a right on a fleet member's project held by a Google service account" member_facts each-permission project-iam-admin binder folder-iam-admin
  passed "(at) each of the ${#member_iam_permissions[@]} member permissions, held by grade-ci on a fleet member's project through a role granting it alone, is a finding naming it"
  passed "(av) grade-ci holding roles/resourcemanager.projectIamAdmin, or a role with container.clusterRoleBindings.create and container.clusterRoles.bind, on a fleet member's project exits 1"
  passed "(au) a holder of setIamPolicy on the folder above a fleet member's project exits 1"
fi

if row bn; then
  shared 1 "a minter of an RBAC finding's Google service account" member_facts minter
  ! has_prefix "PASS live: minters of $grade_ci, which an RBAC finding names: " || fail "the step that found the minting of grade-ci's token passed"
  passed "(bn) an agent's Google service account that may mint the token of grade-ci, an RBAC finding, exits 1 naming it"
fi
