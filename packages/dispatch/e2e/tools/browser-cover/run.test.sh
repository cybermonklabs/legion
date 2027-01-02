#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export HOME=$work TMPDIR=$work RESULT_DIR=$work PATH="$work:$PATH"
unset BS_DRY_RUN BS_LOG_PROJECT
export BS_MANAGER_CONTEXT=manager BS_WORKER_CONTEXTS='{"worker":"worker-read"}' BS_NAMESPACE=off
export BS_STORAGE_CLASS=null BS_RUNTIME_CLASS=isolated BS_NODE_SELECTOR='{"example.invalid/size":"batch"}'
export BS_LABEL_DOMAIN=example.invalid BS_JOB_OWNER=operator BS_JOB_PROJECT=example
sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
fail() { echo "FAIL: $*" >&2; cat "$work/output" >&2; exit 1; }
for tool in python3 gzip gunzip base64 awk date mktemp jq tar yq; do
  command -v "$tool" >/dev/null || { echo "missing test tool: $tool" >&2; exit 1; }
done
cat >"$work/kubectl" <<'SH'
#!/usr/bin/env bash
set -eu
if [[ $* == 'config view -o jsonpath-as-json={.contexts[*].name}' ]]; then
  echo '["manager","worker-read","elsewhere","worker read.*","unrelated-context"]'
  exit "${CONTEXT_STATUS:-0}"
fi
if [[ -n ${REFUSE_SHARDS:-} ]]; then
  printf 'manager call: %s\n' "$*" >&2
  [[ $* == '--context manager -n off create --dry-run=server '* ]] || exit 95
  echo wrong
  exit 0
fi
printf '%s\n' "$*" >>"$HOME/calls"
[[ $1 == --context && $3 == -n && $4 == off ]]
context=$2
shift 4
case "$context:$*" in
  'manager:create --dry-run=server '*) cp "$4" "$HOME/job"; echo "${MANAGED_BY:-kueue.x-k8s.io/multikueue}" ;;
  'manager:create '*) cmp "$3" "$HOME/job"; echo coverage uid ;;
  'manager:get job coverage '*)
    echo >>"$HOME/looks"
    looks=$(wc -l <"$HOME/looks")
    if ((looks <= ${UNREAD_STATES:-0} || looks % ${READ_EACH:-1})); then echo 'net/http: TLS handshake timeout' >&2; exit 1; fi
    ((looks != ${READ_EACH:-0})) || JOB_END=Suspended
    [[ -n ${JOB_GONE:-} ]] || echo "coverage ${JOB_END:-Complete}=True" ;;
  'manager:get workloads.kueue.x-k8s.io -l kueue.x-k8s.io/job-uid=uid '*) echo worker ;;
  'worker-read:get pods '*) [[ -n ${POD_GONE:-} ]] || echo coverage-pod ;;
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
[[ $1 == logging && $2 == read && $* == *'--project example-logs'* ]]
echo "$3" >>"$HOME/cloud"
reads=$(wc -l <"$HOME/cloud")
case $3 in
  *'labels."k8s-pod/job-name"="coverage"')
    if [[ -n ${DENIED:-} ]]; then echo 'PERMISSION_DENIED: fixture' >&2; exit 1; fi
    if ((reads <= ${MOVED_READS:-0})); then echo pod-before-the-move; elif ((reads > ${UNNAMED_READS:-0})); then echo coverage-pod; fi ;;
  *'pod_name="pod-before-the-move"'*) echo 'BS moved' ;;
  *'pod_name="coverage-pod"'*)
    if ((reads <= ${PARTIAL_READS:-0})); then grep -v '^BS-DONE' "$HOME/report"
    elif ((reads <= ${HOLED_READS:-0})); then sed 2d "$HOME/report"
    else cat "$HOME/report"; fi ;;
  *) exit 93 ;;
esac
SH
printf '#!/bin/sh\n' >"$work/sleep"
chmod +x "$work/kubectl" "$work/gcloud" "$work/sleep"
shard() { bash "$here/run.sh" "$sha" "${1:-stub}" 1 1 >"$work/output" 2>&1; }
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
for count in 0 abc -1 1.5 18446744073709551616; do
  rc=0
  BS_DRY_RUN=1 bash "$here/all.sh" "$sha" "$count" "$work/invalid" >"$work/output" 2>&1 || rc=$?
  [[ $rc == 2 && ! -e $work/calls ]] || fail "started a shard for count $count"
