# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

unread_facts() {
  local dir="$world/clusters/operator-cluster" list="${1%-*}" shape="${1##*-}" want why
  local step="RBAC on operator-cluster" marker="${1%-*}"
  local unmade="UNKNOWN live: hold writers: Secret example-db/broker-db-login: the RBAC step's principals' reviews for get on it could not be made (live: RBAC)"
  case "$shape" in
    garbage) why="" ;;
    empty) why="the answer was empty" ;;
    object) why="the answer is JSON, but not one object with a list of items" ;;
    emptylist | halflist) why="" ;;
  esac
  case "$list" in
    webhooks)
      hook_config "" '{"service": {"namespace": "hooks", "name": "hook"}}' >"$dir/webhooks.json"
      subject_grant operator-cluster "$(sa_subject legion worker)" update "" services "" hooks hook
      want="the API server's list of webhook configurations could not be read, so no webhook's backend is reviewed: $why"
      ;;
    service)
      hook_config "" '{"service": {"namespace": "hooks", "name": "hook"}}' >"$dir/webhooks.json"
      jq -n '{"hooks/hook": {spec: {type: "ExternalName", externalName: "hooks.example.com"}}}' >"$dir/services.json"
      want="the webhook MutatingWebhookConfiguration hook-config/pods.example.com calls the Service hooks/hook, whose answer is not one JSON object ($why"
      [ -z "$why" ] || want+="), so where it sends admission calls is not read"
      ;;
    crds)
      jq -n '[{spec: {group: "kyverno.io", scope: "Cluster", names: {plural: "clusterpolicies", kind: "ClusterPolicy"}}}]' >"$dir/crds.json"
      subject_grant operator-cluster "$(sa_subject legion worker)" create kyverno.io clusterpolicies "" "" ""
      want="the API server's list of custom resource definitions could not be read, so a policy engine's cluster-scoped resources are not reviewed: $why"
      ;;
    allowlists)
      jq -n '[{spec: {group: "auto.gke.io", scope: "Cluster", names: {plural: "workloadallowlists", kind: "WorkloadAllowlist"}}}]' >"$dir/crds.json"
      echo '["example-node-agent"]' >"$dir/allowlists.json"
      want="the API server's list of workload allowlists could not be read, so whether Autopilot admits a privileged pod here is unknown: $why"
      ;;
    policies)
      printf '%s.admissionregistration.k8s.io\n' mutatingadmissionpolicies mutatingadmissionpolicybindings mutatingwebhookconfigurations \
        validatingadmissionpolicies validatingadmissionpolicybindings validatingwebhookconfigurations >"$dir/admission-resources"
      jq -n '[{kind: "MutatingAdmissionPolicy", metadata: {name: "inject-sidecar"}, spec: {paramKind: {apiVersion: "v1", kind: "ConfigMap"}}},
        {kind: "MutatingAdmissionPolicyBinding", metadata: {name: "inject-sidecar-binding"},
         spec: {policyName: "inject-sidecar", paramRef: {name: "sidecar-params", namespace: "hooks"}}}]' >"$dir/admission-policies.json"
      jq -n '{"/api/v1": {resources: [{name: "configmaps", kind: "ConfigMap", namespaced: true}]}}' >"$dir/raw.json"
      subject_grant operator-cluster "$(sa_subject legion worker)" update "" configmaps "" hooks sidecar-params
      want="the API server's list of admission policies and their bindings could not be read, so a policy's parameter objects are not reviewed: $why"
      ;;
    roles)
      if [ "$shape" = emptylist ]; then
        subject_grant operator-cluster "$(sa_subject legion worker)" impersonate "" groups "" "" system:masters
        want="the API server's list of roles holds no bootstrap ClusterRole cluster-admin (labelled kubernetes.io/bootstrapping=rbac-defaults), which every cluster has, so it is not whole and a right a role limits by name is not read"
      elif [ "$shape" = halflist ]; then
        subject_grant operator-cluster "$(sa_subject legion worker)" patch apps deployments "" secrets-broker secrets-broker
        edit "$dir/grants.json" '.[-1].role_kind = "Role"'
        : >"$dir/no-roles"
        want="the API server's list of roles holds no bootstrap Role kube-system/extension-apiserver-authentication-reader (labelled kubernetes.io/bootstrapping=rbac-defaults), which every cluster has, so its Roles are not whole and a right a Role limits by name is not read"
      else
        subject_grant operator-cluster "$(sa_subject legion worker)" update admissionregistration.k8s.io mutatingwebhookconfigurations "" "" existing-webhook
        want="the API server's list of roles could not be read, so a right a role limits by name is not read: $why"
      fi
      ;;
    bindings)
      if [ "$shape" = halflist ]; then
        subject_grant operator-cluster "$(user_subject dba@example.com)" get "" secrets "" example-db broker-db-login
        subject_grant operator-cluster "$(sa_subject legion worker)" create rbac.authorization.k8s.io rolebindings "" example-db ""
        subject_grant operator-cluster "$(sa_subject legion worker)" bind rbac.authorization.k8s.io clusterroles "" example-db ""
        : >"$dir/no-rolebindings"
        want="the bindings' list holds no bootstrap RoleBinding kube-system/system::extension-apiserver-authentication-reader (labelled kubernetes.io/bootstrapping=rbac-defaults), which every cluster has, so its RoleBindings are not whole and a right given in a namespace outside the guarded ones is not read"
      else
        want="the API server's list of bindings could not be read: $why"
      fi
      ;;
    serviceaccounts)
      want="the API server's list of ServiceAccounts could not be read: $why"
      owns "$unmade"
      ;;
    serviceaccounts-other)
      need_cluster other-cluster
      dir="$world/clusters/other-cluster" marker=serviceaccounts step="Workload Identity on $project/us-east1/other-cluster"
      want="the API server's list of ServiceAccounts could not be read: $why"
      ;;
    reviews | reviews-other)
      case "$shape" in
        garbage) want="the API server's answer to the reviews could not be read: " ;;
        empty) want="the API server answered 0 of the " ;;
        object) want="the API server's answer to the reviews could not be read: " ;;
      esac
      if [ "$1" = "${1#reviews-other}" ]; then
        subject_grant operator-cluster "$(sa_subject legion worker)" create "" pods "" envoy-operator ""
        owns "$unmade"
      else
        add_cluster other-cluster us-east1
        add_sa other-cluster ci runner
        subject_grant other-cluster "$(sa_subject ci runner)" create "" namespaces "" "" ""
        dir="$world/clusters/other-cluster" marker=reviews step="Workload Identity on $project/us-east1/other-cluster"
      fi
      ;;
  esac
  : >"$dir/$shape-$marker"
  wants_unread "$step" "$want"
}
if row cu; then
  shared 2 "an answer that is not the list or object asked for" unread_facts webhooks-garbage crds-garbage policies-garbage roles-garbage
  passed "(cu) an answer read with kubectl -o json that is an error page reads UNKNOWN naming it, and its step does not pass (webhooks-garbage, crds-garbage, policies-garbage, roles-garbage)"
