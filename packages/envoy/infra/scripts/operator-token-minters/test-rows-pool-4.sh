# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# operator-token-minters/test-rows-pool-4.sh: the rows of operator-token-minters.test.sh on the
# pool's other clusters: one label form for every cluster a report names, a guarded namespace on
# another cluster, and a disabled GKE Hub API. Sourced by the test after its world and helpers; its
# header says what the fakes model. The rows:
#
#   (zc) a grant the render declares and a live grant on the operator's cluster, and the fence's
#        declared and live credits and residuals, each name the cluster
#        cluster:<project>/<location>/<name>, with --location and without it, and the report holds
#        no bare cluster name; controls: a copy whose code step labels its findings by the bare name,
#        and one whose fence credits a declared grant by it, each fail the row;
#   (gn) a guarded namespace on another cluster: the cluster is reviewed with the operator's
#        cluster's rights, a holder named with the cluster's label (a right the guard rights lack,
#        the operator's token); with no guarded namespace the guard rights' review stands; a copy
#        without the operator's rights misses the holder;
#   (hd) a structured SERVICE_DISABLED answer for GKE Hub in the pool project reads UNKNOWN naming
#        it, with --fleet none too, and the audited clusters step with it; PERMISSION_DENIED and
#        SERVICE_DISABLED for another service or project stay UNKNOWN; control: a copy that reads
#        the disabled API as a listing of none passes, exit 0.

# --- (zc) One report, one label form: a grant the render declares and a live grant on the
# operator's cluster, and the fence's declared and live credits and residuals, each name the
# cluster cluster:<project>/<location>/<name>, with --location and without it (the project's list
# gives the location the code step could not know yet). No resource in the report is a bare
# cluster name. Controls: a copy whose code step labels its findings by the bare name, and one
# whose fence credits a declared grant by it, each fail the row. ---
cluster_label_row() {
  local script="$check" args=(--location us-central1) copy
  case "$1" in
    fence | fence-no-location | fence-bare)
      fence_world
      script="$fence_check"
      ;;
    *) base_world ;;
  esac
  case "$1" in
    code-live | code-live-no-location | code-bare)
      edit "$world/render.json" '.items += [{apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding",
        metadata: {name: "bot", namespace: "envoy-operator"},
        roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "cluster-admin"},
        subjects: [{apiGroup: "rbac.authorization.k8s.io", kind: "User", name: "deployer-bot"}]}]'
      subject_grant operator-cluster "$(sa_subject legion worker)" create "" pods exec envoy-operator ""
      ;;
  esac
  case "$1" in
    *-no-location) args=() ;;
    code-bare)
      copy="$(script_copy code-bare-label)"
      plant "$(dirname "$copy")/operator-token-minters/step-code-rbac.sh" '"$2" "$(operator_res)" "$2" "$3"; }' '"$2" "cluster:$cluster_name" "$2" "$3"; }'
      script="$copy"
      ;;
    fence-bare)
      copy="$(script_copy fence-bare-label)"
      cp "$(dirname "$fence_check")/operator-token-minters/broker-fence.json" "$(dirname "$copy")/operator-token-minters/broker-fence.json"
      plant "$(dirname "$copy")/operator-token-minters/broker-fence.sh" '"$detail, declared by $id" "$(operator_res)"' '"$detail, declared by $id" "cluster:$cluster_name"'
      script="$copy"
      ;;
  esac
  case "$1" in
    fence*) run_script="$script" fence_run ${args[@]+"${args[@]}"} --report "$temporary_dir/labels-$1.json" ;;
    *) run_script="$script" run ${args[@]+"${args[@]}"} --report "$temporary_dir/labels-$1.json" ;;
  esac
  local report="$temporary_dir/labels-$1.json" why=""
  case "$1" in
    code*)
      want_status 1 "a declared and a live finding ($1)"
      jq -e --arg op "cluster:$project/us-central1/operator-cluster" '
        any(.findings[]; .principal == "user:deployer-bot" and .resource == $op)
        and any(.findings[]; .principal == "system:serviceaccount:legion:worker" and .resource == $op)' "$report" >/dev/null ||
        why="the declared or the live finding does not name the operator's cluster in full: $(jq -c '[.findings[] | {principal, resource}]' "$report")"
      ;;
    fence*)
      want_status 0 "the fence's credits ($1)"
      jq -e --arg op "cluster:$project/us-central1/operator-cluster" '
        (.credited | length) > 0 and (.residuals | length) > 0 and all(.credited[], .residuals[]; .resource == $op)
        and any(.credited[]; .right | contains(", declared by "))' "$report" >/dev/null ||
        why="a credit or residual does not name the operator's cluster in full: $(jq -c '[.credited[], .residuals[] | {principal, right, resource}]' "$report")"
      ;;
  esac
  [ -n "$why" ] || [ -z "$(full_labels "$report")" ] || why="the report holds a cluster label not in full: $(full_labels "$report")"
  case "$1" in
    *-bare) [ -n "$why" ] || fail "a copy labelling by the bare name ($1) passed the label check" ;;
    *) [ -z "$why" ] || fail "$why ($1)" ;;
  esac
}
if row zc; then
  each cluster_label_row code-live code-live-no-location fence fence-no-location
  passed "(zc) a declared and a live finding, and the fence's declared and live credits and residuals, name the operator's cluster cluster:$project/us-central1/operator-cluster, with --location and without it, and the report holds no bare cluster name"
  each cluster_label_row code-bare fence-bare
  passed "(zc) control: a copy whose code step, or whose fence's declared credit, labels by the bare name fails the label check"
