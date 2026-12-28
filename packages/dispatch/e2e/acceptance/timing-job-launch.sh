#!/usr/bin/env bash












set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
self=$here/timing-job-launch.sh
repo=$(cd "$here/../../../.." && pwd)
label_key=theorem.dev/timing-set
label=$(<"$here/timing-label") || exit 2
instance_key=node.kubernetes.io/instance-type
instance_type=$(<"$here/timing-instance-type") || exit 2
wrapper=packages/dispatch/e2e/acceptance/timing-placement.sh
poll=${TIMING_POLL_SECONDS:-60}

usage() {
  printf '%s\n' \
    'Usage: timing-job-launch.sh launch|render --ref <commit> --side candidate|base' \
    '  (--held <reason> | --untimed) --record <path> --out <new dir> -- <runner arguments> --sh <command>' \
    '       timing-job-launch.sh status <dir>' \
    '       timing-job-launch.sh wait <dir>...' \
    '       timing-job-launch.sh follow <dir>' >&2
  exit 64
}
refuse() {
  echo "timing-job-launch: $*" >&2
  exit 64
}
need_kubeconfig() {
  [[ -n ${TIMING_KUBECONFIG:-} ]] ||
    refuse "TIMING_KUBECONFIG names the kubeconfig of the manager the Jobs are created on"
}

