# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

declares() {
  local role_kind="$1" ns="$2" kind=ClusterRoleBinding at=""
  [ -z "$ns" ] || kind=RoleBinding at="$ns/"
  edit "$world/render.json" '(if $ns == "" then {} else {namespace: $ns} end) as $in | .items += [
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: $role_kind, metadata: ({name: "\($item)-role"} + (if $role_kind == "Role" then $in else {} end)), rules: $rules},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: $kind, metadata: ({name: $item} + $in),
     roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: $role_kind, name: "\($item)-role"},
     subjects: [{kind: "ServiceAccount", name: $item, namespace: "legion"}]}]' \
    --arg item "$item" --arg role_kind "$role_kind" --arg kind "$kind" --arg ns "$ns" --argjson rules "$3"
  holder="system:serviceaccount:legion:$item" holder_at=", declared by $kind $at$item"
}
code_facts() {
  case "$1" in
    live-refused)
      refuse_live
      wants_start "UNKNOWN live: RBAC on operator-cluster: the API server refused the review"
      owns "UNKNOWN live: "
      ;;
    pod-runner)
      declares ClusterRole envoy-operator '[{"apiGroups": ["", "apps"], "resources": ["pods", "deployments"], "verbs": ["create"]}]'
      finds "create pods in envoy-operator" "create deployments.apps in envoy-operator"
      ;;
    preview-binding)
      edit "$world/preview.json" '.steps += [{op: "same", urn: "urn:pulumi:example::iam::gcp:projects/iAMMember:IAMMember::ci-container",
    newState: {type: "gcp:projects/iAMMember:IAMMember", inputs: {project: "example-project", role: "roles/container.admin", member: "serviceAccount:ci-runner@example-project.iam.gserviceaccount.com"}}}]'
      local from="on $project_res through roles/container.admin, declared by urn:pulumi:example::iam::gcp:projects/iAMMember:IAMMember::ci-container"
      wants_with "FINDING serviceAccount:$ci_gsa: container.serviceAccounts.createToken," " $from"
      wants "FINDING serviceAccount:$ci_gsa: container.secrets.get $from"
      ;;
    names-limited)
      declares ClusterRole "" '[{"apiGroups": [""], "resources": ["groups"], "verbs": ["impersonate"], "resourceNames": ["system:masters"]},
        {"apiGroups": ["rbac.authorization.k8s.io"], "resources": ["clusterroles"], "verbs": ["escalate"], "resourceNames": ["view"]}]'
      finds "impersonate groups system:masters cluster-wide" "escalate clusterroles.rbac.authorization.k8s.io view cluster-wide"
      ;;
    binding-writer)
      declares ClusterRole envoy-operator '[{"apiGroups": ["rbac.authorization.k8s.io"], "resources": ["clusterroles"], "verbs": ["bind"], "resourceNames": ["cluster-admin"]},
        {"apiGroups": ["rbac.authorization.k8s.io"], "resources": ["rolebindings"], "verbs": ["update", "patch"], "resourceNames": ["envoy-operator-runtime"]}]'
      finds "bind clusterroles.rbac.authorization.k8s.io cluster-admin in envoy-operator" \
        "update rolebindings.rbac.authorization.k8s.io envoy-operator-runtime in envoy-operator" \
        "patch rolebindings.rbac.authorization.k8s.io envoy-operator-runtime in envoy-operator"
      ;;
    db-binder)
      declares ClusterRole example-db '[{"apiGroups": ["rbac.authorization.k8s.io"], "resources": ["clusterroles"], "verbs": ["bind"]}]'
      finds "bind clusterroles.rbac.authorization.k8s.io in example-db"
      ;;
    db-binder-named)
      declares ClusterRole example-db '[{"apiGroups": ["rbac.authorization.k8s.io"], "resources": ["clusterroles"], "verbs": ["bind"], "resourceNames": ["secret-reader"]}]'
      finds "bind clusterroles.rbac.authorization.k8s.io secret-reader in example-db"
      ;;
    webhook-updater)
      declares ClusterRole "" '[{"apiGroups": ["admissionregistration.k8s.io"], "resources": ["mutatingwebhookconfigurations"], "verbs": ["update"], "resourceNames": ["existing-webhook"]}]'
      finds "update mutatingwebhookconfigurations.admissionregistration.k8s.io existing-webhook cluster-wide"
      ;;
    broker-patcher)
      declares Role secrets-broker '[{"apiGroups": ["apps"], "resources": ["deployments"], "verbs": ["patch"], "resourceNames": ["secrets-broker"]}]'
      finds "patch deployments.apps secrets-broker in secrets-broker"
      ;;
    wide-writer)
      declares ClusterRole "" '[{"apiGroups": [""], "resources": ["namespaces"], "verbs": ["create"]},
        {"apiGroups": ["admissionregistration.k8s.io"], "resources": ["mutatingwebhookconfigurations"], "verbs": ["create"]},
        {"apiGroups": ["certificates.k8s.io"], "resources": ["certificatesigningrequests"], "verbs": ["create"]},
        {"apiGroups": ["certificates.k8s.io"], "resources": ["certificatesigningrequests/approval"], "verbs": ["patch"]},
        {"apiGroups": ["certificates.k8s.io"], "resources": ["signers"], "verbs": ["approve"], "resourceNames": ["kubernetes.io/kube-apiserver-client"]}]'
      finds "create namespaces cluster-wide" "create mutatingwebhookconfigurations.admissionregistration.k8s.io cluster-wide"
      wants "FINDING $holder: create certificatesigningrequests, patch certificatesigningrequests/approval and approve signers kubernetes.io/kube-apiserver-client cluster-wide, so it can have the cluster sign it a client certificate for a user, group or node it names, declared by the renders"
      ;;
    unheld-role)
      edit "$world/render.json" '.items += [
        {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding", metadata: {name: "sessions-edit"},
         roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "edit"},
         subjects: [{kind: "Group", name: "system:serviceaccounts:legion"}]}]'
      wants_start "UNKNOWN code: RBAC: ClusterRoleBinding sessions-edit binds group:system:serviceaccounts:legion to ClusterRole edit, which the render does not hold"
      ;;
    unknown-member)
      edit "$world/preview.json" '.steps += [{op: "create", urn: "urn:pulumi:example::iam::gcp:serviceaccount/iAMMember:IAMMember::new-minter",
    newState: {type: "gcp:serviceaccount/iAMMember:IAMMember", inputs: {serviceAccountId: "projects/example-project/serviceAccounts/envoy-operator@example-project.iam.gserviceaccount.com",
      role: "roles/iam.serviceAccountTokenCreator", member: "04da6b54-80e4-46f7-96ec-b56ff0331ba9"}}}]'
      wants_start "UNKNOWN code: IAM: urn:pulumi:example::iam::gcp:serviceaccount/iAMMember:IAMMember::new-minter: the preview does not know its member"
      ;;
    unread-type)
      edit "$world/preview.json" '.steps += [{op: "same", urn: "urn:pulumi:example::iam::gcp:storage/defaultObjectAccessControl:DefaultObjectAccessControl::state",
    newState: {type: "gcp:storage/defaultObjectAccessControl:DefaultObjectAccessControl", inputs: {bucket: "example-state", entity: "allAuthenticatedUsers", role: "READER"}}}]'
      wants_start "UNKNOWN code: IAM: urn:pulumi:example::iam::gcp:storage/defaultObjectAccessControl:DefaultObjectAccessControl::state: the check does not read gcp:storage/defaultObjectAccessControl:DefaultObjectAccessControl"
      ;;
  esac
}
if row p ap be bw ca; then
  shared 1 "a grant the renders or a preview declare, with every live step refused" code_facts live-refused pod-runner preview-binding names-limited \
    binding-writer db-binder db-binder-named webhook-updater broker-patcher wide-writer
  passed "(p) a grant the RBAC render declares is a finding with every live step refused"
  passed "(p) a binding an IAM preview declares is a finding with every live step refused"
  passed "(ap) a render's rule limited by resourceNames on impersonate or escalate is a finding naming the names"
  passed "(be) a render's rule limited by resourceNames on bind, or on update or patch of a binding, is a finding naming the names"
  passed "(be) a render's bind of clusterroles in a namespace outside the guarded ones, outright or by name, is a finding naming that namespace"
  passed "(bw) a render's rule limited by resourceNames on any asked right, a webhook configuration's update in a ClusterRole and a Deployment's patch in a Role included, is a finding naming the names"
  passed "(ca) a render's guard right, admission right and certificate chain are each a finding, the chain as one"
