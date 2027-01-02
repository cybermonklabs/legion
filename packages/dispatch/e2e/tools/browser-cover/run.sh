#!/usr/bin/env bash
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
sha=${1:?usage: run.sh <sha> <real|stub> <shard> <shards> [deadline]} stack=${2:?} shard=${3:?} shards=${4:?}
deadline=${5:-5400}
NS=${BS_NAMESPACE:-}
[ -n "$NS" ] || { echo "run.sh: set BS_NAMESPACE to the build namespace the Job runs in" >&2; exit 2; }
mctx=${BS_MANAGER_CONTEXT:-}
[[ -n ${mctx//[[:space:]]/} && $mctx != *[[:cntrl:]]* ]] \
  || { echo "run.sh: set BS_MANAGER_CONTEXT to the manager's kubeconfig context" >&2; exit 2; }
log_project=${BS_LOG_PROJECT:-}
workers=$(jq -cse --arg logs "$log_project" '
  select(length == 1) | .[0]
  | select(type == "object" and (length > 0 or $logs != ""))
  | select(all(to_entries[]; (.key | test("^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$"))
      and (.value | type == "string" and test("[^[:space:]]") and (test("[[:cntrl:]]") | not))))
' 2>/dev/null <<< "${BS_WORKER_CONTEXTS:-}") \
  || { echo "run.sh: set BS_WORKER_CONTEXTS to a JSON object mapping MultiKueue worker names to kubeconfig contexts, which may be empty only with BS_LOG_PROJECT" >&2; exit 2; }
queue_seconds=${BS_QUEUE_SECONDS:-1800}
work=$(mktemp -d "${TMPDIR:-/tmp}/browser-cover.XXXXXX")
results=${RESULT_DIR:-$work}
log=$work/pod.log
exec 3>&2
note() { printf 'run.sh %s %s/%s: %s\n' "$(date -u +%H:%M:%SZ)" "$stack" "$shard" "$*" >&3; }

"$here/render.sh" "$sha" "$stack" "$shard" "$shards" "$deadline" > "$work/job.yaml"
note "manifest $work/job.yaml"
if ! kubectl config view -o 'jsonpath-as-json={.contexts[*].name}' 2>/dev/null |
  jq -e --arg manager "$mctx" --argjson workers "$workers" \
    'type == "array" and ([$manager, $workers[]] - . == [])' >/dev/null 2>&1; then
  note "cannot verify BS_MANAGER_CONTEXT and every BS_WORKER_CONTEXTS value in the local kubeconfig; not creating"
  exit 2
fi

m() { kubectl --context "$mctx" -n "$NS" "$@"; }

managed=$(m create --dry-run=server -f "$work/job.yaml" -o jsonpath='{.spec.managedBy}') || { note "the server dry run refused the Job"; exit 2; }
[ "$managed" = kueue.x-k8s.io/multikueue ] || { note "the dry run's spec.managedBy is '$managed', not kueue.x-k8s.io/multikueue; not creating"; exit 2; }
[ -z "${BS_DRY_RUN:-}" ] || { note "BS_DRY_RUN is set: the dry run passed, nothing created"; exit 0; }
identity=$(m create -f "$work/job.yaml" -o jsonpath='{.metadata.name} {.metadata.uid}')
job=${identity% *} uid=${identity#* }
trap '
  if m delete job "$job" --ignore-not-found --wait=false > /dev/null 2>&1; then
    note "deleted Job $job on the manager"
  else
    note "could not delete Job $job. Use the same KUBECONFIG and manager context $mctx, namespace $NS. Verify the Job identity before retrying cleanup."
  fi
  note "the manifest and the pod log stay in $work"
' EXIT
trap 'exit 2' INT TERM
created=$(date +%s)
note "created Job $job in $NS on $mctx"

unread=0
read_state() {
  if state=$(m get job "$job" --ignore-not-found -o jsonpath='{.metadata.name}{range .status.conditions[*]} {.type}={.status}{end}' 2> "$work/state.err"); then
    unread=0 state=${state:-"$job NotFound"}
    state=${state#"$job"}
    return 0
  fi
  state='' unread=$(( unread + 1 ))
  note "could not read Job $job on the manager (try $unread of 40): $(head -c 300 "$work/state.err")"
  [ "$unread" -lt 40 ] || { note "Job $job stays unread; its result is unknown"; exit 2; }
}
ended() { case "$1" in *" Complete=True"* | *" Failed=True"* | *NotFound*) return 0 ;; *) return 1 ;; esac; }

cluster=
while [ -z "$cluster" ]; do
  cluster=$(m get workloads.kueue.x-k8s.io -l "kueue.x-k8s.io/job-uid=$uid" -o jsonpath='{.items[0].status.clusterName}' 2> /dev/null) || cluster=
  [ -z "$cluster" ] || break
  read_state
  if ended "$state"; then note "Job $job ended before a worker admitted it:$state"; exit 2; fi
  if [ $(( $(date +%s) - created )) -ge "$queue_seconds" ]; then
    note "no worker admitted $job in $queue_seconds s; its Workload says:"
    m get workloads.kueue.x-k8s.io -l "kueue.x-k8s.io/job-uid=$uid" -o jsonpath='{range .items[0].status.conditions[*]}  {.type}={.status} {.reason}: {.message}{"\n"}{end}' >&2 || true
    exit 2
  fi
  sleep 10
done
admitted=$(date +%s)
note "admitted on $cluster after $(( admitted - created )) s"
if ! wctx=$(jq -er --arg worker "$cluster" '.[$worker]' <<< "$workers"); then
  wctx=
  [ -n "$log_project" ] || { note "assigned worker $cluster has no context in BS_WORKER_CONTEXTS"; exit 2; }
  note "worker $cluster has no context in BS_WORKER_CONTEXTS: waiting for the Job's end on the manager, then reading its log from Cloud Logging"
fi
k() { [ -n "$wctx" ] && kubectl --context "$wctx" -n "$NS" "$@"; }

followed=
started=
while :; do
  read_state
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

result() {
  awk '
    /^BS-RESULT-BEGIN/ { if (state != 0 || $0 !~ /^BS-RESULT-BEGIN( [0-9]+ bytes)?$/) exit 1; state = 1; next }
    /^BS-RESULT-END/   { if (state != 1 || $0 != "BS-RESULT-END") exit 1; state = 2; next }
    /^BS-DONE/         { if (state != 2 || $0 != "BS-DONE") exit 1; state = 3; next }
    /^BS-NO-RESULT/    { exit 1 }
    state == 1         { print }
    END                { if (state != 3) exit 1 }
  ' "$log" | base64 -d | gunzip
}
settled() { grep -q '^BS-DONE' "$log" && { grep -qE '^BS-(SETUP-FAILED|NO-RESULT)' "$log" || result > /dev/null 2>&1; }; }

from_cloud=
if [ -n "$log_project" ] && ! grep -q '^BS-DONE' "$log" 2> /dev/null; then
  from_cloud=1 pod=$followed
  logging() { gcloud logging read "$@" --project "$log_project"; }
  since=$(date -u -d "@$((created - 60))" +%Y-%m-%dT%H:%M:%SZ)
  for attempt in 1 2 3 4 5 6; do
    if [ -z "$followed" ]; then
      named=$(logging "resource.type=\"k8s_container\" resource.labels.namespace_name=\"$NS\" labels.\"k8s-pod/job-name\"=\"$job\"" \
        --freshness=1d --limit 1 --format='value(resource.labels.pod_name)' 2> "$work/logging.err") ||
        note "gcloud logging read failed: $(head -c 300 "$work/logging.err")"
      pod=${named:-$pod}
    fi
    if [ -n "$pod" ]; then
      note "reading pod $pod's log from Cloud Logging (attempt $attempt)"
      logging "resource.type=\"k8s_container\" resource.labels.namespace_name=\"$NS\" resource.labels.pod_name=\"$pod\" resource.labels.container_name=\"check\" timestamp>=\"$since\"" \
        --order=asc --format='value(textPayload)' > "$log" 2> "$work/logging.err" || note "gcloud logging read failed: $(head -c 300 "$work/logging.err")"
      ! settled || break
    fi
    sleep 20
  done
fi

awk '/^BS-RESULT-BEGIN/ {skip = 1; print; next} /^BS-RESULT-END/ {skip = 0} !skip' "$log" 2> /dev/null || true
echo "== Job $job on ${cluster:-?}: queued $(( admitted - created )) s, ran $(( finished - admitted )) s, log $log"
grep -q '^BS-SETUP-FAILED' "$log" 2> /dev/null && { note "setup failed in the pod"; exit 2; }
[ -z "$from_cloud" ] || [[ $state == *" Complete=True"* ]] || { note "Job $job did not complete:$state"; exit 2; }
grep -q '^BS-DONE' "$log" 2> /dev/null || { note "no BS-DONE in the log of $job; the shard's result is unknown"; exit 2; }
decoded=$work/decoded.json
if ! result >"$decoded"; then
  note "expected one complete, decodable coverage result in $log"
  exit 2
fi
if ! jq -se --arg sha "$sha" --arg stack "$stack" --argjson shard "$shard" --argjson shards "$shards" '
  length == 1 and (.[0] |
    .meta.sha == $sha and .meta.stack == $stack and .meta.shard == $shard and .meta.shards == $shards and
    .meta.suiteExit == 0 and (.files | type == "array") and (.rows | type == "array") and
    (.files as $files |
      (["github.com/cybermonklabs/legion/packages/envoy", "github.com/sjawhar/envoy"] |
        map(. + "/cmd/dispatch/zz_browserselect_cover.go")) as $collector |
      def mapped: type == "array" and all(.[];
        type == "number" and . >= 0 and . == floor and ($files[.] | type == "string" and test("\\S")));
      all(.rows[]; (.js | mapped) and (.goRow | mapped)) and
      any(.rows[]; .status == "passed" and (
        (.js | length) > 0 or
        ($stack == "real" and ((.goRow | map($files[.])) - $collector) != [])
      ))
    )
  )
' "$decoded" >/dev/null; then
  note "expected one successful suite with mapped row coverage for this shard; inspect $decoded"
  exit 2
fi
mkdir -p "$results"
out="$results/result-$stack-$shard.json"
mv -T -- "$decoded" "$out" || { note "could not publish coverage at $out"; exit 2; }
note "result $out ($(wc -c < "$out") bytes)"
exit 0
