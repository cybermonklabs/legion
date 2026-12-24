# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

if row p; then
  base_world
  refuse_live
  edit "$world/render.json" '.items += [
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding", metadata: {name: "worker-runs-pods", namespace: "envoy-operator"},
     roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "pod-runner"},
     subjects: [{kind: "ServiceAccount", name: "worker", namespace: "legion"}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRole", metadata: {name: "pod-runner"},
     rules: [{apiGroups: ["", "apps"], resources: ["pods", "deployments"], verbs: ["create"]}]}]'
  run
  want_status 1 "a RoleBinding the render declares"
  want_line "FINDING system:serviceaccount:legion:worker: create pods in envoy-operator, declared by RoleBinding envoy-operator/worker-runs-pods" "the render's grant"
  want_line "FINDING system:serviceaccount:legion:worker: create deployments.apps in envoy-operator, declared by RoleBinding envoy-operator/worker-runs-pods" "the render's grant"
  passed "(p) a grant the RBAC render declares is a finding with every live step refused"

  base_world
  refuse_live
  edit "$world/render.json" '.items += [
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding", metadata: {name: "sessions-edit"},
     roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "edit"},
     subjects: [{kind: "Group", name: "system:serviceaccounts:legion"}]}]'
  run
  want_status 2 "a binding to a role the render does not hold"
  want_text "UNKNOWN code: RBAC: ClusterRoleBinding sessions-edit binds group:system:serviceaccounts:legion to ClusterRole edit, which the render does not hold" \
    "a role the render does not hold"
  passed "(p) a binding to a role the render does not hold reads UNKNOWN"

  base_world
  refuse_live
  edit "$world/preview.json" '.steps += [{op: "same", urn: "urn:pulumi:example::iam::gcp:projects/iAMMember:IAMMember::ci-container",
    newState: {type: "gcp:projects/iAMMember:IAMMember", inputs: {project: "example-project", role: "roles/container.admin", member: "serviceAccount:ci-runner@example-project.iam.gserviceaccount.com"}}}]'
  run
  want_status 1 "a binding an IAM preview declares"
  want_text "FINDING serviceAccount:$ci_gsa: container.serviceAccounts.createToken," "the preview's binding"
  want_text " on $project_res through roles/container.admin, declared by urn:pulumi:example::iam::gcp:projects/iAMMember:IAMMember::ci-container" "the preview's binding"
  passed "(p) a binding an IAM preview declares is a finding with every live step refused"

  base_world
  refuse_live
  edit "$world/preview.json" '.steps += [{op: "create", urn: "urn:pulumi:example::iam::gcp:serviceaccount/iAMMember:IAMMember::new-minter",
    newState: {type: "gcp:serviceaccount/iAMMember:IAMMember", inputs: {serviceAccountId: "projects/example-project/serviceAccounts/envoy-operator@example-project.iam.gserviceaccount.com",
      role: "roles/iam.serviceAccountTokenCreator", member: "04da6b54-80e4-46f7-96ec-b56ff0331ba9"}}}]'
  run
  want_status 2 "a member the preview does not know"
  want_text "UNKNOWN code: IAM: urn:pulumi:example::iam::gcp:serviceaccount/iAMMember:IAMMember::new-minter: the preview does not know its member" \
    "a member the preview does not know"
  passed "(p) a binding whose member the preview does not know reads UNKNOWN"

  base_world
  refuse_live
  edit "$world/preview.json" '.steps += [{op: "same", urn: "urn:pulumi:example::iam::gcp:storage/defaultObjectAccessControl:DefaultObjectAccessControl::state",
    newState: {type: "gcp:storage/defaultObjectAccessControl:DefaultObjectAccessControl", inputs: {bucket: "example-state", entity: "allAuthenticatedUsers", role: "READER"}}}]'
  run
  want_status 2 "an IAM resource type the check does not read"
  want_text "UNKNOWN code: IAM: urn:pulumi:example::iam::gcp:storage/defaultObjectAccessControl:DefaultObjectAccessControl::state: the check does not read gcp:storage/defaultObjectAccessControl:DefaultObjectAccessControl" \
    "an unread type"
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

if row ap; then
  base_world
  refuse_live
  edit "$world/render.json" '.items += [
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRole", metadata: {name: "masters-and-view"},
     rules: [{apiGroups: [""], resources: ["groups"], verbs: ["impersonate"], resourceNames: ["system:masters"]},
             {apiGroups: ["rbac.authorization.k8s.io"], resources: ["clusterroles"], verbs: ["escalate"], resourceNames: ["view"]}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding", metadata: {name: "worker-masters"},
     roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "masters-and-view"},
     subjects: [{kind: "ServiceAccount", name: "worker", namespace: "legion"}]}]'
  run
  want_status 1 "a render's name-limited impersonate and escalate rules"
  want_line "FINDING system:serviceaccount:legion:worker: impersonate groups system:masters cluster-wide, declared by ClusterRoleBinding worker-masters" \
    "a render's name-limited impersonate rule"
  want_line "FINDING system:serviceaccount:legion:worker: escalate clusterroles.rbac.authorization.k8s.io view cluster-wide, declared by ClusterRoleBinding worker-masters" \
    "a render's name-limited escalate rule"
  passed "(ap) a render's rule limited by resourceNames on impersonate or escalate is a finding naming the names"