fi

if row p; then
  shared 2 "a declaration this check cannot read" code_facts live-refused unheld-role unknown-member unread-type
  passed "(p) a binding to a role the render does not hold reads UNKNOWN"
  passed "(p) a binding whose member the preview does not know reads UNKNOWN"
  passed "(p) an IAM resource type the check does not read reads UNKNOWN"

  base_world
  mapfile -t args < <(args_without --rbac-render --iam-preview)
  run_only "${args[@]}"
  want_status 2 "no render and no preview"
  want_text "UNKNOWN code: RBAC: no --rbac-render" "no render"
  want_text "UNKNOWN code: IAM: no --iam-preview" "no preview"
  passed "(p) a run given no render and no preview reads both code steps UNKNOWN"
fi

if row af; then
  base_world
  edit "$world/render.json" '.items += [{apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding",
    metadata: {name: "admins", namespace: "envoy-operator"},
    roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "cluster-admin"},
    subjects: [{apiGroup: "rbac.authorization.k8s.io", kind: "Group", name: "cluster-admins@example.com"}]}]'
  run
  want_status 0 "a render binding the Group cluster-admins@example.com to cluster-admin"
  [ "$(count_prefix 'FINDING ')" -eq 0 ] || fail "a render binding the Group cluster-admins@example.com to cluster-admin: a finding"
  passed "(af) a render binding a Group other than Kubernetes' own to cluster-admin exits 0 while Google Groups for RBAC is off, as the live steps judge it"
