#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export HOME=$work TMPDIR=$work RESULT_DIR=$work PATH="$work:$PATH"
export BS_MANAGER_CONTEXT=manager BS_WORKER_CONTEXTS='{"worker":"worker-read"}' BS_NAMESPACE=off
export BS_STORAGE_CLASS=null BS_RUNTIME_CLASS=isolated BS_NODE_SELECTOR='{"example.invalid/size":"batch"}'
export BS_LABEL_DOMAIN=example.invalid BS_JOB_OWNER=operator BS_JOB_PROJECT=example
sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
fail() { echo "FAIL: $*" >&2; cat "$work/output" >&2; exit 1; }
cat >"$work/kubectl" <<'SH'
#!/usr/bin/env bash
set -eu
if [[ $* == 'config view -o jsonpath-as-json={.contexts[*].name}' ]]; then
  echo '["manager","worker-read","elsewhere","worker read.*","unrelated-context"]'
  exit "${CONTEXT_STATUS:-0}"
fi
printf '%s\n' "$*" >>"$HOME/calls"
[[ $1 == --context && $3 == -n && $4 == off ]]
context=$2
shift 4
case "$context:$*" in
  'manager:create --dry-run=server '*) cp "$4" "$HOME/job"; echo "${MANAGED_BY:-kueue.x-k8s.io/multikueue}" ;;
  'manager:create '*) cmp "$3" "$HOME/job"; echo coverage ;;
  'manager:get job coverage '*uid*) echo uid ;;
  'manager:get job coverage '*) echo ' Complete=True' ;;
  'manager:get workloads.kueue.x-k8s.io '*) echo worker ;;
  'worker-read:get pods '*) echo coverage-pod ;;
  'worker-read:get pod coverage-pod '*) echo terminated ;;
  'worker-read:logs '*) [[ -z ${BS_LOG_PROJECT:-} ]] || exit 1; cat "$HOME/report" ;;
  'manager:delete job coverage '*)
    if [[ -n ${REFUSE_DELETE:-} ]]; then
      [[ ${KUBECONFIG:-} == "$HOME/selected config" ]] || exit 95
      touch "$HOME/refused"
      exit 1
    fi
    touch "$HOME/deleted" ;;
  *) exit 94 ;;
esac
SH
cat >"$work/gcloud" <<'SH'
#!/usr/bin/env bash
set -eu
[[ $1 == logging && $2 == read && $3 == *'pod_name="coverage-pod"'* && $* == *'--project example-logs'* ]]
touch "$HOME/cloud"
cat "$HOME/report"
SH
chmod +x "$work/kubectl" "$work/gcloud"
shard() { bash "$here/run.sh" "$sha" stub 1 1 >"$work/output" 2>&1; }
for bad in 'BS_MANAGER_CONTEXT=' 'BS_WORKER_CONTEXTS={}' 'BS_WORKER_CONTEXTS={"worker":""}' \
  'BS_WORKER_CONTEXTS={"worker":"name\nother"}' 'BS_JOB_OWNER=' 'BS_NODE_SELECTOR={"key":false}'; do
  if env "$bad" bash "$here/run.sh" "$sha" stub 1 1 >"$work/output" 2>&1; then fail "accepted $bad"; fi
  grep -q "${bad%%=*}" "$work/output" || fail "wrong error for $bad"
  [[ ! -e $work/calls ]] || fail "cluster call on $bad"
done
for value in 'BS_WORKER_CONTEXTS={"worker":"missing"}' 'BS_WORKER_CONTEXTS={"worker":"worker"}' \
  'BS_WORKER_CONTEXTS={"worker":"worker-read","backup":"missing"}' 'BS_MANAGER_CONTEXT=absent' 'CONTEXT_STATUS=1'; do
  rc=0
  env BS_LOG_PROJECT= "$value" bash "$here/run.sh" "$sha" stub 1 1 >"$work/output" 2>&1 || rc=$?
  [[ $rc == 2 && ! -e $work/calls ]] || fail "contacted a cluster or missed refusal for $value"
  grep -q 'kubeconfig' "$work/output" || fail "missing context diagnostic for $value"
  ! grep -q 'unrelated-context' "$work/output" || fail 'printed local context inventory'