fi

if row be; then
  base_world
  refuse_live
  edit "$world/render.json" '.items += [
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRole", metadata: {name: "binding-writer"},
     rules: [{apiGroups: ["rbac.authorization.k8s.io"], resources: ["clusterroles"], verbs: ["bind"], resourceNames: ["cluster-admin"]},
             {apiGroups: ["rbac.authorization.k8s.io"], resources: ["rolebindings"], verbs: ["update", "patch"], resourceNames: ["envoy-operator-runtime"]}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding", metadata: {name: "worker-binding-writer", namespace: "envoy-operator"},
     roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "binding-writer"},
     subjects: [{kind: "ServiceAccount", name: "worker", namespace: "legion"}]}]'
  run
  want_status 1 "a render's name-limited bind and binding writes"
  for right in "bind clusterroles.rbac.authorization.k8s.io cluster-admin" "update rolebindings.rbac.authorization.k8s.io envoy-operator-runtime" \
    "patch rolebindings.rbac.authorization.k8s.io envoy-operator-runtime"; do
    want_line "FINDING system:serviceaccount:legion:worker: $right in envoy-operator, declared by RoleBinding envoy-operator/worker-binding-writer" \
      "a render's name-limited $right"
  done
  passed "(be) a render's rule limited by resourceNames on bind, or on update or patch of a binding, is a finding naming the names"

  for named in "" secret-reader; do
    base_world
    refuse_live
    edit "$world/render.json" '.items += [
      {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRole", metadata: {name: "db-binder"},
       rules: [{apiGroups: ["rbac.authorization.k8s.io"], resources: ["clusterroles"], verbs: ["bind"]}
               + (if $n == "" then {} else {resourceNames: [$n]} end)]},
      {apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding", metadata: {name: "worker-db-binder", namespace: "example-db"},
       roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "db-binder"},
       subjects: [{kind: "ServiceAccount", name: "worker", namespace: "legion"}]}]' --arg n "$named"
    run
    want_status 1 "a render's bind of clusterroles in example-db (${named:-unnamed})"
    want_line "FINDING system:serviceaccount:legion:worker: bind clusterroles.rbac.authorization.k8s.io ${named:+$named }in example-db, declared by RoleBinding example-db/worker-db-binder" \
      "a render's bind of clusterroles in example-db (${named:-unnamed})"
  done
  passed "(be) a render's bind of clusterroles in a namespace outside the guarded ones, outright or by name, is a finding naming that namespace"
fi

if row bw; then
  base_world
  refuse_live
  edit "$world/render.json" '.items += [
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRole", metadata: {name: "webhook-updater"},
     rules: [{apiGroups: ["admissionregistration.k8s.io"], resources: ["mutatingwebhookconfigurations"], verbs: ["update"], resourceNames: ["existing-webhook"]}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding", metadata: {name: "worker-webhook-updater"},
     roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "webhook-updater"},
     subjects: [{kind: "ServiceAccount", name: "worker", namespace: "legion"}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "Role", metadata: {name: "broker-patcher", namespace: "secrets-broker"},
     rules: [{apiGroups: ["apps"], resources: ["deployments"], verbs: ["patch"], resourceNames: ["secrets-broker"]}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding", metadata: {name: "worker-broker-patcher", namespace: "secrets-broker"},
     roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "Role", name: "broker-patcher"},
     subjects: [{kind: "ServiceAccount", name: "worker", namespace: "legion"}]}]'
  run
  want_status 1 "a render's name-limited webhook and Deployment writes"
  want_line "FINDING system:serviceaccount:legion:worker: update mutatingwebhookconfigurations.admissionregistration.k8s.io existing-webhook cluster-wide, declared by ClusterRoleBinding worker-webhook-updater" \
    "a render's name-limited webhook update"
  want_line "FINDING system:serviceaccount:legion:worker: patch deployments.apps secrets-broker in secrets-broker, declared by RoleBinding secrets-broker/worker-broker-patcher" \
    "a render's name-limited Deployment patch"
  passed "(bw) a render's rule limited by resourceNames on any asked right, a webhook configuration's update and a Deployment's patch included, is a finding naming the names"
