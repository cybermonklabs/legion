# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

named_facts() {
  local rbac=rbac.authorization.k8s.io admission=admissionregistration.k8s.io certs=certificates.k8s.io
  local requests=certificatesigningrequests client=kubernetes.io/kube-apiserver-client
  case "$1" in
    listed-secret)
      edit "$world/clusters/operator-cluster/serviceaccounts.json" \
        'map(if .namespace == "envoy-operator" and .name == "envoy-operator" then . + {secrets: [{name: "envoy-operator-token-x7k2p"}]} else . end)'
      holds operator-cluster legion "get||secrets||envoy-operator|envoy-operator-token-x7k2p"
      finds "get secrets envoy-operator-token-x7k2p in envoy-operator"
      ;;
    unlisted-secret)
      jq -n '[{namespace: "envoy-operator", name: "envoy-operator-token-legacy"}]' >"$world/clusters/operator-cluster/token-secrets.json"
      holds operator-cluster legion "get||secrets||envoy-operator|envoy-operator-token-legacy"
      finds "get secrets envoy-operator-token-legacy in envoy-operator"
      ;;
    webhook-other)
      holds other-cluster ci "patch|$admission|mutatingwebhookconfigurations|||existing-webhook"
      finds "patch mutatingwebhookconfigurations.$admission existing-webhook cluster-wide"
      ;;
    namespace-other)
      holds other-cluster ci "create||namespaces|||envoy-operator" "patch||namespaces|||envoy-operator"
      finds "create namespaces envoy-operator cluster-wide, which its patch or update of that name makes" "patch namespaces envoy-operator cluster-wide"
      ;;
    handed-off)
      holds operator-cluster legion "bind|$rbac|roles||envoy-operator|operator-role"
      : >"$world/clusters/operator-cluster/review-record-requests"
      finds "bind roles.$rbac operator-role in envoy-operator"
      ;;
    webhook-operator)
      holds operator-cluster legion "update|$admission|mutatingwebhookconfigurations|||existing-webhook"
      finds "update mutatingwebhookconfigurations.$admission existing-webhook cluster-wide"
      ;;
    csr)
      holds operator-cluster legion "create|$certs|$requests|||" "update|$certs|$requests|approval||my-csr" "approve|$certs|signers|||$client"
      finds "create $requests, update $requests/approval my-csr and approve signers $client cluster-wide, so it can have the cluster sign it a client certificate for a user, group or node it names"
      ;;
    deployment)
      holds operator-cluster legion "patch|apps|deployments||secrets-broker|secrets-broker"
      finds "patch deployments.apps secrets-broker in secrets-broker"
      ;;
    cronjob)
      holds operator-cluster legion "update|batch|cronjobs||envoy-operator|nightly"
      finds "update cronjobs.batch nightly in envoy-operator"
      ;;
    exec)
      holds operator-cluster legion "create||pods|exec|secrets-broker|secrets-broker-0"
      finds "create pods/exec secrets-broker-0 in secrets-broker"
      ;;
    create-patch)
      holds operator-cluster legion "create||pods||envoy-operator|some-pod" "patch||pods||envoy-operator|some-pod"
      finds "create pods some-pod in envoy-operator, which its patch or update of that name makes" "patch pods some-pod in envoy-operator"
      ;;
    outside-namespace)
      subject_grant operator-cluster "$(user_subject dba@example.com)" get "" secrets "" example-db broker-db-login
      holds operator-cluster legion "create|$rbac|rolebindings||example-db|" "bind|$rbac|clusterroles||example-db|"
      finds "bind clusterroles.$rbac in example-db"
      ;;
    outside-namespace-named)
      holds operator-cluster legion "create|$rbac|rolebindings||example-db|" "bind|$rbac|clusterroles||example-db|secret-reader"
      finds "bind clusterroles.$rbac secret-reader in example-db"
      ;;
  esac
}
if row br bu cc; then
  shared 1 "a right limited by name, or a bind outside the guarded namespaces" named_facts listed-secret unlisted-secret webhook-other \
    namespace-other handed-off webhook-operator csr deployment cronjob exec create-patch outside-namespace outside-namespace-named
  asked="$temporary_dir/asked-operator-cluster.tsv"
  cat "$world/clusters/operator-cluster"/review-requests-*.tsv >"$asked" 2>/dev/null || true
  [ -s "$asked" ] || fail "the check reviewed nothing, so the item proves nothing"
  from_bindings='$6 != "" && ((($1 == "bind" || $1 == "escalate" || $1 == "patch" || $1 == "update") \
    && ($3 == "roles" || $3 == "clusterroles" || $3 == "rolebindings" || $3 == "clusterrolebindings")) \
    || ($1 == "impersonate" && ($3 == "users" || $3 == "groups")))'
  named="$(awk -F'\t' "$from_bindings" "$asked" | wc -l)"
  [ "$named" -eq 0 ] ||
    fail "the check reviewed $named rights a binding limits by name, which live_named reads from the roles: $(awk -F'\t' "$from_bindings" "$asked" | awk -F'\t' '{ print $1, $3, $6 }' | sort -u | head -n 3 | tr '\n' ';')"
  passed "(br) a get of the operator's token Secret by name exits 1"
  passed "(bu) each right a live role limits by name (a webhook configuration on two clusters, a CSR approval, a Deployment, a CronJob, a pod's exec, a create with its patch) exits 1 naming the name, read from the cluster's roles and reviewed by no request that names a resource; and a bind of clusterroles in a namespace outside the guarded ones, outright or limited by name, exits 1 naming that namespace"
  passed "(cc) a guarded namespace's token Secret no ServiceAccount lists is asked by name"
