#!/usr/bin/env bash
# Launches the thread comparison's run (inbox-open-press.md, "The two-build rule") from a dev box
# or an issue pod, and judges it:
#
#   packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.sh --chosen --ref <40-hex commit> \
#     --expect-sha256 <64-hex> --out <new file>
#   LEGION_REMOTE_TEST=<legion-remote-test.sh> \
#     packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.sh --ref <40-hex commit> \
#     --expect-sha256 <64-hex> --jobs <n> --rounds <r> --out <new dir> [--pairs <p>] \
#     [--deadline <seconds>]
#   packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.sh --gather <dir>
#
# Every form refuses to run unless this checkout's sources that decide the verdict (the judge,
# the comparator and what it imports, the seeded-delay rule and the fixed input file) are the
# launch's ref's. The first two also refuse unless the fixed input file as --ref holds it has the
# sha256 --expect-sha256 names, so a launch runs the file that was posted before it.
# The first form writes, and prints, the positive control's seed and the indices of the pairs it
# chooses to delay, of the fixed input file's positive-control pair count.
# The second writes <dir>/launch.json, with the fixed input file, and <dir>/chosen.json, then
# starts <n> Jobs together in namespace builds-linux, each running inbox-thread-parity-job.sh at
# --ref: every Job runs every arm, pairing and first page in each of its <r> rounds, so the
# launch's pairs are interleaved across Jobs and time. Each pairing's pair count is the fixed
# input file's, and each count, halved, must split into <n> Jobs of <r> rounds; --pairs <p> gives
# every pairing <p> for a smoke run, which the judge reports as no pass.
# legion-remote-test.sh has no option for where a Job's pod may run, so each Job is the one its
# --dry-run writes, with the launch's label and a pod anti-affinity on that label added, created
# on the manager as legion-remote-test.md's two-PostgreSQL probe recipe creates its Job: no two
# Jobs of one launch share a node, so one node's load cannot shift one Job's pairs. The launcher
# then follows each Job on the manager until it ends, copies its pod's log to <dir>/job-<j>.log
# and deletes it.
# The third form gathers each Job's builds.json and each block's started.json and pairs.json from
# the launch's store into <dir>/blocks and runs the judge, which writes <dir>/judge.json and
# <dir>/judge.md and exits 0 on pass, 1 on fail, 3 on no pass and 2 on malformed input; the
# second form does so once every Job has ended. A block that started but stored no pairs.json is
# a no-pass finding of its own, apart from a block that never ran.
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
dispatch=$(cd "$here/../.." && pwd)
judge=e2e/acceptance/inbox-thread-parity-judge.ts
namespace=builds-linux
usage() {
  sed -n '5,11p' "$0" >&2
  exit 64
}

verdict_sources=(
  "packages/dispatch/$judge"
  packages/dispatch/e2e/acceptance/inbox-thread-parity-compare.ts
  packages/dispatch/e2e/acceptance/inbox-thread-parity-stages.ts
  packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.json
  packages/dispatch/e2e/inbox-thread-pair-observations.ts
  packages/dispatch/web/src/lib/seeded-delay.ts
)
same_sources() {
  git -C "$dispatch/../.." diff --quiet "$1" -- "${verdict_sources[@]}" || {
    echo "inbox-thread-parity-launch: this checkout's verdict sources are not $1's: ${verdict_sources[*]}" >&2
    exit 64
  }
}

gather() {
  local dir=$1 id
  id=$(jq -er .id "$dir/launch.json") || exit 2
  same_sources "$(jq -er .ref "$dir/launch.json")"
  mkdir -p "$dir/blocks"
  gcloud storage cp -r "gs://theorem-build-io/out/legion/scored/$id/*" "$dir/blocks/" || exit 2
  (cd "$dispatch" && bun "$judge" "$dir")
}

if [[ ${1:-} == --gather ]]; then
  [[ $# -eq 2 && -f $2/launch.json ]] || usage
  gather "$(cd "$2" && pwd)"
  exit
fi

chosen_only=false
if [[ ${1:-} == --chosen ]]; then
  chosen_only=true
  shift
fi
ref="" expect="" jobs="" rounds="" out="" pairs="" deadline=14400
while (($# > 1)); do
  case $1 in
    --ref) ref=$2 ;;
    --expect-sha256) expect=$2 ;;
    --jobs) jobs=$2 ;;
    --rounds) rounds=$2 ;;
    --out) out=$2 ;;
    --pairs) pairs=$2 ;;
    --deadline) deadline=$2 ;;
    *) usage ;;
  esac
  shift 2
