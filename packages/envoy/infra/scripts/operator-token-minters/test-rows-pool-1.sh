# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

pool_facts() {
  case "$1" in
    clean-cluster)
      need_cluster other-cluster
      wants_start "PASS live: Workload Identity on $project/us-east1/other-cluster: "
      ;;
    member-cluster)
      add_cluster member-cluster us-east1
      add_member "$(jq -nc --arg p "$project" '{id: "other", location: "global", gke: {project: $p, location: "us-east1", cluster: "member-cluster"}}')"
      wants "PASS $fleet_step: 2 membership(s) listed, every location reached: 1 the operator's cluster, 1 read above as clusters of the project, 0 read here, and the fleet holds no scope"
      ;;
    namespace)
      add_cluster holding-cluster us-east1
      echo envoy-operator >>"$world/clusters/holding-cluster/namespaces"
      wants_start "FINDING cluster:$project/us-east1/holding-cluster: namespace envoy-operator exists there, so its ServiceAccount envoy-operator/envoy-operator acts as $gsa"
      ;;
    maker)
      holds other-cluster apps "create||namespaces|||"
      finds "create namespaces cluster-wide"
      ;;
    member-maker)
      holds edge-cluster apps "create||namespaces|||"
      finds "create namespaces cluster-wide"
      ;;
    other-project)
      make_cluster shared-cluster
      echo envoy-operator >>"$world/clusters/shared-cluster/namespaces"
      add_member '{"id": "shared", "location": "global", "gke": {"project": "other-project", "location": "us-east1", "cluster": "shared-cluster"}}'
      wants "FINDING cluster:other-project/us-east1/shared-cluster: namespace envoy-operator exists there, so its ServiceAccount envoy-operator/envoy-operator acts as $gsa through the workload pool $project.svc.id.goog"
      ;;
    unreachable)
      edit "$world/fleet.json" '.unreachable = ["us-west1"]'
      wants "UNKNOWN $fleet_step: the listing could not reach the locations us-west1, so a membership registered there is not listed"
      ;;
    refused-member)
      make_cluster edge-cluster
      add_member '{"id": "edge", "location": "global", "cluster": "edge-cluster", "refuse": true}'
      wants_start "UNKNOWN live: Workload Identity on fleet member edge: gcloud container fleet memberships get-credentials edge --location global --project $project was refused"
      owns "UNKNOWN live: Workload Identity on fleet member edge: it is no GKE cluster"
      ;;
    incomplete-list)
      : >"$world/missing-zones"
      wants_start "UNKNOWN live: clusters: gcloud container clusters list says its list is incomplete"
      wants "UNKNOWN live: Workload Identity: the project's cluster list is incomplete (live: clusters), so a cluster it leaves out is not read"
      ;;
  esac
}
if row g r; then
  shared 0 "clusters of the project with no holder" pool_facts clean-cluster member-cluster
  passed "(g) a second cluster whose system namespaces alone may make namespaces and ServiceAccounts exits 0"
  passed "(r) a fleet member that is one of the project's clusters is read once, by the project's step"
fi

if row g r; then
  shared 1 "a holder on another cluster of the pool" pool_facts namespace maker member-maker other-project
  passed "(g) the namespace envoy-operator on a second cluster exits 1 naming the cluster"
  passed "(g) a ServiceAccount outside the system namespaces of a second cluster that may make a namespace exits 1 naming the cluster"
  passed "(r) a fleet member that is no GKE cluster, on the listing's second page, whose cluster lets a ServiceAccount make a namespace, exits 1 naming it"
  passed "(r) a GKE fleet member in another project holding the namespace envoy-operator exits 1 naming the cluster"
fi

if row r; then
  shared 2 "a cluster or a membership that is not listed or read" pool_facts unreachable refused-member incomplete-list
  passed "(r) a fleet listing that could not reach a location exits 2 with UNKNOWN"
  passed "(r) a fleet member whose credentials are refused exits 2 with UNKNOWN"
  passed "(r) a cluster list gcloud says is incomplete exits 2 with UNKNOWN"
fi

if row g; then
  base_world
  add_cluster other-cluster us-east1
  echo envoy-operator-control >>"$world/clusters/other-cluster/namespaces"
  run --namespace envoy-operator-control --gsa "$control_gsa"
  want_status 1 "the scratch namespace on a second cluster"
  want_text "FINDING cluster:example-project/us-east1/other-cluster: namespace envoy-operator-control exists there" "the scratch namespace on a second cluster"
  passed "(g) the scratch namespace envoy-operator-control made on a second cluster exits 1 naming the cluster (the plan's control)"
fi

if row r; then
  base_world
  edit "$world/fleet.json" '.memberships = []'
  run
  want_status 2 "an empty fleet"
  want_line "UNKNOWN $fleet_step: the GKE Hub API lists no membership in the fleet, so an answer that saw nothing cannot be told from a fleet that holds none (--fleet none says it has none)" \
    "an empty fleet"
  passed "(r) a fleet the API answers with no membership reads UNKNOWN, naming --fleet none"
fi

if row r; then
  base_world
  : >"$world/refuse-fleet"
  run
  want_status 2 "a refused fleet listing"
  want_text "UNKNOWN $fleet_step: the GKE Hub API refused the listing of projects/$project/locations/-/memberships (it needs gkehub.memberships.list there): 403 PERMISSION_DENIED Permission 'gkehub.memberships.list' denied" \
    "a refused fleet listing"
  passed "(r) a refused fleet listing exits 2 with UNKNOWN naming the permission"
fi

if row r; then
  base_world
  : >"$world/refuse-token"
  run
  want_status 2 "no access token"
  want_text "UNKNOWN $fleet_step: gcloud auth print-access-token gave no access token for the running identity" "no access token"
  passed "(r) no access token for the running identity exits 2 with UNKNOWN"
fi

if row r; then
  base_world
  run --pool-project other-pool
  [ "$status" -ne 0 ] || fail "--pool-project other-pool: exit 0"
  want_text "UNKNOWN live: minters of $gsa: the analysis does not list serviceAccount:other-pool.svc.id.goog[envoy-operator/envoy-operator]" \
    "--pool-project other-pool"
  want_text "UNKNOWN live: Workload Identity: the fleet of project other-pool: the GKE Hub API refused the listing" "--pool-project other-pool"
  passed "(r) --pool-project naming another pool than the operator's member names cannot read clean"
fi