render() {
  local ref="" side="" held="" out="" record="" timed=1
  while (($#)) && [[ $1 != -- ]]; do
    if [[ $1 == --untimed ]]; then
      timed=0
      shift
      continue
    fi
    (($# >= 2)) || usage
    case $1 in
      --ref) ref=$2 ;;
      --side) side=$2 ;;
      --label) refuse "every Job of the issue carries the label value of $here/timing-label, $label; --label is not taken" ;;
      --held) held=$2 ;;
      --record) record=$2 ;;
      --out) out=$2 ;;
      *) usage ;;
    esac
    shift 2
  done
  [[ ${1:-} == -- && -n $out ]] || usage
  shift
  [[ $ref =~ ^[0-9a-f]{40}$ ]] || refuse "--ref takes a full 40-hex commit, not '$ref'"
  [[ $side == candidate || $side == base ]] || refuse "--side is candidate or base, not '$side'"
  local label_rule='^[a-z0-9]([-a-z0-9_.]{0,61}[a-z0-9])?$'
  [[ $label =~ $label_rule ]] ||
    refuse "$here/timing-label holds no label value of lower-case letters, digits, '-', '_' and '.'"
  [[ $instance_type =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] ||
    refuse "$here/timing-instance-type holds no machine type of lower-case letters, digits and '-'"
  local pinned=""
  ((timed)) && pinned=$instance_type
  if ((timed)); then
    [[ -n $held ]] || refuse "--held takes the reason the Job keeps its requests"
    [[ -n ${TIMING_CLUSTER:-} ]] ||
      refuse "TIMING_CLUSTER names the cluster a timed Job runs on, one whose build class takes the node selector on the machine type"
  else
    [[ -z $held ]] || refuse "an --untimed Job keeps no requests, so it takes no --held"
  fi
  local record_rule='^[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*$'
  [[ $record =~ $record_rule ]] ||
    refuse "--record names the Job's record by its path inside the --artifacts directory, not '$record'"
  [[ ! -e $out ]] || refuse "$out exists; it writes a new one"
  local args=("$@")
  local n=${#args[@]}
  ((n >= 2)) && [[ ${args[n - 2]} == --sh ]] || refuse "the runner's arguments end with --sh <command>"
  local command=${args[n - 1]} arg
  local runner=("${args[@]:0:n-2}")
  for arg in "${runner[@]}"; do
    case $arg in
      --ref | --out | --dry-run | --pr-base | --namespace | --namespace=* | --class | --class=*)
        refuse "the runner's arguments name ${arg%%=*}, which the launch path sets or refuses" ;;
    esac
  done
  [[ -n ${TIMING_NAMESPACE:-} ]] || refuse "TIMING_NAMESPACE names the namespace every Job runs in"
  [[ -n ${TIMING_CLASS:-} ]] || refuse "TIMING_CLASS names the compute class every Job runs on"
  [[ -n ${LEGION_REMOTE_TEST:-} ]] || refuse "LEGION_REMOTE_TEST names legion-remote-test.sh"
  git -C "$repo" cat-file -e "$ref:$wrapper" 2>/dev/null ||
    refuse "$ref holds no $wrapper, which every timing Job runs its command through"

  mkdir -p "$out" || exit 2
  out=$(cd "$out" && pwd)
  "$LEGION_REMOTE_TEST" --ref "$ref" --namespace "$TIMING_NAMESPACE" --class "$TIMING_CLASS" \
    "${runner[@]}" --dry-run --out "$out/runner.log" \
    --sh "bash \"\$RT_ROOT/$wrapper\" run $(printf '%q' "$command")" >"$out/dry-run.log" 2>&1 || {
    echo "timing-job-launch: the dry run failed; $out/dry-run.log says why" >&2
    exit 70
  }
  local job=$out/runner.job.json run namespace bucket artifacts
  run=$(jq -er '.metadata.labels["legion-remote-test/run"]' "$job") &&
    namespace=$(jq -er '.metadata.namespace' "$job") &&
    bucket=$(jq -er '.spec.template.spec.containers[] | select(.name == "test") | .env[]
      | select(.name == "RT_BUCKET") | .value' "$job") || {
    echo "timing-job-launch: $job names no run, namespace or bucket" >&2
    exit 70
  }
  artifacts=$(jq -r '[.spec.template.spec.containers[] | select(.name == "test") | .env[]
    | select(.name == "RT_ARTIFACTS") | .value] | first // ""' "$job")
  [[ -n $artifacts ]] ||
    refuse "the runner's arguments name no --artifacts directory, which stores the Job's records and placement"

  local literal prefix
  literal=$(printf ' %s=%q' TIMING_LABEL_KEY "$label_key" TIMING_SIDE "$side" TIMING_TIMED "$timed" \
    TIMING_INSTANCE_TYPE "$pinned" TIMING_RUN_ID "$run" TIMING_PLACEMENT_FILE "$artifacts/placement.json")
  literal=${literal//\$/\$\$}
  prefix="export NODE_NAME=\"\$(NODE_NAME)\" TIMING_CPU_REQUEST_MILLIS=\"\$(TIMING_CPU_REQUEST_MILLIS)\" TIMING_LABEL_VALUE=\"\$(TIMING_LABEL_VALUE)\"$literal; "
  jq --arg key "$label_key" --arg value "$label" --arg held "$held" --arg prefix "$prefix" \
    --arg timed "$timed" --arg typeKey "$instance_key" --arg type "$pinned" --arg cluster "${TIMING_CLUSTER:-}" '
    .spec.template.metadata.labels[$key] = $value
    | if $timed == "1" then
        .spec.template.metadata.annotations["size.theorem.dev/held"] = $held
        | .spec.template.spec.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution += [{
            labelSelector: {matchLabels: {($key): $value}},
            topologyKey: "kubernetes.io/hostname"
          }]
        | .spec.template.spec.nodeSelector[$typeKey] = $type
        | .spec.template.metadata.annotations["theorem.dev/cluster"] = $cluster
      else . end
    | .spec.template.spec.containers |= map(if .name != "test" then . else
        .env = [
          {name: "NODE_NAME", valueFrom: {fieldRef: {apiVersion: "v1", fieldPath: "spec.nodeName"}}},
          {name: "TIMING_CPU_REQUEST_MILLIS",
            valueFrom: {resourceFieldRef: {containerName: "test", resource: "requests.cpu", divisor: "1m"}}},
          {name: "TIMING_LABEL_VALUE",
            valueFrom: {fieldRef: {apiVersion: "v1", fieldPath: "metadata.labels[\u0027\($key)\u0027]"}}}
        ] + (.env | map(if .name == "RT_CMD" then .value = $prefix + .value else . end))
      end)' "$job" >"$out/launched.json" || exit 2
  jq -n --arg ref "$ref" --arg side "$side" --arg key "$label_key" --arg value "$label" \
    --arg timed "$timed" --arg held "$held" --arg run "$run" --arg namespace "$namespace" \
    --arg bucket "$bucket" --arg artifacts "$artifacts" --arg record "$record" --arg type "$pinned" \
    '{ref: $ref, side: $side, label: {key: $key, value: $value}, timed: ($timed == "1"),
      instanceType: (if $type == "" then null else $type end),
      held: $held, run: $run, namespace: $namespace, bucket: $bucket, artifacts: $artifacts,
      record: $record}' >"$out/launch.json" || exit 2
  launched=$out
}

read_launch() {
  [[ -f $1/launch.json ]] || refuse "$1 holds no launch.json"
  run=$(jq -r .run "$1/launch.json") && namespace=$(jq -r .namespace "$1/launch.json") &&
    bucket=$(jq -r .bucket "$1/launch.json") && artifacts=$(jq -r .artifacts "$1/launch.json") &&
    record=$(jq -r .record "$1/launch.json") && job=$(jq -r '.job // ""' "$1/launch.json") ||
    exit 2
}