done
(($# == 0)) && [[ $ref =~ ^[0-9a-f]{40}$ && $expect =~ ^[0-9a-f]{64}$ && -n $out ]] || usage
$chosen_only || [[ -n $jobs && -n $rounds && -n ${LEGION_REMOTE_TEST:-} ]] || usage
[[ ! -e $out ]] || {
  echo "inbox-thread-parity-launch: $out exists; it writes a new one" >&2
  exit 64
}

fixed=$(mktemp) || exit 2
trap 'rm -f "$fixed"' EXIT
git -C "$dispatch" show "$ref:packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.json" \
  >"$fixed" || {
  echo "inbox-thread-parity-launch: $ref holds no fixed input file" >&2
  exit 64
}
sha=$(sha256sum "$fixed" | cut -d' ' -f1)
[[ $sha == "$expect" ]] || {
  echo "inbox-thread-parity-launch: $ref's fixed input file has sha256 $sha, not the expected $expect" >&2
  exit 64
}
same_sources "$ref"

if $chosen_only; then
  (cd "$dispatch" && bun "$judge" --chosen --config "$fixed") >"$out" || exit 2
  cat "$out"
  exit
fi

# The plan of Job 1 refuses counts that do not split into the Jobs and rounds.
(cd "$dispatch" && bun "$judge" --plan --job 1 --jobs "$jobs" --rounds "$rounds" \
  ${pairs:+--pairs "$pairs"} >/dev/null) || exit 64
# The fixed counts of each pairing, or <p> for every pairing of a smoke launch.
counts=$(jq -c --arg pairs "$pairs" \
  'if $pairs == "" then .pairs else .pairs | map_values($pairs | tonumber) end' "$fixed") ||
  exit 64

id="thread-parity-$(date -u +%Y%m%dT%H%M%SZ)-${ref:0:12}"
mkdir -p "$out" || exit 64
out=$(cd "$out" && pwd)
jq -n --arg id "$id" --arg ref "$ref" --argjson jobs "$jobs" --argjson rounds "$rounds" \
  --argjson pairs "$counts" --rawfile config "$fixed" \
  '{schema: 1, id: $id, ref: $ref, jobs: $jobs, rounds: $rounds, pairs: $pairs,
    configText: $config}' >"$out/launch.json" || exit 2
(cd "$dispatch" && bun "$judge" --chosen --config "$fixed" ${pairs:+--pairs "$pairs"}) \
  >"$out/chosen.json" || exit 2
echo "inbox-thread-parity-launch: the positive control's seed and chosen pairs, $out/chosen.json:"
cat "$out/chosen.json"

kubeconfig="$out/multikueue-kubeconfig"
KUBECONFIG=$kubeconfig gcloud container clusters get-credentials theorem-multikueue \
  --region us-central1 --project theorem-agent-infra >/dev/null 2>&1 || exit 70
manager=(env KUBECONFIG="$kubeconfig" kubectl --context
  gke_theorem-agent-infra_us-central1_theorem-multikueue -n "$namespace")
# A smoke measures nothing of record, so it asks about twice what smokes have used. A decisive
# launch keeps the shape its controls were measured in and says why on its pods, because a smaller
# request admits neighbours whose load moves the frames it compares.
sizes=() held=""
if [[ -n "$pairs" ]]; then
  sizes=(--cpu-request 2 --mem-request 7.5Gi --work-disk 14Gi)
else
  # Named, not left to the runner's default, so a change of that default cannot change the shape
  # of a series' Jobs.
  sizes=(--cpu-request 6 --mem-request 12Gi --work-disk 16Gi)
  held="cpu, memory, ephemeral-storage: the thread comparison's decisive run keeps the shape (6 CPU, 12Gi, 16Gi work disk) its controls and earlier runs were measured in; frame timings moved with node load, so a smaller request that admits neighbours would change what it measures"
fi
names=() runs=()
for ((j = 1; j <= jobs; j++)); do
  "$LEGION_REMOTE_TEST" --ref "$ref" --namespace "$namespace" --browser \
    --class build-nosandbox-spot --cpus 6 --mem 12Gi "${sizes[@]}" --deadline "$deadline" \
    --store-key "$id" --artifacts /work/out --title "thread parity $id job $j of $jobs" \
    --dry-run --out "$out/job-$j.log" \
    --sh "packages/dispatch/e2e/acceptance/inbox-thread-parity-job.sh --job $j --jobs $jobs --rounds $rounds${pairs:+ --pairs $pairs}" \
    >"$out/job-$j.runner" 2>&1 || {
    echo "inbox-thread-parity-launch: Job $j's dry run failed; $out/job-$j.runner says why" >&2
    exit 70
  }
  jq --arg id "$id" --arg held "$held" '
    .spec.template.metadata.labels["thread-parity-launch"] = $id
    | .spec.template.spec.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution = [{
        labelSelector: {matchLabels: {"thread-parity-launch": $id}},
        topologyKey: "kubernetes.io/hostname"
      }]
    | if $held == "" then . else .spec.template.metadata.annotations["size.theorem.dev/held"] = $held end' \
    "$out/job-$j.job.json" >"$out/job-$j.launched.json" || exit 2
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
