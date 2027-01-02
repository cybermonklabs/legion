# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

pool_row() {
  base_world
  case "$1" in
    holds)
      mkdir -p "$world/pool-clusters"
      jq -n '[{name: "pool-cluster", location: "us-west1", status: "RUNNING"}]' >"$world/pool-clusters/example-pool.json"
      make_cluster pool-cluster
      echo envoy-operator >>"$world/clusters/pool-cluster/namespaces"
      run --pool-project example-pool
      want_status 1 "the pool project's cluster holding envoy-operator"
      want_line "FINDING cluster:example-pool/us-west1/pool-cluster: namespace envoy-operator exists there, so its ServiceAccount envoy-operator/envoy-operator acts as $gsa through the workload pool example-pool.svc.id.goog" \
        "the pool project's cluster holding envoy-operator"
      ;;
    refused)
      run --pool-project other-pool
      [ "$status" -ne 0 ] || fail "a pool project whose clusters cannot be listed: exit 0"
      want_text "UNKNOWN live: clusters of the pool project other-pool: gcloud container clusters list --project other-pool was refused (it needs container.clusters.list)" \
        "a pool project whose clusters cannot be listed"
      ;;
  esac
}
if matrix az; then
  each pool_row holds refused
  passed "(az) the pool project's own cluster holding envoy-operator exits 1, and a pool project whose clusters cannot be listed reads UNKNOWN"
fi

fleet_facts() {
  local abac="legacy ABAC is on, so the cluster authorizes requests by its ABAC policies beside RBAC, which no review here sees"
  local scopes="projects/$project/locations"
  case "$1" in
    scope | second-page)
      [ -e "$world/scopes.json" ] || echo '[]' >"$world/scopes.json"
      if [ "$1" = scope ]; then
        edit "$world/scopes.json" '. + [{name: $n, uid: "uid-team-a"}]' --arg n "$scopes/global/scopes/team-a"
        wants "UNKNOWN $fleet_step: the fleet holds the scope $scopes/global/scopes/team-a, whose namespaces and RBAC role bindings reach every member cluster bound to it, which this check does not analyse"
      else
        edit "$world/scopes.json" '. + [{name: $n}]' --arg n "$scopes/us-east1/scopes/team-b"
        wants_start "UNKNOWN $fleet_step: the fleet holds the scope $scopes/us-east1/scopes/team-b,"
      fi
      ;;
    refused-scopes)
      : >"$world/refuse-scopes"
      wants_start "UNKNOWN $fleet_step: the GKE Hub API refused the listing of projects/$project/locations/-/scopes (it needs gkehub.scopes.list there)"
      ;;
    not-gke)
      edge_member
      wants "$edge_unread"
      ;;
    operator-abac)
      edit "$world/clusters.json" 'map(if .name == "operator-cluster" then . + {legacyAbac: {enabled: true}} else . end)'
      wants "UNKNOWN live: RBAC on operator-cluster: $abac"
      ;;
    operator-standard)
      edit "$world/clusters.json" 'map(if .name == "operator-cluster" then del(.autopilot) else . end)'
      wants "UNKNOWN live: RBAC on operator-cluster: the cluster is GKE Standard, not Autopilot, so a privileged or hostPath pod on the operator's node can read the kubelet's credentials and the operator's ServiceAccount token there, a node escape no RBAC review here sees"
      ;;
    other-identity)
      need_cluster other-cluster
      edit "$world/clusters.json" 'map(if .name == "other-cluster" then . + {identityServiceConfig: {enabled: true}} else . end)'
      wants "UNKNOWN live: Workload Identity on $project/us-east1/other-cluster: the identity service for GKE is on, so the cluster takes users and groups from an outside identity provider, whose members this check cannot list"
      ;;
    member-abac)
      need_cluster grade-cluster
      edit "$world/fleet.json" '.memberships |= map(if .id == "grade" then . + {settings: {legacyAbac: {enabled: true}}} else . end)'
      wants "UNKNOWN $grade_step: $abac"
      ;;
  esac
}
if row bm by bp; then
  shared 2 "a scope, a cluster or a setting that the audit cannot judge" fleet_facts scope second-page not-gke operator-abac other-identity
  passed "(bm) a fleet scope, on the listing's first page or its second, reads UNKNOWN"
  passed "(by) a fleet member that is no GKE cluster reads UNKNOWN unless --rbac-only-member names it"
  passed "(bp) legacy ABAC on the operator's cluster, or the identity service on another of the project, reads UNKNOWN"
fi

if row bm bp bz; then
  shared 2 "a refused scope listing, a setting of a fleet member, or the operator's cluster on GKE Standard" fleet_facts refused-scopes operator-standard member-abac
  passed "(bm) a refused scope listing reads UNKNOWN"
  passed "(bp) legacy ABAC on a GKE fleet member reads UNKNOWN"
  passed "(bz) the operator's cluster on GKE Standard reads UNKNOWN naming the node escape"

  base_world
  run
  want_status 0 "a fleet with no scope"
  want_text "PASS $fleet_step: 1 membership(s) listed, every location reached" "a fleet with no scope"
  want_text ", and the fleet holds no scope" "a fleet with no scope"
  passed "(bm) a fleet with no scope says so"
fi

fleet_none_row() {
  base_world
  case "$1" in
    empty)
      edit "$world/fleet.json" '.memberships = []'
      run --fleet none
      want_status 0 "--fleet none and an empty fleet"
      want_line "PASS $fleet_step: the GKE Hub API lists no membership in the fleet, as --fleet none says, and the fleet holds no scope" \
        "--fleet none and an empty fleet"
      ;;
    member)
      run --fleet none
      want_status 1 "--fleet none beside a membership"
      want_line "FINDING membership:$project/global/operator-cluster: is registered to the fleet of project $project, though --fleet none says it has no member" \
        "--fleet none beside a membership"
      ;;
    bad)
      run --fleet some
      want_status 2 "--fleet some"
      want_text "operator-token-minters: --fleet takes none and nothing else" "--fleet some"
      ! has_prefix "some" || fail "the usage error printed the value given to --fleet"
      ;;
  esac
}
if matrix bx; then
  each fleet_none_row empty member bad
  passed "(bx) --fleet none passes an empty membership listing and finds a listed membership; --fleet takes none alone"
fi

if row by; then
  base_world
  edge_member
  run --rbac-only-member edge
  want_status 0 "a non-GKE member named RBAC-only"
  want_text "PASS live: Workload Identity on fleet member edge: " "a non-GKE member named RBAC-only"
  passed "(by) a fleet member that is no GKE cluster and that --rbac-only-member names passes"
fi

if row bt; then
  base_world
  grade_member
  iam "$grade_res" roles/container.admin user:dev@example.com
  subject_grant grade-cluster "$(sa_subject apps deployer)" impersonate "" users "" "" dev@example.com
  run
  want_status 1 "apps/deployer may impersonate dev@example.com by name on the fleet member"
  want_line "FINDING system:serviceaccount:apps:deployer: impersonate users dev@example.com cluster-wide on cluster example-grade/us-east1/grade-cluster" \
    "apps/deployer may impersonate dev@example.com by name on the fleet member"
  passed "(bt) who may impersonate, by name, a holder of a fleet member project's GKE IAM permissions on that member exits 1 naming the user"
fi
