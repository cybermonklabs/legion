#!/usr/bin/env bash
# Launches the thread comparison's run (inbox-open-press.md, "The two-build rule") from a dev box
# or an issue pod, and judges it:
#
#   LEGION_REMOTE_TEST=<legion-remote-test.sh> \
#     packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.sh --ref <40-hex commit> \
#     [--positive-revert <40-hex commit>] --jobs <n> --rounds <r> --out <new dir> \
#     [--pairs <p>] [--deadline <seconds>]
#   packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.sh --gather <dir>
#
# The first form writes <dir>/launch.json, with the fixed input file as --ref holds it, then
# starts <n> Jobs together in namespace builds-linux, each running inbox-thread-parity-job.sh at
# --ref: every Job runs every arm, pairing and first page in each of its <r> rounds, so the
# launch's pairs are interleaved across Jobs and time. Each pairing's pair count is the fixed
# input file's; --pairs <p> gives every pairing <p> for a smoke run, which the judge reports as no
# pass. Every pairing's count, halved, must split into <n> Jobs of <r> rounds. The positive
# control takes the fixed input file's form: `unrepaired-head` is --ref with --positive-revert,
# the refresh fix and an ancestor of --ref, reverted as one commit on top, and
# `seeded-refresh-delay` is --ref's web app built to draw the refresh late in its seeded pairs.
# legion-remote-test.sh has no option for where a Job's pod may run, so each Job is the one its
# --dry-run writes, with the launch's label and a pod anti-affinity on that label added, created
# on the manager as legion-remote-test.md's two-PostgreSQL probe recipe creates its Job: no two
# Jobs of one launch share a node, so one node's load cannot shift one Job's pairs. The launcher
# then follows each Job on the manager until it ends, copies its pod's log to <dir>/job-<j>.log
# and deletes it.
# The second form gathers each block's pairs.json from the launch's store into <dir>/blocks and
# runs the judge, which writes <dir>/judge.json and <dir>/judge.md and exits 0 on pass, 1 on fail,
# 3 on no pass and 2 on malformed input; the first form does so once every Job has ended.
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
dispatch=$(cd "$here/../.." && pwd)
namespace=builds-linux
usage() {
  sed -n '5,9p' "$0" >&2
  exit 64
}

gather() {
  local dir=$1 id
  id=$(jq -er .id "$dir/launch.json") || exit 2
  mkdir -p "$dir/blocks"
  gcloud storage cp -r "gs://theorem-build-io/out/legion/scored/$id/*" "$dir/blocks/" || exit 2
  (cd "$dispatch" && bun e2e/acceptance/inbox-thread-parity-judge.ts "$dir")
}

if [[ ${1:-} == --gather ]]; then
  [[ $# -eq 2 && -f $2/launch.json ]] || usage
  gather "$(cd "$2" && pwd)"
  exit
fi

ref="" revert="" jobs="" rounds="" out="" pairs="" deadline=14400
while (($# > 1)); do
  case $1 in
    --ref) ref=$2 ;;
    --positive-revert) revert=$2 ;;
    --jobs) jobs=$2 ;;
    --rounds) rounds=$2 ;;
    --out) out=$2 ;;
    --pairs) pairs=$2 ;;
    --deadline) deadline=$2 ;;
    *) usage ;;
  esac
  shift 2
done
(($# == 0)) && [[ $ref =~ ^[0-9a-f]{40}$ && (-z $revert || $revert =~ ^[0-9a-f]{40}$) ]] &&
  [[ -n $jobs && -n $rounds && -n $out && -n ${LEGION_REMOTE_TEST:-} ]] || usage
[[ ! -e $out ]] || {
  echo "inbox-thread-parity-launch: $out exists; a launch writes a new directory" >&2
  exit 64
}

config_text=$(git -C "$dispatch" show "$ref:packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.json") || {
  echo "inbox-thread-parity-launch: $ref holds no fixed input file" >&2
  exit 64
}
form=$(jq -er .positiveControl.form <<<"$config_text") || exit 64
case $form in
  unrepaired-head)
    [[ -n $revert ]] || {
      echo "inbox-thread-parity-launch: the unrepaired-head positive control needs --positive-revert" >&2
      exit 64
    }
    positive="$ref with $revert reverted"
    ;;
  seeded-refresh-delay)
    [[ -z $revert ]] || {
      echo "inbox-thread-parity-launch: the seeded positive control reverts nothing" >&2
      exit 64
    }
    positive=$(jq -r '.positiveControl | "\(.event) one frame late in the pairs seed \(.seed) picks at rate \(.rate)"' <<<"$config_text")
    ;;
  *) exit 64 ;;