manager() { env KUBECONFIG="$TIMING_KUBECONFIG" kubectl -n "$namespace" "$@"; }

launch() {
  need_kubeconfig
  render "$@"
  local dir=$launched name="" try err=$launched/.create.$$
  read_launch "$dir"
  for try in 1 2 3 4 5 6; do
    name=$(manager create -f "$dir/launched.json" -o jsonpath='{.metadata.name}' 2>"$err") &&
      [[ -n $name ]] && break
    name=$(manager get jobs -l "legion-remote-test/run=$run" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null)
    [[ -n $name ]] && break
    grep -qiE 'Conflict|the object has been modified|timeout|connection (refused|reset)|ServiceUnavailable|Too Many Requests|etcdserver|EOF' "$err" &&
      ((try < 6)) || {
      echo "timing-job-launch: the manager refused the Job in $dir/launched.json: $(tr '\n' ' ' <"$err")" >&2
      rm -f "$err"
      exit 70
    }
    echo "timing-job-launch: the create was refused ($(head -c 160 "$err")); trying again" >&2
    sleep $((try * 3))
  done
  rm -f "$err"
  jq --arg job "$name" --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" '.job = $job | .createdAt = $at' \
    "$dir/launch.json" >"$dir/launch.json.next" && mv "$dir/launch.json.next" "$dir/launch.json" || exit 2
  setsid nohup bash "$self" follow "$dir" >>"$dir/follower.log" 2>&1 </dev/null &
  echo "timing-job-launch: Job $namespace/$name, run $run, $(jq -r '"\(.side) at \(.ref)\(if .timed then "" else ", untimed" end)"' "$dir/launch.json"); follower log $dir/follower.log"
}

