# shellcheck shell=bash
# shellcheck disable=SC2016,SC2034,SC2154 # the world, its names, its helpers and the output and status a run sets are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

fence_fail_row() {
  local want
  fence_world
  case "$1" in
    removed)
      edit "$world/render.json" '.items |= map(select(.kind | startswith("ValidatingAdmissionPolicy") | not))'
      echo '[]' >"$world/clusters/operator-cluster/admission-policies.json"
      want="NO CREDIT live: RBAC on operator-cluster: the broker's pod fence (broker-pod-connect, broker-pod-update, broker-pod-create, broker-workload-create, broker-workload-update in dispatch) is not credited, so what it would refuse stays a finding: the renders hold none of its policies and bindings"
      ;;
    warn)
      fence_edit both 'if .kind == "ValidatingAdmissionPolicyBinding" and .metadata.name == "broker-pod-connect" then .spec.validationActions = ["Warn"] else . end'
      want="in the renders, the ValidatingAdmissionPolicyBinding broker-pod-connect binds with validationActions [\"Warn\"], not [\"Deny\"]"
      ;;
    ignore)
      fence_edit both 'if .kind == "ValidatingAdmissionPolicy" and .metadata.name == "broker-pod-update" then .spec.failurePolicy = "Ignore" else . end'
      want="in the renders, the ValidatingAdmissionPolicy broker-pod-update has failurePolicy \"Ignore\", not \"Fail\""
      ;;
    selector)
      fence_edit both 'if .kind == "ValidatingAdmissionPolicyBinding" and .metadata.name == "broker-pod-connect"
        then .spec.matchResources.namespaceSelector.matchExpressions[0].values = ["dispatch-staging"] else . end'
      want="in the renders, the ValidatingAdmissionPolicyBinding broker-pod-connect does not select dispatch alone by its name"
      ;;
    policy-selector)
      fence_edit both 'if .kind == "ValidatingAdmissionPolicy" and .metadata.name == "broker-pod-connect"
        then .spec.matchConstraints.namespaceSelector = {matchExpressions: [{key: "kubernetes.io/metadata.name", operator: "NotIn", values: ["dispatch"]}]} else . end'
      want="in the renders, the ValidatingAdmissionPolicy broker-pod-connect is narrowed or widened beside its rules (namespaceSelector)"
      ;;
    exception)
      fence_edit both 'if .kind == "ValidatingAdmissionPolicy" and .metadata.name == "broker-pod-connect"
        then .spec.validations[0].expression = "request.userInfo.username == '"'system:serviceaccount:legion:worker'"' || " + .spec.validations[0].expression else . end'
      want="in the renders, the ValidatingAdmissionPolicy broker-pod-connect differs from the reviewed fence in validations"
      ;;
    drift)
      fence_edit live 'if .kind == "ValidatingAdmissionPolicy" and .metadata.name == "broker-pod-update"
        then .spec.matchConstraints.resourceRules |= map(select(.resources != ["pods/ephemeralcontainers"])) else . end'
      want="NO CREDIT live: RBAC on operator-cluster: the broker's pod fence (broker-pod-connect, broker-pod-update, broker-pod-create, broker-workload-create, broker-workload-update in dispatch) is not credited, so what it would refuse stays a finding: in the cluster, the ValidatingAdmissionPolicy broker-pod-update differs from the reviewed fence in matchConstraints"
      ;;
    unread)
      : >"$world/clusters/operator-cluster/refuse-policies"
      want="UNKNOWN live: RBAC on operator-cluster: the API server refused the list of admission policies and their bindings (it needs list on validatingadmissionpolicies and validatingadmissionpolicybindings), so the broker's pod fence (broker-pod-connect, broker-pod-update, broker-pod-create, broker-workload-create, broker-workload-update) is unread and nothing it refuses is credited: "
      ;;
    pods-unread)
      : >"$world/clusters/operator-cluster/refuse-pods"
      want="UNKNOWN live: RBAC on operator-cluster: the API server refused the list of pods in dispatch (it needs list on pods there, container.pods.list on GKE), so whether a pod outside the broker's pod fence runs as envoy-broker or takes its Secrets is unread and nothing the fence refuses is credited: "
      ;;
    rogue-pod)
      edit "$world/clusters/operator-cluster/pods.json" '. + [{metadata: {namespace: "dispatch", name: "debug-7f9c"},
        spec: {serviceAccountName: "dispatch", volumes: [{name: "db", secret: {secretName: "envoy-broker-db"}}], containers: [{name: "sh"}]}}]'
      want="pods of dispatch run as envoy-broker or take a Secret of the broker's under a name the fence's connect rule does not hold (envoy-broker-*): debug-7f9c (runs as dispatch, takes envoy-broker-db)"
      ;;
    other-secret)
      edit "$world/clusters/operator-cluster/pods.json" 'map(.spec.volumes = ((.spec.volumes // []) + [{name: "issuer", secret: {secretName: "envoy-broker-nats-issuer"}}]))'
      want="pods of dispatch run as envoy-broker or take a Secret of the broker's under a name the fence's connect rule does not hold (envoy-broker-*): dispatch-6b8f4c-fghij (runs as dispatch, takes envoy-broker-nats-issuer)"
      ;;
    no-pod)
      echo '[]' >"$world/clusters/operator-cluster/pods.json"
      want="dispatch lists no pod named envoy-broker-* that runs as envoy-broker, so its list of pods cannot be told from one that saw nothing"
      ;;
    webhook)
      jq -n '[{apiVersion: "admissionregistration.k8s.io/v1", kind: "MutatingWebhookConfiguration", metadata: {name: "hooks"},
        webhooks: [{name: "inject.example.com", clientConfig: {service: {namespace: "dispatch", name: "hook"}}}]}]' \
        >"$world/clusters/operator-cluster/webhooks.json"
      want="a webhook calls a Service in dispatch, whose pods the fence does not keep anyone from entering: MutatingWebhookConfiguration hooks/inject.example.com calls the Service dispatch/hook"
      ;;
    webhook-cluster)
      jq -n '[{apiVersion: "admissionregistration.k8s.io/v1", kind: "ValidatingWebhookConfiguration", metadata: {name: "hooks"},
        webhooks: [{name: "rbac.example.com", clientConfig: {service: {namespace: "dispatch", name: "hook"}},
          namespaceSelector: {matchExpressions: [{key: "kubernetes.io/metadata.name", operator: "In", values: ["legion"]}]},
          rules: [{apiGroups: ["rbac.authorization.k8s.io"], apiVersions: ["v1"], operations: ["CREATE"], resources: ["clusterrolebindings"]}]}]}]' \
        >"$world/clusters/operator-cluster/webhooks.json"
      want="a webhook calls a Service in dispatch, whose pods the fence does not keep anyone from entering: ValidatingWebhookConfiguration hooks/rbac.example.com calls the Service dispatch/hook"
      ;;
    webhook-unguarded)
      jq -n '[{apiVersion: "admissionregistration.k8s.io/v1", kind: "MutatingWebhookConfiguration", metadata: {name: "hooks"},
        webhooks: [{name: "pods.example.com", clientConfig: {service: {namespace: "dispatch", name: "hook"}},
          namespaceSelector: {matchExpressions: [{key: "kubernetes.io/metadata.name", operator: "In", values: ["unguarded"]}]},
          rules: [{apiGroups: [""], apiVersions: ["v1"], operations: ["CREATE"], resources: ["pods"], scope: "Namespaced"}]}]}]' \
        >"$world/clusters/operator-cluster/webhooks.json"
      want="a webhook calls a Service in dispatch, whose pods the fence does not keep anyone from entering: MutatingWebhookConfiguration hooks/pods.example.com calls the Service dispatch/hook"
      ;;
    webhooks-unread)
      : >"$world/clusters/operator-cluster/refuse-webhooks"
      want="the webhook configurations were not read (above), so whether a webhook's backend is in dispatch, where the fence does not refuse entry into it, is unknown"
      ;;
    webhooks-empty | webhooks-object)
      if [ "$1" = webhooks-empty ]; then : >"$world/clusters/operator-cluster/empty-webhooks"; else : >"$world/clusters/operator-cluster/object-webhooks"; fi
      want="the webhook configurations were not read (above), so whether a webhook's backend is in dispatch, where the fence does not refuse entry into it, is unknown"
      fence_run
      want_status 1 "the fence $1"
      want_fence_findings "the fence $1"
      want_text "$want" "the fence $1"
      want_text "UNKNOWN live: RBAC on operator-cluster: the API server's list of webhook configurations could not be read, so no webhook's backend is reviewed: the answer " "the fence $1"
      return
      ;;
    webhook-malformed)
      jq -n '[{apiVersion: "admissionregistration.k8s.io/v1", kind: "MutatingWebhookConfiguration", metadata: {name: "hooks"},
        webhooks: [{name: "pods.example.com", clientConfig: {service: "dispatch/hook"},
          namespaceSelector: {matchExpressions: [{key: "kubernetes.io/metadata.name", operator: "In", values: ["unguarded"]}]},
          rules: [{apiGroups: [""], apiVersions: ["v1"], operations: ["CREATE"], resources: ["pods"], scope: "Namespaced"}]}]}]' \
        >"$world/clusters/operator-cluster/webhooks.json"
      fence_run
      want_status 1 "the fence $1"
      want_fence_findings "the fence $1"
      want_text "the webhook configurations were not read (above), so whether a webhook's backend is in dispatch, where the fence does not refuse entry into it, is unknown" "the fence $1"
      want_text "UNKNOWN live: RBAC on operator-cluster: the API server's list of webhook configurations could not be read, so no webhook's backend is reviewed: jq: error" "the fence $1"
      want_text 'Cannot index string with' "the fence $1"
      return
      ;;
    policies-empty | pods-empty)
      : >"$world/clusters/operator-cluster/empty-${1%-empty}"
      if [ "$1" = pods-empty ]; then
        want="UNKNOWN live: RBAC on operator-cluster: the API server's list of pods in dispatch is not one JSON list, so nothing the broker's pod fence refuses is credited: the answer was empty"
      else
        want="UNKNOWN live: RBAC on operator-cluster: the API server's list of admission policies is not one JSON list, so the broker's pod fence is unread and nothing it refuses is credited: the answer was empty"
      fi
      ;;
    shared)
      fence_run --guarded dispatch/dispatch
      want_status 1 "another guarded pair in dispatch"
      want_fence_findings "another guarded pair in dispatch"
      return
      ;;
  esac
  fence_run
  want_status 1 "the fence $1"
  want_fence_findings "the fence $1"
  want_text "$want" "the fence $1"
}
if row fb; then
  each_split 12 fence_fail_row removed warn ignore selector policy-selector exception drift unread pods-unread rogue-pod other-secret no-pod \
    webhook webhook-cluster webhook-unguarded webhooks-unread webhooks-empty webhooks-object webhook-malformed policies-empty pods-empty shared
  passed "(fb) the fence removed, bound Warn, failing open, missing dispatch in a binding's or a policy's selector, with an exception, differing live from declared, unread or answered empty, beside a pod outside its names that runs as the broker or takes its database login or another of its Secrets, with no broker pod, beside any webhook backed in dispatch (one matching a guarded namespace, a cluster-scoped object or neither) or webhooks unread, answered empty or as {}, or a webhook's Service the walk cannot read (its jq error printed), or beside another guarded pair in dispatch, credits nothing"
fi
