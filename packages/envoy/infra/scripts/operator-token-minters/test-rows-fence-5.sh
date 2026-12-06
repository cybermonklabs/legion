# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# operator-token-minters/test-rows-fence-5.sh: the rows of operator-token-minters.test.sh on the
# broker's pod fence (broker-fence.sh): another pod in dispatch that takes a token Secret of the
# broker's, which the check, reading no Secret, judges by the Secret renders and the ServiceAccounts'
# lists. Sourced by the test after its world and helpers; its header says what the fakes model. Each
# row's world is fence_world's (test-rows-fence-2.sh's header says what it holds), and each runs
# fence_check, the check whose contract holds the example workload policies' digests. The rows:
#
#   (zd) another pod in dispatch that takes a token Secret of the broker's no render declares and
#        no ServiceAccount lists is NO CREDIT naming the pod and the Secret, exit 1; (ze) the same
#        Secret declared the broker's token Secret, and (zl) declared of another type but listed by
#        the broker's ServiceAccount, each NO CREDIT, exit 1; controls: a copy that holds no other
#        pod to the declared Secrets credits zd's world, and a copy that reads no ServiceAccount's
#        `secrets` credits zl's, each exit 0.

# --- (zd, ze, zl) A token Secret of the broker's taken by another pod in dispatch,
# other-7f1a2b-klmno, which runs as dispatch and takes envoy-broker-token-abcde by envFrom. Its
# exec is credited unless the fence's guard sees the Secret: (zd) no render declares it and the
# broker's ServiceAccount lists none, (ze) the render declares it the broker's token Secret, and
# (zl) the render declares it of another type while the broker's ServiceAccount lists it in its
# `secrets`. Each is NO CREDIT and exit 1. Controls: a copy whose fence_pods holds no pod to the
# declared Secrets credits zd's world, and a copy that reads no ServiceAccount's `secrets`
# credits zl's, each exit 0. ---
token_taken_row() {
  local copy script="$fence_check" want
  fence_world
  edit "$world/clusters/operator-cluster/pods.json" '. + [{metadata: {namespace: "dispatch", name: "other-7f1a2b-klmno"},
    spec: {serviceAccountName: "dispatch", containers: [{name: "other", envFrom: [{secretRef: {name: "envoy-broker-token-abcde"}}]}]}}]'
  case "$1" in
    zd | zd-control) want="$fence_outside_why: other-7f1a2b-klmno (runs as dispatch, takes envoy-broker-token-abcde, which no --secret-render declares)" ;;
    ze)
      edit "$world/secret-render.json" '.items += [{apiVersion: "v1", kind: "Secret", type: "kubernetes.io/service-account-token",
        metadata: {namespace: "dispatch", name: "envoy-broker-token-abcde", annotations: {"kubernetes.io/service-account.name": "envoy-broker"}}}]'
      want="$fence_outside_why: other-7f1a2b-klmno (runs as dispatch, takes envoy-broker-token-abcde)"
      ;;
    zl | zl-control)
      edit "$world/secret-render.json" '.items += [{apiVersion: "v1", kind: "Secret", type: "Opaque", metadata: {namespace: "dispatch", name: "envoy-broker-token-abcde"}}]'
      edit "$world/clusters/operator-cluster/serviceaccounts.json" \
        'map(if .namespace == "dispatch" and .name == "envoy-broker" then . + {secrets: [{name: "envoy-broker-token-abcde"}]} else . end)'
      want="$fence_outside_why: other-7f1a2b-klmno (runs as dispatch, takes envoy-broker-token-abcde)"
      ;;
  esac
  case "$1" in
    zd-control)
      copy="$(script_copy any-secret)"
      cp "$(dirname "$fence_check")/operator-token-minters/broker-fence.json" "$(dirname "$copy")/operator-token-minters/broker-fence.json"
      plant "$(dirname "$copy")/operator-token-minters/broker-fence.jq" ' or (.undeclared | length) > 0)' ')'
      script="$copy"
      ;;
    zl-control)
      copy="$(script_copy no-listed-secrets)"
      cp "$(dirname "$fence_check")/operator-token-minters/broker-fence.json" "$(dirname "$copy")/operator-token-minters/broker-fence.json"
      plant "$(dirname "$copy")/operator-token-minters/step-rbac.sh" '| .metadata.namespace as $ns | .secrets | .[]? | .name?' '| .metadata.namespace as $ns | empty'
      script="$copy"
      ;;
  esac
  run_script="$script" fence_run
  case "$1" in
    *-control)
      want_status 0 "a copy blind to the Secret ($1)"
      want_fence_credits "a copy blind to the Secret ($1)"
      ;;
    *)
      want_status 1 "another pod takes the broker's token Secret ($1)"
      want_fence_findings "another pod takes the broker's token Secret ($1)"
      want_text "$want" "another pod takes the broker's token Secret ($1)"
      ;;
  esac
}
if row zd; then
  token_taken_row zd
  passed "(zd) another pod in dispatch taking a token Secret no render declares and no ServiceAccount lists is NO CREDIT, naming it, and exits 1"
  token_taken_row zd-control
  passed "(zd) control: a copy that holds no other pod to the declared Secrets credits zd's world, exit 0"
fi
if row ze; then
  token_taken_row ze
  passed "(ze) the same pod, the Secret declared the broker's token Secret, is NO CREDIT, naming it, and exits 1"
fi
if row zl; then
  token_taken_row zl
  passed "(zl) the same pod, the Secret declared of another type but listed by the broker's ServiceAccount, is NO CREDIT, naming it, and exits 1"
  token_taken_row zl-control
  passed "(zl) control: a copy that reads no ServiceAccount's secrets credits zl's world, exit 0"
fi