fi

uid_code_urn="urn:pulumi:example::iam::gcp:serviceaccount/iAMMember:IAMMember::broker-by-uid"
uid_code_right="iam.serviceAccounts.getAccessToken, iam.serviceAccounts.getOpenIdToken on $broker_res through roles/iam.workloadIdentityUser, declared by $uid_code_urn"
if row up uq ur; then
  uid_world
  sa_uid operator-cluster legion worker "$other_uid"
  : >"$world/clusters/operator-cluster/refuse-serviceaccount-read"
  refuse_live
  run
  mapfile -t baseline < <(awk '/^(FINDING|UNKNOWN) /' <<<"$output")

  uid_world
  refuse_live
  broker_member_step broker-by-uid "$(uid_member "$broker_uid")"
  run
  want_status 2 "a preview giving the broker's member by UID its workload binding"
  want_lines "a preview giving the broker's member by UID its workload binding" "FINDING UNKNOWN" ${baseline[@]+"${baseline[@]}"}
  want_text "PASS code: IAM: " "a preview giving the broker's member by UID its workload binding"
  passed "(up) a preview giving the broker's member by UID roles/iam.workloadIdentityUser on the broker's account passes code: IAM"

  uid_world
  sa_uid operator-cluster legion worker "$other_uid"
  refuse_live
  member="$(uid_member "$other_uid")"
  broker_member_step broker-by-uid "$member"
  run
  want_status 1 "a preview giving a member by another UID the broker's workload binding"
  want_lines "a preview giving a member by another UID the broker's workload binding" "FINDING UNKNOWN" ${baseline[@]+"${baseline[@]}"} \
    "FINDING $member: $uid_code_right"
  passed "(uq) a preview giving a member by another UID roles/iam.workloadIdentityUser on the broker's account is a finding"

  uid_world
  : >"$world/clusters/operator-cluster/refuse-serviceaccount-read"
  refuse_live
  member="$(uid_member "$broker_uid")"
  broker_member_step broker-by-uid "$member"
  run
  want_status 2 "a preview giving the broker's member by UID its workload binding, the UID unread"
  want_lines "a preview giving the broker's member by UID its workload binding, the UID unread" "FINDING UNKNOWN" ${baseline[@]+"${baseline[@]}"} \
    "$(uid_unknown "code: IAM" "$uid_code_right" "$member" "$uid_refused")"
  ! has_prefix "PASS code: IAM: " || fail "a preview giving the broker's member by UID its workload binding, the UID unread: code: IAM passed"
  passed "(ur) with the broker's UID unread, a preview giving its member by UID the broker's workload binding reads UNKNOWN on code: IAM naming the resource, the member and why"
fi
