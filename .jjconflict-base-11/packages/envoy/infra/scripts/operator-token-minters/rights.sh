# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order

RIGHTS_TABLE='
create - serviceaccounts token named
impersonate - serviceaccounts - named
impersonate - users - cluster
impersonate - groups - cluster
escalate rbac.authorization.k8s.io roles - ns
bind rbac.authorization.k8s.io roles - ns
escalate rbac.authorization.k8s.io clusterroles - cluster
bind rbac.authorization.k8s.io clusterroles - ns
patch rbac.authorization.k8s.io roles - ns
update rbac.authorization.k8s.io roles - ns
patch rbac.authorization.k8s.io clusterroles - cluster
update rbac.authorization.k8s.io clusterroles - cluster
create rbac.authorization.k8s.io rolebindings - ns
patch rbac.authorization.k8s.io rolebindings - ns
update rbac.authorization.k8s.io rolebindings - ns
create rbac.authorization.k8s.io clusterrolebindings - cluster
patch rbac.authorization.k8s.io clusterrolebindings - cluster
update rbac.authorization.k8s.io clusterrolebindings - cluster
create - pods exec ns
create - pods attach ns
create - pods portforward ns
get - pods exec ns
get - pods attach ns
get - pods portforward ns
create - pods - ns
patch - pods - ns
update - pods - ns
create - replicationcontrollers - ns
patch - replicationcontrollers - ns
update - replicationcontrollers - ns
create - nodes proxy cluster
get - nodes proxy cluster
patch - pods ephemeralcontainers ns
update - pods ephemeralcontainers ns
create apps deployments - ns
patch apps deployments - ns
update apps deployments - ns
create apps replicasets - ns
patch apps replicasets - ns
update apps replicasets - ns
create apps statefulsets - ns
patch apps statefulsets - ns
update apps statefulsets - ns
create apps daemonsets - ns
patch apps daemonsets - ns
update apps daemonsets - ns
create batch jobs - ns
patch batch jobs - ns
update batch jobs - ns
create batch cronjobs - ns
patch batch cronjobs - ns
update batch cronjobs - ns
get - secrets - ns
list - secrets - ns
watch - secrets - ns
create - secrets - ns
patch - secrets - ns
'
ADMISSION_ALWAYS=(mutatingwebhookconfigurations validatingwebhookconfigurations)
ADMISSION_CODE_RIGHTS=""
CSR_CREATE="create certificatesigningrequests.certificates.k8s.io cluster-wide"
CSR_SIGNER_PREFIX="approve signers.certificates.k8s.io "
CSR_ANY_SIGNER="${CSR_SIGNER_PREFIX}of any name cluster-wide"
NODE_CLIENT_RIGHTS=""
CONTAINER_PERMISSIONS=(
  container.serviceAccounts.createToken container.clusters.impersonate
  container.roles.escalate container.roles.bind container.clusterRoles.escalate container.clusterRoles.bind
  container.roleBindings.create container.roleBindings.update container.clusterRoleBindings.create
  container.clusterRoleBindings.update container.pods.exec container.pods.attach container.pods.portForward
  container.pods.create container.pods.update container.replicationControllers.create
  container.replicationControllers.update container.nodes.proxy container.deployments.create container.deployments.update
  container.replicaSets.create container.replicaSets.update container.statefulSets.create
  container.statefulSets.update container.daemonSets.create container.daemonSets.update container.jobs.create
  container.jobs.update container.cronJobs.create container.cronJobs.update container.secrets.get
  container.secrets.list container.namespaces.create container.serviceAccounts.create
  container.mutatingWebhookConfigurations.create container.mutatingWebhookConfigurations.update
  container.validatingWebhookConfigurations.create container.validatingWebhookConfigurations.update
  container.certificateSigningRequests.approve container.clusters.update container.secrets.create
  container.secrets.update container.namespaces.update container.serviceAccounts.update
)
GSA_PERMISSIONS=(
  iam.serviceAccounts.getAccessToken iam.serviceAccounts.getOpenIdToken iam.serviceAccounts.signJwt
  iam.serviceAccounts.signBlob iam.serviceAccounts.actAs iam.serviceAccounts.implicitDelegation
  iam.serviceAccountKeys.create
)
IAM_WRITE_PERMISSIONS=(resourcemanager.projects.setIamPolicy resourcemanager.folders.setIamPolicy
  resourcemanager.organizations.setIamPolicy iam.serviceAccounts.setIamPolicy secretmanager.secrets.setIamPolicy
  iam.roles.update)