status_of() {
  status_read "$1"
  local code=$?
  rm -f "$1/.read.$$"
  return $code
}
fetch() {
  [[ -s $1/$3 ]] && return 0
  gcloud storage cp "$2/$3" "$1/$3.$$" >/dev/null 2>"$4" && mv "$1/$3.$$" "$1/$3" || {
    rm -f "$1/$3.$$"
    return 1
  }
}
status_read() {
  local dir=$1 got gone=false ended="" admitted=no seen=$1/manager.json err=$1/.read.$$
  read_launch "$dir"
  [[ -n $job ]] || refuse "$dir was rendered and never launched"
  if got=$(manager get job "$job" -o json 2>"$err"); then
    printf '%s\n' "$got" >"$seen.$$" && mv "$seen.$$" "$seen"
  elif grep -q NotFound "$err"; then
    gone=true
  else
    status_line="unknown job=$job run=$run: the manager did not answer: $(head -c 300 "$err")"
    return 75
  fi
  if [[ -s $seen ]]; then
    ended=$(jq -r '[.status.conditions[]? | select(.status == "True"
      and (.type == "Complete" or .type == "Failed")) | .type] | first // ""' "$seen")
    admitted=$(jq -r 'if (.status.startTime // "") != "" or (.status.active // 0) > 0
      then "yes" else "no" end' "$seen")
  fi
  local said=${ended:-$([[ $admitted == yes ]] && echo admitted || echo queued)}
  if $gone; then
    if [[ -s $seen ]]; then
      said="gone, last seen $said"
      [[ -s $dir/gone-at ]] || date -u +%Y-%m-%dT%H:%M:%SZ >"$dir/gone-at"
    else
      said="gone, never seen"
    fi
  fi
  if [[ -z $ended ]] && ! $gone; then
    status_line="job=$job run=$run manager=$said"
    if [[ $admitted == yes ]]; then
      status_line="running $status_line"
      return 4
    fi
    status_line="waiting $status_line"
    return 3
  fi

  local base="gs://$bucket/out/legion/$run" listing log=false stored=false exit_code="" missing=()
  if ! listing=$(gcloud storage ls "$base/" 2>"$err"); then
    grep -q 'matched no objects' "$err" || {
      status_line="unknown job=$job run=$run manager=$said: the store did not answer: $(head -c 300 "$err")"
      return 75
    }
    listing=""
  fi
  grep -qxF "$base/pod.log" <<<"$listing" && log=true
  grep -qxF "$base/artifacts.tar.gz" <<<"$listing" && stored=true
  if $log; then
    fetch "$dir" "$base" pod.log "$err" || {
      status_line="unknown job=$job run=$run manager=$said: the copy of $base/pod.log failed: $(head -c 300 "$err")"
      return 75
    }
    exit_code=$(grep -ao 'LEGION_REMOTE_TEST_EXIT=[0-9]*' "$dir/pod.log" | tail -n 1)
    exit_code=${exit_code#*=}
    [[ -n $exit_code ]] || missing+=("the exit line")
  else
    missing+=(pod.log)
  fi
  if $stored; then
    gcloud storage cat "$base/artifacts.tar.gz" 2>"$err" |
      { tar -xzOf - "${artifacts##*/}/$record" 2>/dev/null; cat >/dev/null; } |
      jq -e '.placement.endedAt | type == "string"' >/dev/null 2>&1
    local piped=("${PIPESTATUS[@]}")
    if ((piped[0] != 0)); then
      status_line="unknown job=$job run=$run manager=$said: the read of $base/artifacts.tar.gz failed: $(head -c 300 "$err")"
      return 75
    fi
    ((piped[2] == 0)) || missing+=("the placement in $record")
  else
    missing+=(artifacts.tar.gz)
  fi
  status_line="job=$job run=$run manager=$said${exit_code:+ exit=$exit_code}"
  if ((${#missing[@]} == 0)); then
    status_line="collected $status_line"
    return 0
  fi
  local lacks
  lacks=$(printf '%s, ' "${missing[@]}")
  status_line="$status_line lacks=${lacks%, }"
  if $log || $stored || [[ $admitted == yes ]]; then
    status_line="partial $status_line"
    return 1
  fi
  status_line="never-admitted $status_line"
  return 5
}

collect() {
  local dir=$1 line
  read_launch "$dir"
  manager delete job "$job" --ignore-not-found >/dev/null 2>&1
  if [[ -s $dir/pod.log ]]; then
    line=$(grep -aoE 'placement(-start)?: \{.*' "$dir/pod.log" | tail -n 1)
    if [[ -n $line ]]; then
      if jq -c --slurpfile seen <(cat "$dir/manager.json" 2>/dev/null) \
        --arg gone "$(cat "$dir/gone-at" 2>/dev/null)" '
        ($seen[0] // null) as $job
        | [$job.status.conditions[]? | select(.status == "True")] as $held
        | ([$held[] | select(.type == "Failed") | .lastTransitionTime] | first) as $failed
        | ([$held[] | select(.type == "Complete") | .lastTransitionTime] | first) as $complete
        | if .endedAt != null then .
          elif $failed != null then .endedAt = $failed | .endedFrom = "manager.Failed.lastTransitionTime"
          elif $job.status.completionTime != null then
            .endedAt = $job.status.completionTime | .endedFrom = "manager.completionTime"
          elif $complete != null then .endedAt = $complete | .endedFrom = "manager.Complete.lastTransitionTime"
          elif $job != null and $gone != "" then .endedAt = $gone | .endedFrom = "launcher.goneSeenAt"
          else . end
        | {placement: .}' <<<"${line#*: }" >"$dir/placement.json.$$" 2>/dev/null; then
        mv "$dir/placement.json.$$" "$dir/placement.json"
      else
        rm -f "$dir/placement.json.$$"
        echo "timing-job-launch: $dir/pod.log's last placement line holds no JSON" >&2
      fi
    fi
  fi
  printf '%s\n' "$2" >"$dir/outcome"
}

wait_for() {
  local dir code failed=0 pending
  local -A last=() ended=()
  for dir in "$@"; do
    read_launch "$dir"
    [[ -n $job ]] || refuse "$dir was rendered and never launched"
  done
  while :; do
    pending=false
    for dir in "$@"; do
      [[ -z ${ended[$dir]:-} ]] || continue
      status_of "$dir"
      code=$?
      [[ ${last[$dir]:-} == "$status_line" ]] || echo "timing-job-launch: $dir: $status_line"
      last[$dir]=$status_line
      case $code in
        0 | 1 | 5)
          collect "$dir" "$status_line"
          ended[$dir]=$code
          ((code == 0)) || failed=1
          ;;
        *) pending=true ;;
      esac
    done
    $pending || break
    sleep "$poll"
  done
  return $failed
}

case ${1:-} in
  render)
    shift
    render "$@"
    echo "timing-job-launch: the Job to create is $launched/launched.json"
    ;;
  launch)
    shift
    launch "$@"
    ;;
  status)
    (($# == 2)) || usage
    need_kubeconfig
    status_of "$2"
    code=$?
    echo "$status_line"
    exit $code
    ;;
  wait)
    (($# >= 2)) || usage
    need_kubeconfig
    shift
    wait_for "$@"
    ;;
  follow)
    (($# == 2)) || usage
    need_kubeconfig
    echo $$ >"$2/follower.pid"
    wait_for "$2"
    ;;
  *) usage ;;
esac