fi

if row cu; then
  shared 2 "an answer that is not the list or object asked for" unread_facts webhooks-empty crds-empty policies-empty roles-empty
  passed "(cu) an answer read with kubectl -o json that is an empty body reads UNKNOWN naming it, and its step does not pass (webhooks-empty, crds-empty, policies-empty, roles-empty)"
fi

if row cu; then
  shared 2 "an answer that is not the list or object asked for" unread_facts webhooks-object crds-object policies-object roles-object
  passed "(cu) an answer read with kubectl -o json that is {} reads UNKNOWN naming it, and its step does not pass (webhooks-object, crds-object, policies-object, roles-object)"
fi

if row cu; then
  shared 2 "an answer that is not the list or object asked for" unread_facts service-garbage allowlists-garbage bindings-garbage reviews-garbage
  passed "(cu) an answer read with kubectl -o json that is an error page reads UNKNOWN naming it, and its step does not pass (service-garbage, allowlists-garbage, bindings-garbage, reviews-garbage)"
fi

if row cu; then
  shared 2 "an answer that is not the list or object asked for" unread_facts service-empty allowlists-empty bindings-empty serviceaccounts-other-empty
  passed "(cu) an answer read with kubectl -o json that is an empty body reads UNKNOWN naming it, and its step does not pass (service-empty, allowlists-empty, bindings-empty, serviceaccounts-other-empty)"
fi

if row cu; then
  shared 2 "an answer that is not the list or object asked for" unread_facts allowlists-object bindings-object reviews-object
  passed "(cu) an answer read with kubectl -o json that is {} reads UNKNOWN naming it, and its step does not pass (allowlists-object, bindings-object, reviews-object)"
fi

if row cu; then
  shared 2 "an answer that is not the list or object asked for" unread_facts roles-emptylist
  passed "(cu) an answer read with kubectl -o json that is a List with no item reads UNKNOWN naming it, and its step does not pass (roles-emptylist)"
fi

if row cu; then
  shared 2 "an answer that is not the list or object asked for" unread_facts bindings-halflist roles-halflist
  passed "(cu) an answer read with kubectl -o json that is a List with one of its two kinds alone reads UNKNOWN naming it, and its step does not pass (bindings-halflist, roles-halflist)"
fi

if row cu; then
  shared 2 "an answer that is not the list or object asked for" unread_facts serviceaccounts-garbage
  passed "(cu) an answer read with kubectl -o json that is an error page reads UNKNOWN naming it, and its step does not pass (serviceaccounts-garbage)"
fi

if row cu; then
  shared 2 "an answer that is not the list or object asked for" unread_facts serviceaccounts-empty reviews-other-empty
  passed "(cu) an answer read with kubectl -o json that is an empty body reads UNKNOWN naming it, and its step does not pass (serviceaccounts-empty, reviews-other-empty)"
fi

if row cu; then
  shared 2 "an answer that is not the list or object asked for" unread_facts serviceaccounts-object reviews-other-object
  passed "(cu) an answer read with kubectl -o json that is {} reads UNKNOWN naming it, and its step does not pass (serviceaccounts-object, reviews-other-object)"
fi

if row cu; then
  shared 2 "an answer that is not the list or object asked for" unread_facts reviews-empty
  passed "(cu) an answer read with kubectl -o json that is an empty body reads UNKNOWN naming it, and its step does not pass (reviews-empty)"
fi