MEMBER_PERMISSIONS=(container.namespaces.create container.namespaces.update container.serviceAccounts.create
  container.serviceAccounts.update container.pods.create container.pods.update
  container.clusters.impersonate container.clusterRoles.bind container.clusterRoles.escalate
  container.clusterRoleBindings.create container.clusterRoleBindings.update container.roles.bind
  container.roles.escalate container.roleBindings.create container.roleBindings.update container.nodes.proxy
  container.mutatingWebhookConfigurations.create container.mutatingWebhookConfigurations.update
  container.validatingWebhookConfigurations.create container.validatingWebhookConfigurations.update
  container.certificateSigningRequests.approve container.clusters.update
  "${IAM_WRITE_PERMISSIONS[@]}")
SQL_PERMISSIONS=(cloudsql.users.create cloudsql.users.update)
DEPLOYMENT_MANAGER_PERMISSIONS=(deploymentmanager.deployments.create deploymentmanager.deployments.update)
FLEET_PERMISSIONS=(gkehub.memberships.create gkehub.memberships.update gkehub.namespaces.create gkehub.namespaces.update
  gkehub.rbacrolebindings.create gkehub.rbacrolebindings.update gkehub.membershipbindings.create
  gkehub.membershipbindings.update gkehub.scopes.create gkehub.scopes.update gkehub.scopes.setIamPolicy
  gkehub.features.create gkehub.features.update)
granting_role() {
  case "$1" in
    container.*) GRANTING_ROLE=roles/container.admin ;;
    resourcemanager.projects.setIamPolicy) GRANTING_ROLE=roles/resourcemanager.projectIamAdmin ;;
    resourcemanager.folders.setIamPolicy) GRANTING_ROLE=roles/resourcemanager.folderIamAdmin ;;
    resourcemanager.organizations.setIamPolicy) GRANTING_ROLE=roles/resourcemanager.organizationAdmin ;;
    iam.serviceAccounts.setIamPolicy) GRANTING_ROLE=roles/iam.serviceAccountAdmin ;;
    secretmanager.secrets.setIamPolicy) GRANTING_ROLE=roles/secretmanager.admin ;;
    iam.roles.update) GRANTING_ROLE=roles/iam.roleAdmin ;;
    iam.serviceAccounts.actAs) GRANTING_ROLE=roles/iam.serviceAccountUser ;;
    iam.serviceAccountKeys.*) GRANTING_ROLE=roles/iam.serviceAccountKeyAdmin ;;
    iam.serviceAccounts.*) GRANTING_ROLE=roles/iam.serviceAccountTokenCreator ;;
    cloudsql.*) GRANTING_ROLE=roles/cloudsql.admin ;;
    secretmanager.*) GRANTING_ROLE=roles/secretmanager.secretAccessor ;;
    storage.*) GRANTING_ROLE=roles/storage.objectViewer ;;
    gkehub.*) GRANTING_ROLE=roles/gkehub.admin ;;
    deploymentmanager.*) GRANTING_ROLE=roles/deploymentmanager.editor ;;
  esac
}

RIGHTS_DB="" RIGHTS_DB_GUARD="" CODE_BASE_RIGHTS=""
read_rights() {
  local rr_lines
  mapfile -t rr_lines <"$1"
  [ "${#rr_lines[@]}" -eq 1 ] && [[ "${rr_lines[0]}" == "["* ]] || return 1
  printf -v "$2" '%s' "${rr_lines[0]}"
}
join_rights() {
  local jr_name="$1" jr_file="$WORK/join-rights.$BASHPID" jr_n=0 jr_arg jr_vars="" jr_args=() jr_acc jr_status=0
  shift
  for jr_arg in "$@"; do
    printf '%s' "$jr_arg" >"$jr_file.$jr_n"
    jr_args+=(--slurpfile "r$jr_n" "$jr_file.$jr_n")
    jr_vars+="${jr_vars:+, }\$r$jr_n"
    jr_n=$((jr_n + 1))
  done
  if jq -n -c -L "$LIB" "${jr_args[@]}" 'include "rec";
    ['"$jr_vars"'] as $all
    | if all($all[]; is_one_array(.)) then [$all[][0][]] | once_by_key
      else "" | halt_error(10) end' >"$jr_file.out" 2>/dev/null; then
    # shellcheck disable=SC2229 # jr_name names the caller's variable, which read sets
    IFS= read -r "$jr_name" <"$jr_file.out"
    return 0
  fi
  jr_acc="$1"
  shift
  for jr_arg in "$@"; do
    jr_status=0
    jr_acc="$(with_rights "$jr_acc" "$jr_arg")" || jr_status=$?
  done
  printf -v "$jr_name" '%s' "$jr_acc"
  return "$jr_status"
}
TABLE_JSON=""
printf -v GUARDED_LINES '%s\n' "${GUARDED[@]}"
GUARDED_LINES="${GUARDED_LINES%$'\n'}"
GUARD_RIGHTS=""
printf -v GUARDED_TEXT '%s, ' "${GUARDED[@]}"
GUARDED_TEXT="${GUARDED_TEXT%, }"