done
rc=0
REFUSE_SHARDS=1 bash "$here/all.sh" "$sha" 1 "$work/shards" >"$work/output" 2>&1 || rc=$?
[[ $rc == 2 ]] || fail 'shard failure lost'
for label in real-1 stub-1; do
  grep -qx "$label exit 2" "$work/output" || fail "missing status for $label"
  calls=$work/shards/$label.out
  [[ $(grep -c '^manager call:' "$calls") == 1 ]] || fail "unexpected manager calls for $label"
  grep -q 'create --dry-run=server' "$calls" || fail "submitted refused $label"
done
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
metadata() {
  jq -n --arg sha "$sha" --arg stack "$1" '{sha:$sha,stack:$stack,shard:1,shards:1,suiteExit:0}' >"$work/res/meta.json"
}
frame() {
  echo "BS-RESULT-BEGIN $(wc -c <"$1") bytes"
  gzip -c "$1" | base64
  echo BS-RESULT-END
  echo BS-DONE
}
assemble() {
  python3 "$work/plants/assemble.py" "$work/res" "$work/out.json"
  frame "$work/out.json" >"$work/report"
}
reject_result() {
  local rc=0 stack=${2:-stub}
  rm -f "$work/deleted" "$work/result-$stack-1.json"
  shard "$stack" || rc=$?
  [[ $rc == 2 && -f $work/deleted && ! -e $work/result-$stack-1.json ]] || fail "accepted $1 or skipped cleanup"
}
metadata real
echo handler.go >"$work/res/gocover/c/server/both~row1.files"
echo other.go >"$work/res/gocover/c/server/both~unrelated.files"
echo '{"files":["unused.ts","view.ts"],"rows":[{"key":"row1","jsFiles":[1],"status":"passed"}],"chunks":{},"unmatched":[],"mismatched":[],"distFiles":[]}' >"$work/res/js-map.json"
assemble
jq -e '.files as $f | .rows | length == 1 and .[0].key == "row1" and (.[0].js | map($f[.])) == ["view.ts"] and (.[0].goRow | map($f[.])) == ["handler.go"]' "$work/out.json" >/dev/null
shard real || fail 'real coverage'
cmp "$work/out.json" "$work/result-real-1.json"
jq '.rows[0].jsFiles = []' "$work/res/js-map.json" >"$work/without-js"
mv "$work/res/js-map.json" "$work/with-js"
mv "$work/without-js" "$work/res/js-map.json"
assemble
shard real || fail 'Go-only real coverage'
cmp "$work/out.json" "$work/result-real-1.json"
for package in github.com/cybermonklabs/legion/dispatch/cmd/dispatch github.com/cybermonklabs/legion/packages/envoy/cmd/dispatch \
  github.com/sjawhar/envoy/cmd/dispatch; do
  echo "$package/zz_browserselect_cover.go" >"$work/res/gocover/c/server/both~row1.files"
  assemble
  reject_result "collector-only coverage of $package" real
done
mv "$work/with-js" "$work/res/js-map.json"
metadata stub
rm "$work/res/gocover/c/server/both~row1.files"
assemble
jq -e '.files as $f | .rows[0].goRow == [] and (.rows[0].js | map($f[.])) == ["view.ts"]' "$work/out.json" >/dev/null
for invalid in '.meta.suiteExit=1' 'del(.meta.suiteExit)' '.meta.sha=("b"*40)' '.meta.stack="real"' \
  '.meta.shard=2' '.meta.shards=2' '.rows=[]' '.rows[0].status="skipped"' '.rows[0].js=[]' \
  '.rows[0].js=[-1]' '.rows[0].js=[0.5]' '.rows[0].js=[99]' '.rows[0].goRow=[99]' \
  '.files[.rows[0].js[0]] = ""' '.rows[0] |= (.js=[] | .goRow=[0])' '.,.'; do
  jq "$invalid" "$work/out.json" >"$work/invalid.json"
  frame "$work/invalid.json" >"$work/report"
  reject_result "$invalid"