done
MANAGED_BY=wrong bash "$here/all.sh" "$sha" 1 "$work/shards" >"$work/output" 2>&1 && fail 'shard failure lost'
[[ $(wc -l <"$work/calls") == 2 && $(grep -c 'create --dry-run=server' "$work/calls") == 2 ]] || fail 'submitted a refused Job'
: >"$work/calls"
BS_WORKER_CONTEXTS='{"worker":"worker read.*","another":"manager"}' BS_DRY_RUN=1 shard || fail 'dry run'
[[ $(wc -l <"$work/calls") == 1 ]] || fail 'dry run submitted a Job'
yq -o=json '.' "$work/job" | jq -e --argjson selector "$BS_NODE_SELECTOR" '
  .metadata.namespace == "off" and .spec.template.metadata.labels.owner == "operator" and
  .spec.template.metadata.labels.project == "example" and
  .spec.template.metadata.labels["example.invalid/kind"] == "legion-browser-cover" and
  (.spec.template.spec | .nodeSelector == $selector and .runtimeClassName == "isolated" and
    ([.volumes[] | select(.name == "work") | .ephemeral.volumeClaimTemplate.spec.storageClassName] == ["null"]))' \
  >/dev/null || fail 'wrong placement or missing or duplicate work volume'
mkdir -p "$work/plants" "$work/res/gocover/c/server"
yq -r '.spec.template.spec.containers[0].env[] | select(.name == "BS_PLANTS") | .value' "$work/job" | base64 -d | tar xz -C "$work/plants"
echo handler.go >"$work/res/gocover/c/server/both~row1.files"
echo other.go >"$work/res/gocover/c/server/both~unrelated.files"
echo '{}' >"$work/res/meta.json"
echo '{"files":["unused.ts","view.ts"],"rows":[{"key":"row1","jsFiles":[1]}],"chunks":{},"unmatched":[],"mismatched":[],"distFiles":[]}' >"$work/res/js-map.json"
python3 "$work/plants/assemble.py" "$work/res" "$work/out.json"
jq -e '.files as $f | .rows | length == 1 and .[0].key == "row1" and (.[0].js | map($f[.])) == ["view.ts"] and (.[0].goRow | map($f[.])) == ["handler.go"]' "$work/out.json" >/dev/null
{
  echo BS-RESULT-BEGIN
  gzip -c "$work/out.json" | base64
  echo BS-RESULT-END
  echo BS-DONE
} >"$work/report"
BS_WORKER_CONTEXTS='{"other":"elsewhere"}' shard && fail 'accepted unmapped worker'
[[ -f $work/deleted && ! -f $work/result-stub-1.json ]] || fail 'unmapped worker was not cleaned up'
for project in '' example-logs; do
  rm -f "$work/deleted" "$work/result-stub-1.json"
  BS_LOG_PROJECT=$project shard || fail 'coverage read'
  cmp "$work/out.json" "$work/result-stub-1.json"
  [[ -f $work/deleted ]] || fail 'missing manager cleanup'
  if [[ -n $project ]]; then [[ -f $work/cloud ]]; else [[ ! -f $work/cloud ]]; fi
done
export KUBECONFIG="$work/default config"
for worker in worker other; do
  rm -f "$work/refused"
  rc=0
  KUBECONFIG="$work/selected config" REFUSE_DELETE=1 BS_WORKER_CONTEXTS="{\"$worker\":\"worker-read\"}" shard || rc=$?
  [[ -e $work/refused ]] || fail 'delete did not use the original kubeconfig'
  if [[ $worker == worker ]]; then
    [[ $rc == 0 ]] || fail 'delete refusal lost successful result'
    cmp "$work/out.json" "$work/result-stub-1.json"
  else
    [[ $rc == 2 ]] || fail 'delete refusal lost worker failure'
  fi
  grep -Fq 'same KUBECONFIG' "$work/output" || fail 'cleanup omitted the original kubeconfig requirement'
  grep -Fq 'context manager, namespace off' "$work/output" || fail 'cleanup omitted its target'
  ! grep -qE 'kubectl .*delete|selected config|default config' "$work/output" || fail 'cleanup printed a bare delete or kubeconfig path'
done
echo 'PASS: admission, placement, assembled row and both log transports, cleanup and failed shards'
