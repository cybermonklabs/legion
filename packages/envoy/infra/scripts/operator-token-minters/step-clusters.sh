# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order
# operator-token-minters/step-clusters.sh: the step "live: clusters", and how a cluster is reached.
# Sourced by operator-token-minters.sh, whose header says what each step checks.
# --- live: clusters ---
# The operator's cluster is one name in one location. Two clusters of the project can share a name
# in two locations, and the one that is not the operator's, holding the namespace envoy-operator, is
# another cluster of the pool. --location says which; without it, the list's one cluster of that
# name is the operator's, and with two or more none is: the run says so, and reads none of them as
# the operator's or as another cluster.
step="live: clusters"
CLUSTERS_LISTED=false CLUSTERS_COMPLETE=false OPERATOR_FOUND=false OPERATOR_LOCATION="$LOCATION" POOL_LISTED=true
# PROJECT_CLUSTERS: <project>/<location>/<name> of each cluster the project's list holds, which the
# Workload Identity step reads, so its fleet part does not read one twice. GROUPS_CONFIG: the same
# key's Google Groups for RBAC, `on:<security group>` or `off` (groups_verdict). CLUSTER_SETTINGS:
# the same key's settings that authorize or authenticate outside RBAC and Google, `abac` and
# `identity` joined by commas (settings_verdict). AUTOPILOT: the same key's autopilot.enabled,
# `true` or `false`, which the RBAC step judges for the operator's cluster.
declare -A PROJECT_CLUSTERS=() GROUPS_CONFIG=() CLUSTER_SETTINGS=() AUTOPILOT=()
# SETTINGS_JQ: a cluster's CLUSTER_SETTINGS, from its JSON as the cluster list or describe gives it.
SETTINGS_JQ='([if .legacyAbac.enabled == true then "abac" else empty end,
  if .identityServiceConfig.enabled == true then "identity" else empty end] | join(","))'
mark
if [ -z "$PROJECT" ]; then
  unknown "$step" "no --project: the project that runs the operator's cluster is not named"
elif [ -z "$CLUSTER" ]; then
  unknown "$step" "no --cluster: the operator's cluster is not named"
elif ! have gcloud; then
  unknown "$step" "gcloud is not on PATH"
elif ! gcloud container clusters list --project="$PROJECT" --format=json --quiet >"$WORK/clusters.json" 2>"$WORK/clusters.err"; then
  unknown "$step" "gcloud container clusters list was refused (it needs container.clusters.list): $(first_line "$WORK/clusters.err")"
elif ! jq -r '.[] | [.name, .location] | @tsv' "$WORK/clusters.json" >"$WORK/clusters.tsv" 2>"$WORK/clusters.err.jq"; then
  unknown "$step" "gcloud container clusters list answered no JSON list: $(first_line "$WORK/clusters.err.jq")"
elif [ ! -s "$WORK/clusters.tsv" ]; then
  unknown "$step" "the project lists no cluster, so the operator's cluster cannot be read"