esac
# The fixed counts of each pairing, or <p> for every pairing of a smoke launch.
counts=$(jq -c --arg pairs "$pairs" \
  'if $pairs == "" then .pairs else .pairs | map_values($pairs | tonumber) end' <<<"$config_text") ||
  exit 64
# The plan of Job 1 refuses counts that do not split into the Jobs and rounds.
(cd "$dispatch" && bun e2e/acceptance/inbox-thread-parity-judge.ts --plan --job 1 --jobs "$jobs" \
  --rounds "$rounds" ${pairs:+--pairs "$pairs"} >/dev/null) || exit 64

id="thread-parity-$(date -u +%Y%m%dT%H%M%SZ)-${ref:0:12}"
mkdir -p "$out" || exit 64
out=$(cd "$out" && pwd)
jq -n --arg id "$id" --arg ref "$ref" --arg positive "$positive" --argjson jobs "$jobs" \
  --argjson rounds "$rounds" --argjson pairs "$counts" --arg config "$config_text" \
  '{schema: 1, id: $id, ref: $ref, positiveControl: $positive, jobs: $jobs, rounds: $rounds,
    pairs: $pairs, configText: ($config + "\n")}' >"$out/launch.json" || exit 2

kubeconfig="$out/multikueue-kubeconfig"
KUBECONFIG=$kubeconfig gcloud container clusters get-credentials theorem-multikueue \
  --region us-central1 --project theorem-agent-infra >/dev/null 2>&1 || exit 70
manager=(env KUBECONFIG="$kubeconfig" kubectl --context
  gke_theorem-agent-infra_us-central1_theorem-multikueue -n "$namespace")
names=() runs=()
for ((j = 1; j <= jobs; j++)); do
  "$LEGION_REMOTE_TEST" --ref "$ref" --namespace "$namespace" --browser \
    --class build-nosandbox-spot --cpus 6 --mem 12Gi --deadline "$deadline" \
    --store-key "$id" --artifacts /work/out --title "thread parity $id job $j of $jobs" \
    --dry-run --out "$out/job-$j.log" \
    --sh "packages/dispatch/e2e/acceptance/inbox-thread-parity-job.sh --job $j --jobs $jobs --rounds $rounds${pairs:+ --pairs $pairs}${revert:+ --positive-revert $revert}" \
    >"$out/job-$j.runner" 2>&1 || {
    echo "inbox-thread-parity-launch: Job $j's dry run failed; $out/job-$j.runner says why" >&2
    exit 70
  }
  jq --arg id "$id" '
    .spec.template.metadata.labels["thread-parity-launch"] = $id
    | .spec.template.spec.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution = [{
        labelSelector: {matchLabels: {"thread-parity-launch": $id}},
        topologyKey: "kubernetes.io/hostname"
      }]' "$out/job-$j.job.json" >"$out/job-$j.launched.json" || exit 2
  name=$("${manager[@]}" create -f "$out/job-$j.launched.json" -o jsonpath='{.metadata.name}') || {
    echo "inbox-thread-parity-launch: the manager refused Job $j" >&2
    exit 70
  }
  names+=("$name")
  runs+=("$(jq -r '.metadata.labels["legion-remote-test/run"]' "$out/job-$j.launched.json")")
  echo "inbox-thread-parity-launch: Job $j of $jobs is $namespace/$name, run ${runs[j - 1]}"
done
echo "inbox-thread-parity-launch: launch $id, store gs://theorem-build-io/out/legion/scored/$id/"

for ((j = 1; j <= jobs; j++)); do
  while :; do
    ended=$("${manager[@]}" get job "${names[j - 1]}" \
      -o jsonpath='{.status.conditions[?(@.status=="True")].type}' 2>&1)
    [[ $ended == *Complete* || $ended == *Failed* || $ended == *NotFound* ]] && break
    sleep 60
  done
  gcloud storage cp "gs://theorem-build-io/out/legion/${runs[j - 1]}/pod.log" "$out/job-$j.log" \
    >/dev/null 2>&1 || echo "inbox-thread-parity-launch: Job $j stored no pod log" >&2
  "${manager[@]}" delete job "${names[j - 1]}" --ignore-not-found >/dev/null 2>&1
  echo "inbox-thread-parity-launch: Job $j of $jobs ended ($ended), $(grep -a LEGION_REMOTE_TEST_EXIT "$out/job-$j.log" 2>/dev/null | tail -n 1)"
done
gather "$out"