fi

if row ca; then
  base_world
  refuse_live
  edit "$world/render.json" '.items += [
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRole", metadata: {name: "wide-writer"},
     rules: [{apiGroups: [""], resources: ["namespaces"], verbs: ["create"]},
             {apiGroups: ["admissionregistration.k8s.io"], resources: ["mutatingwebhookconfigurations"], verbs: ["create"]},
             {apiGroups: ["certificates.k8s.io"], resources: ["certificatesigningrequests"], verbs: ["create"]},
             {apiGroups: ["certificates.k8s.io"], resources: ["certificatesigningrequests/approval"], verbs: ["patch"]},
             {apiGroups: ["certificates.k8s.io"], resources: ["signers"], verbs: ["approve"], resourceNames: ["kubernetes.io/kube-apiserver-client"]}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding", metadata: {name: "worker-wide-writer"},
     roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "wide-writer"},
     subjects: [{kind: "ServiceAccount", name: "worker", namespace: "legion"}]}]'
  run
  want_status 1 "a render's guard, admission and certificate rights"
  want_line "FINDING system:serviceaccount:legion:worker: create namespaces cluster-wide, declared by ClusterRoleBinding worker-wide-writer" \
    "a render's create namespaces"
  want_line "FINDING system:serviceaccount:legion:worker: create mutatingwebhookconfigurations.admissionregistration.k8s.io cluster-wide, declared by ClusterRoleBinding worker-wide-writer" \
    "a render's create mutatingwebhookconfigurations"
  want_line "FINDING system:serviceaccount:legion:worker: create certificatesigningrequests, patch certificatesigningrequests/approval and approve signers kubernetes.io/kube-apiserver-client cluster-wide, so it can have the cluster sign it a client certificate for a user, group or node it names, declared by the renders" \
    "a render's certificate chain"
  ! has_prefix "FINDING system:serviceaccount:legion:worker: create certificatesigningrequests.certificates.k8s.io" ||
    fail "a render's create certificatesigningrequests is reported alone"
  passed "(ca) a render's guard right, admission right and certificate chain are each a finding, the chain as one"
fi

uid_code_urn="urn:pulumi:example::iam::gcp:serviceaccount/iAMMember:IAMMember::broker-by-uid"
uid_code_right="iam.serviceAccounts.getAccessToken, iam.serviceAccounts.getOpenIdToken on $broker_res through roles/iam.workloadIdentityUser, declared by $uid_code_urn"
uid_code_baseline() {
  run
  mapfile -t baseline < <(awk '/^(FINDING|UNKNOWN) /' <<<"$output")
}

if row up; then
  uid_world
  refuse_live
  uid_code_baseline
  broker_member_step broker-by-uid "$(uid_member "$broker_uid")"
  run
  want_status 2 "a preview giving the broker's member by UID its workload binding"
  want_lines "a preview giving the broker's member by UID its workload binding" "FINDING UNKNOWN" ${baseline[@]+"${baseline[@]}"}
  want_text "PASS code: IAM: " "a preview giving the broker's member by UID its workload binding"
  passed "(up) a preview giving the broker's member by UID roles/iam.workloadIdentityUser on the broker's account passes code: IAM"
fi

if row uq; then
  uid_world
  sa_uid operator-cluster legion worker "$other_uid"
  refuse_live
  uid_code_baseline
  member="$(uid_member "$other_uid")"
  broker_member_step broker-by-uid "$member"
  run
  want_status 1 "a preview giving a member by another UID the broker's workload binding"
  want_lines "a preview giving a member by another UID the broker's workload binding" "FINDING UNKNOWN" ${baseline[@]+"${baseline[@]}"} \
    "FINDING $member: $uid_code_right"
  passed "(uq) a preview giving a member by another UID roles/iam.workloadIdentityUser on the broker's account is a finding"
fi

if row ur; then
  uid_world
  : >"$world/clusters/operator-cluster/refuse-serviceaccount-read"
  refuse_live
  uid_code_baseline
  member="$(uid_member "$broker_uid")"
  broker_member_step broker-by-uid "$member"
  run
  want_status 2 "a preview giving the broker's member by UID its workload binding, the UID unread"
  want_lines "a preview giving the broker's member by UID its workload binding, the UID unread" "FINDING UNKNOWN" ${baseline[@]+"${baseline[@]}"} \
    "$(uid_unknown "code: IAM" "$uid_code_right" "$member" "$uid_refused")"
  ! has_prefix "PASS code: IAM: " || fail "a preview giving the broker's member by UID its workload binding, the UID unread: code: IAM passed"
  passed "(ur) with the broker's UID unread, a preview giving its member by UID the broker's workload binding reads UNKNOWN on code: IAM naming the resource, the member and why"
fi