else
  CLUSTERS_LISTED=true
  # Settings last: read splits on a run of tabs as one, so an empty field elsewhere would shift.
  while IFS=$'\t' read -r name location groups autopilot settings; do
    PROJECT_CLUSTERS["$PROJECT/$location/$name"]=1
    GROUPS_CONFIG["$PROJECT/$location/$name"]="$groups"
    AUTOPILOT["$PROJECT/$location/$name"]="$autopilot"
    CLUSTER_SETTINGS["$PROJECT/$location/$name"]="$settings"
  done < <(jq -r '.[] | [.name, .location,
      (if .authenticatorGroupsConfig.enabled == true then "on:" + (.authenticatorGroupsConfig.securityGroup // "") else "off" end),
      (.autopilot.enabled == true | tostring), '"$SETTINGS_JQ"'] | @tsv' "$WORK/clusters.json")
  clusters_text="$(awk -F'\t' '{ printf "%s%s (%s)", (NR > 1 ? ", " : ""), $1, $2 }' "$WORK/clusters.tsv")"
  same_name="$(awk -F'\t' -v c="$CLUSTER" '$1 == c { n++; l = l (n > 1 ? ", " : "") $2 } END { print n + 0 "\t" l }' "$WORK/clusters.tsv")"
  if [ -n "$LOCATION" ]; then
    if [ -n "${PROJECT_CLUSTERS["$PROJECT/$LOCATION/$CLUSTER"]:-}" ]; then
      OPERATOR_FOUND=true
    else
      unknown "$step" "--cluster $CLUSTER --location $LOCATION is not among the project's clusters ($clusters_text)"
    fi
  elif [ "${same_name%%$'\t'*}" -eq 1 ]; then
    OPERATOR_FOUND=true OPERATOR_LOCATION="${same_name#*$'\t'}"
  elif [ "${same_name%%$'\t'*}" -eq 0 ]; then
    unknown "$step" "--cluster $CLUSTER is not among the project's clusters ($clusters_text)"
  else
    unknown "$step" "--cluster $CLUSTER names ${same_name%%$'\t'*} clusters of the project (in ${same_name#*$'\t'}), and no --location says which is the operator's, so none of them is read"
  fi
  # gcloud lists what the zones that answered hold, and says on stderr which did not ("The following
  # zones did not respond: ... List results may be incomplete."), exiting 0.
  if grep -q 'did not respond' "$WORK/clusters.err"; then
    unknown "$step" "gcloud container clusters list says its list is incomplete, so a cluster in a zone that did not answer is neither read nor counted: $(grep -m 1 'did not respond' "$WORK/clusters.err" | sed 's/[[:cntrl:]]/ /g')"
  else
    CLUSTERS_COMPLETE=true
  fi
  ! unchanged || pass "$step" "the project runs $clusters_text; the operator's is $CLUSTER in $OPERATOR_LOCATION"
fi

# The pool project's own clusters, when --pool-project names another project: each uses the
# workload pool too, so it is read as another cluster of the pool (pool-clusters.tsv: name,
# location, Google Groups for RBAC, settings).
: >"$WORK/pool-clusters.tsv"
if [ -n "$POOL_PROJECT" ] && [ "$POOL_PROJECT" != "$PROJECT" ]; then
  step="live: clusters of the pool project $POOL_PROJECT"
  POOL_LISTED=false
  mark
  if ! have gcloud; then
    unknown "$step" "gcloud is not on PATH"
  elif ! gcloud container clusters list --project="$POOL_PROJECT" --format=json --quiet >"$WORK/pool-clusters.json" 2>"$WORK/pool-clusters.err"; then
    unknown "$step" "gcloud container clusters list --project $POOL_PROJECT was refused (it needs container.clusters.list): $(first_line "$WORK/pool-clusters.err")"
  elif ! jq -r '.[] | [.name, .location,
      (if .authenticatorGroupsConfig.enabled == true then "on:" + (.authenticatorGroupsConfig.securityGroup // "") else "off" end),
      '"$SETTINGS_JQ"'] | @tsv' \
    "$WORK/pool-clusters.json" >"$WORK/pool-clusters.tsv" 2>"$WORK/pool-clusters.err.jq"; then
    unknown "$step" "gcloud container clusters list --project $POOL_PROJECT answered no JSON list: $(first_line "$WORK/pool-clusters.err.jq")"
    : >"$WORK/pool-clusters.tsv"
  else
    while IFS=$'\t' read -r name location groups settings; do
      PROJECT_CLUSTERS["$POOL_PROJECT/$location/$name"]=1
      GROUPS_CONFIG["$POOL_PROJECT/$location/$name"]="$groups"
      CLUSTER_SETTINGS["$POOL_PROJECT/$location/$name"]="$settings"
    done <"$WORK/pool-clusters.tsv"
    if grep -q 'did not respond' "$WORK/pool-clusters.err"; then
      unknown "$step" "gcloud container clusters list --project $POOL_PROJECT says its list is incomplete, so a cluster in a zone that did not answer is neither read nor counted: $(grep -m 1 'did not respond' "$WORK/pool-clusters.err" | sed 's/[[:cntrl:]]/ /g')"
    else
      POOL_LISTED=true
    fi
    if [ -s "$WORK/pool-clusters.tsv" ]; then
      ! unchanged || pass "$step" "the pool project runs $(awk -F'\t' '{ printf "%s%s (%s)", (NR > 1 ? ", " : ""), $1, $2 }' "$WORK/pool-clusters.tsv")"
    else
      ! unchanged || pass "$step" "the pool project runs no cluster"
    fi
  fi
fi

# kube_file NAME: sets KUBE to $WORK/kube/NAME, each byte of NAME outside A-Za-z0-9._- made _ in the
# C locale, as `tr -c 'A-Za-z0-9._-' '_'` makes it, with no process.
kube_file() { local LC_ALL=C; KUBE="$WORK/kube/${1//[^A-Za-z0-9._-]/_}"; }
# kube_for NAME LOCATION PROJECT: sets KUBE to a kubeconfig of this run's own for the GKE cluster;
# returns 1 with KUBE_ERROR. The caller's own kubeconfig is never read or written.
kube_for() {
  kube_file "gke_${3}_${2}_${1}"
  KUBE_ERROR=""
  if ! have kubectl; then
    KUBE_ERROR="kubectl is not on PATH"
    return 1
  fi
  if ! KUBECONFIG="$KUBE" gcloud container clusters get-credentials "$1" --location="$2" --project="$3" --quiet \
    ${CREDENTIALS_ARGS[@]+"${CREDENTIALS_ARGS[@]}"} >/dev/null 2>"$WORK/credentials.err"; then
    KUBE_ERROR="gcloud container clusters get-credentials $1 --location $2 --project $3 was refused (it needs container.clusters.get): $(first_line "$WORK/credentials.err")"
    return 1
  fi
}
# groups_config_of NAME LOCATION PROJECT: sets GROUPS_MODE, the GKE cluster's Google Groups for RBAC
# as GROUPS_CONFIG holds it: from a cluster list, or else `gcloud container clusters describe`, whose
# refusal is `unknown:<why>`. The describe sets the cluster's CLUSTER_SETTINGS too, `unread:<why>`
# when it was refused.
groups_config_of() {
  GROUPS_MODE="${GROUPS_CONFIG["$3/$2/$1"]:-}"
  [ -z "$GROUPS_MODE" ] || return 0
  if ! gcloud container clusters describe "$1" --location="$2" --project="$3" --format=json --quiet >"$WORK/describe.json" 2>"$WORK/describe.err"; then
    GROUPS_MODE="unknown:gcloud container clusters describe $1 was refused (it needs container.clusters.get): $(first_line "$WORK/describe.err")"
  elif ! GROUPS_MODE="$(jq -r 'if .authenticatorGroupsConfig.enabled == true then "on:" + (.authenticatorGroupsConfig.securityGroup // "") else "off" end' \
    "$WORK/describe.json" 2>"$WORK/describe.err")"; then
    GROUPS_MODE="unknown:gcloud container clusters describe $1 answered no JSON: $(first_line "$WORK/describe.err")"
  fi
  case "$GROUPS_MODE" in
    unknown:*) CLUSTER_SETTINGS["$3/$2/$1"]="unread:${GROUPS_MODE#unknown:}" ;;
    *) CLUSTER_SETTINGS["$3/$2/$1"]="$(jq -r "$SETTINGS_JQ" "$WORK/describe.json")" ;;
  esac
  GROUPS_CONFIG["$3/$2/$1"]="$GROUPS_MODE"
}
# kube_for_membership ID LOCATION: the same for a member of the pool project's fleet that is no GKE
# cluster, through the Connect gateway.
kube_for_membership() {
  kube_file "membership_${2}_${1}"
  KUBE_ERROR=""
  if ! have kubectl; then
    KUBE_ERROR="kubectl is not on PATH"
    return 1
  fi
  if ! KUBECONFIG="$KUBE" gcloud container fleet memberships get-credentials "$1" --location="$2" --project="$POOL_PROJECT" --quiet \
    >/dev/null 2>"$WORK/credentials.err"; then
    KUBE_ERROR="gcloud container fleet memberships get-credentials $1 --location $2 --project $POOL_PROJECT was refused (it needs gkehub.gateway.get and gkehub.gateway.generateCredentials): $(first_line "$WORK/credentials.err")"
    return 1
  fi
}