done
{ frame "$work/out.json"; frame "$work/out.json"; } >"$work/report"
reject_result 'duplicate log frames'
frame "$work/out.json" | awk 'NR == 1 {$0 = "BS-RESULT-BEGIN unknown bytes"} {print}' >"$work/report"
reject_result 'malformed frame header'
{ echo BS-SETUP-FAILED; frame "$work/out.json"; } >"$work/report"
reject_result 'setup failure'
{ echo BS-RESULT-BEGIN; gzip -c "$work/out.json" | base64; echo BS-DONE; } >"$work/report"
reject_result 'missing end marker'
frame "$work/out.json" | awk '$0 != "BS-DONE"' >"$work/report"
reject_result 'missing final marker'
frame "$work/out.json" >"$work/report"
rm -f "$work/deleted"
: >"$work/calls"
BS_WORKER_CONTEXTS='{"other":"elsewhere"}' shard && fail 'accepted unmapped worker'
grep -q 'assigned worker worker has no context in BS_WORKER_CONTEXTS' "$work/output" || fail 'unmapped worker without its reason'
! grep -q 'get job coverage' "$work/calls" || fail 'waited for a Job whose log it cannot read'
[[ -f $work/deleted && ! -f $work/result-stub-1.json ]] || fail 'unmapped worker was not cleaned up'
rm -f "$work/deleted"
mkdir "$work/result-stub-1.json"
rc=0
shard || rc=$?
[[ $rc == 2 && -f $work/deleted ]] || fail 'accepted directory as result file or skipped cleanup'
rmdir "$work/result-stub-1.json" || fail 'wrote inside result directory'
unmapped_from_cloud() {
  rm -f "$work/deleted" "$work/cloud" "$work/looks"
  : >"$work/calls"
  env BS_LOG_PROJECT=example-logs BS_WORKER_CONTEXTS='{"other":"elsewhere"}' "$@" bash "$here/run.sh" "$sha" stub 1 1 >"$work/output" 2>&1
}
for late in UNNAMED_READS=0 UNNAMED_READS=2 PARTIAL_READS=3 HOLED_READS=3 MOVED_READS=1 BS_WORKER_CONTEXTS={} READ_EACH=30 UNREAD_STATES=1; do
  unmapped_from_cloud "$late" || fail "unmapped worker with its log in Cloud Logging, $late"
  cmp "$work/out.json" "$work/result-stub-1.json"
  [[ -f $work/deleted ]] || fail 'unmapped worker was not cleaned up'
  ! grep -v '^--context manager ' "$work/calls" || fail 'read a worker without its context'
  rm -f "$work/result-stub-1.json"
done
grep -q 'try 1 of 40.*TLS handshake timeout' "$work/output" || fail 'a failed read of the Job hid its error'
for unknown in UNNAMED_READS=99 PARTIAL_READS=99 JOB_END=Failed UNREAD_STATES=99 JOB_GONE=1 HOLED_READS=99 DENIED=1; do
  rc=0
  unmapped_from_cloud "$unknown" || rc=$?
  [[ $rc == 2 && -f $work/deleted && ! -e $work/result-stub-1.json ]] || fail "accepted an unmapped worker with $unknown or skipped cleanup"
done
grep -q 'PERMISSION_DENIED' "$work/output" || fail 'a refused look for the pod hid its error'
for end in Failed Complete; do
  rm -f "$work/deleted" "$work/cloud" "$work/looks" "$work/result-stub-1.json"
  rc=0
  BS_LOG_PROJECT=example-logs POD_GONE=1 UNNAMED_READS=1 JOB_END=$end shard || rc=$?
  case $end in
    Failed) [[ $rc == 2 && ! -e $work/result-stub-1.json ]] || fail 'accepted a failed Job on a mapped worker whose pod is gone' ;;
    Complete) { [[ $rc == 0 ]] && cmp "$work/out.json" "$work/result-stub-1.json"; } || fail 'lost the result of a pod that is gone' ;;
  esac
  [[ -f $work/deleted ]] || fail 'skipped cleanup of a Job whose pod is gone'
done
rm -f "$work/cloud"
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
