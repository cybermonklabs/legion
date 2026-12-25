#!/usr/bin/env bash
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
catalog() {
  local repo=$AGENT_INFRA_CATALOG_REPO ref=${AGENT_INFRA_CATALOG_REF:-main} program=$1 index path body
  local -a fetch
  shift
  if gh auth status > /dev/null 2>&1; then
    fetch=(sh -c 'gh api "repos/$1/contents/$2?ref=$3" -H "Accept: application/vnd.github.raw"' sh "$repo")
  else
    fetch=(agent-secrets GITHUB_READ --target "$repo" --reason "run.sh: read agent-infra's catalog at ref $ref for a Dispatch browser coverage Job" -- sh -c 'printf "Authorization: Bearer %s" "$GITHUB_READ" |
      curl -fsS -H @- -H "Accept: application/vnd.github.raw" "https://api.github.com/repos/$1/contents/$2?ref=$3"' sh "$repo")
  fi
  index=$("${fetch[@]}" catalog/index.json "$ref") || return
  path=$(jq -er --arg p "$program" '.programs[$p].file // error("the catalog index names no program \($p)")' <<< "$index") || return
  body=$("${fetch[@]}" "$path" "$ref") || return
  jq "$@" <<< "$body"
}
sha=${1:?usage: run.sh <sha> <real|stub> <shard> <shards> [deadline]} stack=${2:?} shard=${3:?} shards=${4:?}
deadline=${5:-5400}
NS=${BS_NAMESPACE:-}
[ -n "$NS" ] || { echo "run.sh: set BS_NAMESPACE to the build namespace the Job runs in" >&2; exit 2; }
[ -n "${AGENT_INFRA_CATALOG_REPO:-}" ] \
  || { echo "run.sh: set AGENT_INFRA_CATALOG_REPO to agent-infra's repository (owner/name), whose catalog names the clusters" >&2; exit 2; }
queue_seconds=${BS_QUEUE_SECONDS:-1800}
work=$(mktemp -d "${TMPDIR:-/tmp}/browser-cover.XXXXXX")
results=${RESULT_DIR:-$work}
kc=$work/kubeconfig
log=$work/pod.log
exec 3>&2
note() { printf 'run.sh %s %s/%s: %s\n' "$(date -u +%H:%M:%SZ)" "$stack" "$shard" "$*" >&3; }

"$here/render.sh" "$sha" "$stack" "$shard" "$shards" "$deadline" > "$work/job.yaml"
note "manifest $work/job.yaml"

read -r manager mloc mproject < <(catalog cluster -r '.clusters[] | select(.manager) | "\(.name) \(.location) \(.project)"')
mapfile -t workers < <(catalog cluster-grants -r --arg ns "$NS" '.clusters[] | select(any(.buildNamespaces[]; .name == $ns and .submit)) | "\(.name) \(.location) \(.project)"')
[ "${#workers[@]}" -gt 0 ] || { note "the catalog names no worker that takes Jobs in $NS"; exit 2; }
log_project=$(catalog cluster-grants -r '[.clusters[].project] | unique[]' | head -n 1)
for w in "${workers[@]}"; do
  read -r name loc project <<< "$w"
  KUBECONFIG=$kc gcloud container clusters get-credentials "$name" --location "$loc" --project "$project" < /dev/null > /dev/null 2>&1 \
    || { note "get-credentials for worker $name failed"; exit 2; }
done
KUBECONFIG=$kc gcloud container clusters get-credentials "$manager" --region "$mloc" --project "$mproject" < /dev/null > /dev/null 2>&1 \
  || { note "get-credentials for the manager $manager failed"; exit 2; }
mctx="gke_${mproject}_${mloc}_${manager}"
m() { KUBECONFIG=$kc kubectl --context "$mctx" -n "$NS" "$@"; }

managed=$(m create --dry-run=server -f "$work/job.yaml" -o jsonpath='{.spec.managedBy}') || { note "the server dry run refused the Job"; exit 2; }
[ "$managed" = kueue.x-k8s.io/multikueue ] || { note "the dry run's spec.managedBy is '$managed', not kueue.x-k8s.io/multikueue; not creating"; exit 2; }
[ -z "${BS_DRY_RUN:-}" ] || { note "BS_DRY_RUN is set: the dry run passed, nothing created"; exit 0; }
job=$(m create -f "$work/job.yaml" -o jsonpath='{.metadata.name}')
created=$(date +%s)
deleted=
cleanup() {
  if [ -z "$deleted" ]; then
    deleted=1
    if m delete job "$job" --ignore-not-found --wait=false > /dev/null 2>&1; then
      note "deleted Job $job on the manager"
      rm -f "$kc" "$work/gke_gcloud_auth_plugin_cache"
    else
      note "could not delete Job $job: run KUBECONFIG=$kc kubectl --context $mctx -n $NS delete job $job"
    fi
    note "the manifest and the pod's log stay in $work"
  fi
}
trap cleanup EXIT
trap 'exit 2' INT TERM
note "created Job $job in $NS on $manager"

job_state() { m get job "$job" -o jsonpath='{range .status.conditions[*]} {.type}={.status}{end}' 2> /dev/null || echo " NotFound"; }
ended() { case "$1" in *" Complete=True"* | *" Failed=True"* | *NotFound*) return 0 ;; *) return 1 ;; esac; }