fi

if row bu; then
  base_world
  subject_grant operator-cluster "$(sa_subject legion worker)" create "" pods "" envoy-operator some-pod
  run
  want_status 0 "create pods limited by name alone, which no request is allowed"
  passed "(bu) create limited by name alone exits 0"
fi

unread_list_facts() {
  local operator="UNKNOWN live: RBAC on operator-cluster:" other="UNKNOWN live: Workload Identity on $project/us-east1/other-cluster:" ns
  case "$1" in
    bootstrap)
      : >"$world/clusters/operator-cluster/no-bootstrap-binding"
      wants_start "$operator the bindings' list holds no bootstrap cluster-admin ClusterRoleBinding, which every cluster has, so it is not the cluster's whole list"
      ;;
    bootstrap-other)
      need_cluster other-cluster
      : >"$world/clusters/other-cluster/no-bootstrap-binding"
      wants_start "$other the bindings' list holds no bootstrap cluster-admin ClusterRoleBinding"
      ;;
    roles)
      : >"$world/clusters/operator-cluster/refuse-roles"
      wants_start "$operator the API server refused the roles' list (it needs list on roles and clusterroles"
      ;;
    roles-other)
      need_cluster other-cluster
      : >"$world/clusters/other-cluster/refuse-roles"
      wants_start "$other the API server refused the roles' list (it needs list on roles and clusterroles"
      ;;
    clean-cluster)
      add_cluster clean-cluster us-east1
      wants_start "PASS live: Workload Identity on $project/us-east1/clean-cluster: "
      ;;
    token-secrets)
      : >"$world/clusters/operator-cluster/refuse-token-secrets"
      for ns in envoy-operator secrets-broker; do
        wants_start "$operator the API server refused the list of token Secrets in $ns (it needs list on secrets there, container.secrets.list on GKE)"
      done
      ;;
  esac
}
if row br bv cc; then
  shared 2 "a list of RBAC the audit cannot read whole" unread_list_facts bootstrap clean-cluster bootstrap-other roles roles-other token-secrets
  passed "(br) a list of bindings without the bootstrap binding, on the operator's cluster or another, reads UNKNOWN, and a cluster read between the two, whose lists are whole, passes"
  passed "(bv) a refused list of roles, on the operator's cluster or another, reads UNKNOWN naming the permission"
  passed "(cc) a refused list of a guarded namespace's token Secrets reads UNKNOWN"
fi