fi

# --- (gn) A guarded namespace on another cluster of the pool makes that cluster reviewed with the
# operator's cluster's rights, each holder named with the cluster's label; without one, the cluster
# keeps the guard rights' review; a copy that leaves the operator's rights out misses the holder,
# and a copy that still reports the namespace as a finding naming no principal is caught. ---
guarded_ns_row() {
  local script="$check" want="FINDING system:serviceaccount:apps:deployer: create serviceaccounts/token envoy-operator in envoy-operator on cluster $project/us-east1/other-cluster"
  local bare="FINDING cluster:$project/us-east1/other-cluster: namespace envoy-operator exists there"
  base_world
  add_cluster other-cluster us-east1
  edit "$world/clusters.json" 'map(if .name == "other-cluster" then . + {autopilot: {enabled: true}} else . end)'
  subject_grant other-cluster "$(sa_subject apps deployer)" create "" serviceaccounts token envoy-operator envoy-operator
  case "$1" in
    present | copy | old-finding) echo envoy-operator >>"$world/clusters/other-cluster/namespaces" ;;
  esac
  case "$1" in
    copy)
      script="$(script_copy no-operator-rights)"
      plant "$(dirname "$script")/operator-token-minters/step-workload-identity.sh" \
        '  [ "${#present[@]}" -eq 0 ] || join_rights guard_rights "$guard_rights" "$PAIR_RIGHTS" "$SECRET_RIGHTS"' '  :'
      ;;
    old-finding)
      # The rule before this change: the namespace itself a finding, its principal the cluster.
      script="$(script_copy namespace-finding)"
      plant "$(dirname "$script")/operator-token-minters/step-workload-identity.sh" '    echo "REVIEWED $principal: namespace ' \
        $'    finding "$principal" "namespace ${pair%%/*} exists there" namespace "$principal" "" ""\n    echo "REVIEWED $principal: namespace '
      ;;
  esac
  # Each item's report is its own world's: the items run at once (each), and one shared path let
  # another item's report be read as this one's (a present item failed so under load, 2026-11-27).
  run_script="$script" run --report "$world/guarded-ns.json"
  case "$1" in
    present)
      want_status 1 "a holder of the operator's token in envoy-operator on another cluster"
      want_line "$want" "a holder of the operator's token in envoy-operator on another cluster"
      ! has_prefix "$bare" || fail "the namespace on another cluster is still a finding that names no principal"
      jq -e --arg res "cluster:$project/us-east1/other-cluster" \
        'any(.findings[]; .principal == "system:serviceaccount:apps:deployer" and .resource == $res)' "$world/guarded-ns.json" >/dev/null ||
        fail "the holder's finding does not carry the cluster's label cluster:$project/us-east1/other-cluster"
      ;;
    absent)
      want_status 0 "the same grant on a cluster with no guarded namespace"
      ! has_prefix "$want" || fail "the operator's rights were asked on a cluster with no guarded namespace"
      want_text "PASS live: Workload Identity on $project/us-east1/other-cluster: no guarded namespace" "the same grant on a cluster with no guarded namespace"
      ;;
    copy) ! has_prefix "$want" || fail "a copy without the operator's rights still named the holder" ;;
    old-finding) has_prefix "$bare" || fail "a copy reporting the namespace as a finding was not caught by the principal-less check" ;;
  esac
}
if row gn; then
  each guarded_ns_row present absent copy old-finding
  passed "(gn) a guarded namespace on another cluster brings the operator's rights there, naming each holder with the cluster's label and no principal-less finding; without one the guard rights' review stands; copies without the operator's rights, or with the old namespace finding, are caught"