uid=$(m get job "$job" -o jsonpath='{.metadata.uid}')
cluster=
while [ -z "$cluster" ]; do
  cluster=$(m get workloads.kueue.x-k8s.io -l "kueue.x-k8s.io/job-uid=$uid" -o jsonpath='{.items[0].status.clusterName}' 2> /dev/null) || cluster=
  [ -z "$cluster" ] || break
  state=$(job_state)
  if ended "$state"; then note "Job $job ended before a worker admitted it:$state"; exit 2; fi
  if [ $(( $(date +%s) - created )) -ge "$queue_seconds" ]; then
    note "no worker admitted $job in $queue_seconds s; its Workload says:"
    m get workloads.kueue.x-k8s.io -l "kueue.x-k8s.io/job-uid=$uid" -o jsonpath='{range .items[0].status.conditions[*]}  {.type}={.status} {.reason}: {.message}{"\n"}{end}' >&2 || true
    exit 2
  fi
  sleep 10
done
admitted=$(date +%s)
wctx=
for w in "${workers[@]}"; do
  read -r name loc project <<< "$w"
  [ "$name" != "$cluster" ] || wctx="gke_${project}_${loc}_${name}"
done
[ -n "$wctx" ] || { note "worker $cluster is not a worker of $NS in the catalog"; exit 2; }
k() { KUBECONFIG=$kc kubectl --context "$wctx" -n "$NS" "$@"; }
note "admitted on $cluster after $(( admitted - created )) s"

followed=
started=
while :; do
  state=$(job_state)
  pod=$(k get pods -l "batch.kubernetes.io/job-name=$job" --sort-by=.metadata.creationTimestamp -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2> /dev/null | awk 'NF {p = $0} END {print p}') || pod=
  if [ -n "$pod" ] && [ "$pod" != "$followed" ]; then
    cstate=$(k get pod "$pod" -o jsonpath='{.status.containerStatuses[?(@.name=="check")].state}' 2> /dev/null) || cstate=
    case "$cstate" in
      *running* | *terminated*)
        [ -n "$started" ] || started=$(date +%s)
        note "following pod $pod on $cluster (first container start $(( started - admitted )) s after admission)"
        k logs -f "pod/$pod" -c check > "$log.$pod" 2> "$work/logs.err" || note "kubectl logs ended with an error: $(head -c 300 "$work/logs.err")"
        cp "$log.$pod" "$log"
        cstate=$(k get pod "$pod" -o jsonpath='{.status.containerStatuses[?(@.name=="check")].state}' 2> /dev/null) || cstate=
        if ! grep -q '^BS-DONE' "$log.$pod" && [[ $cstate == *running* ]]; then
          note "the follow of $pod ended while its container runs; following again"
          sleep 5
        else
          followed=$pod
        fi
        continue
        ;;
      *)
        waiting=$(k get pod "$pod" -o jsonpath='{range .status.initContainerStatuses[*]}{.name}: {.state}{"\n"}{end}{.status.phase}' 2> /dev/null) || waiting=
        [ -z "$waiting" ] || note "pod $pod not started yet: $(tr '\n' ' ' <<< "$waiting" | head -c 400)"
        ;;
    esac
  fi
  if ended "$state"; then break; fi
  sleep 15
done
finished=$(date +%s)
note "Job $job ended:$state, $(( finished - created )) s after create"

if ! grep -q '^BS-DONE' "$log" 2> /dev/null; then
  if [ -z "$followed" ]; then
    followed=$(gcloud logging read "resource.type=\"k8s_container\" resource.labels.namespace_name=\"$NS\" labels.\"k8s-pod/job-name\"=\"$job\"" \
      --project "$log_project" --freshness=1d --limit 1 --format='value(resource.labels.pod_name)' 2> /dev/null) || followed=
  fi
  if [ -n "$followed" ]; then
    since=$(date -u -d "@$((created - 60))" +%Y-%m-%dT%H:%M:%SZ)
    for attempt in 1 2 3 4 5 6; do
      note "reading pod $followed's log from Cloud Logging (attempt $attempt)"
      gcloud logging read "resource.type=\"k8s_container\" resource.labels.namespace_name=\"$NS\" resource.labels.pod_name=\"$followed\" resource.labels.container_name=\"check\" timestamp>=\"$since\"" \
        --project "$log_project" --order=asc --format='value(textPayload)' > "$log" 2> "$work/logging.err" || note "gcloud logging read failed: $(head -c 300 "$work/logging.err")"
      ! grep -q '^BS-DONE' "$log" || break
      sleep 20
    done
  fi
fi

awk '/^BS-RESULT-BEGIN/ {skip = 1; print; next} /^BS-RESULT-END/ {skip = 0} !skip' "$log" 2> /dev/null || true
echo "== Job $job on ${cluster:-?}: queued $(( admitted - created )) s, ran $(( finished - admitted )) s, log $log"
grep -q '^BS-SETUP-FAILED' "$log" 2> /dev/null && { note "setup failed in the pod"; exit 2; }
grep -q '^BS-DONE' "$log" 2> /dev/null || { note "no BS-DONE in the log of $job; the shard's result is unknown"; exit 2; }
mkdir -p "$results"
out="$results/result-$stack-$shard.json"
awk '/^BS-RESULT-END/ {exit} on {print} /^BS-RESULT-BEGIN/ {on = 1}' "$log" | base64 -d | gunzip > "$out" \
  || { note "the result in $log does not decode"; exit 2; }
note "result $out ($(wc -c < "$out") bytes)"
exit 0