fi

# --- (hd) A disabled GKE Hub API is no empty fleet: Google keeps a disabled service's memberships,
# and whoever holds serviceusage.services.disable on the pool project, which no step reads, can turn
# it off, so it reads UNKNOWN, with --fleet none too. ---
hub_disabled_row() {
  local copy script="$check" disabled="UNKNOWN $fleet_step: the GKE Hub API is disabled in project $project (SERVICE_DISABLED), and refused the listing of projects/$project/locations/-/memberships"
  base_world
  case "$1" in
    disabled | disabled-fleet-none | disabled-audited | disabled-control)
      : >"$world/fleet-service-disabled"
      ;;
  esac
  case "$1" in
    disabled | disabled-fleet-none)
      if [ "$1" = disabled ]; then run --report "$temporary_dir/hub-disabled-$1.json"; else run --fleet none --report "$temporary_dir/hub-disabled-$1.json"; fi
      want_status 2 "a disabled GKE Hub API ($1)"
      want_text "$disabled" "a disabled GKE Hub API ($1)"
      ! has_prefix "PASS $fleet_step: " || fail "a disabled GKE Hub API ($1): the fleet step passed"
      jq -e 'all(.allowances[]; .flag != "gkehub-service-disabled")' "$temporary_dir/hub-disabled-$1.json" >/dev/null ||
        fail "a disabled GKE Hub API ($1) is still an allowance in --report"
      ;;
    disabled-audited)
      run --fleet none --audited-cluster "$project/us-central1/operator-cluster"
      want_status 2 "a disabled GKE Hub API beside --audited-cluster"
      want_text "UNKNOWN live: audited clusters: the fleet's memberships were not read whole" "a disabled GKE Hub API beside --audited-cluster"
      ;;
    disabled-control)
      copy="$(script_copy hub-disabled-as-none)"
      plant "$(dirname "$copy")/operator-token-minters/step-workload-identity.sh" \
        'HUB_ERROR="the GKE Hub API is disabled in project $POOL_PROJECT (SERVICE_DISABLED)' \
        'printf '"'"'{"resources":[]}\n'"'"' >"$3"; return 0; HUB_ERROR="the GKE Hub API is disabled in project $POOL_PROJECT (SERVICE_DISABLED)'
      run_script="$copy" run --fleet none
      want_status 0 "a copy reading a disabled GKE Hub API as none"
      want_text "PASS $fleet_step: the GKE Hub API lists no membership in the fleet, as --fleet none says" "a copy reading a disabled GKE Hub API as none"
      ;;
    denied)
      : >"$world/refuse-fleet"
      run
      want_status 2 "a GKE Hub permission denial"
      want_text "UNKNOWN $fleet_step: the GKE Hub API refused the listing" "a GKE Hub permission denial"
      ;;
    other-service)
      : >"$world/fleet-service-disabled-other-service"
      run
      want_status 2 "another disabled service"
      want_text "UNKNOWN $fleet_step: the GKE Hub API refused the listing" "another disabled service"
      ;;
    other-project)
      : >"$world/fleet-service-disabled-other-project"
      run
      want_status 2 "GKE Hub disabled in another project"
      want_text "UNKNOWN $fleet_step: the GKE Hub API refused the listing" "GKE Hub disabled in another project"
      ;;
  esac
}
if row hd; then
  each hub_disabled_row disabled disabled-fleet-none disabled-audited denied other-service other-project disabled-control
  passed "(hd) GKE Hub SERVICE_DISABLED in the pool project reads UNKNOWN naming it, with --fleet none and beside --audited-cluster too, as does any other refusal; a copy reading it as none passes, exit 0"
fi
