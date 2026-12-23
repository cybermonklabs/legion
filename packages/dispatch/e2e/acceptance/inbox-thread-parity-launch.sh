#!/usr/bin/env bash








set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
dispatch=$(cd "$here/../.." && pwd)
judge=e2e/acceptance/inbox-thread-parity-judge.ts
usage() {
  printf '%s\n' \
    'Usage: inbox-thread-parity-launch.sh --chosen --ref <commit> --expect-sha256 <digest> --out <new file>' \
    '       inbox-thread-parity-launch.sh --ref <commit> --expect-sha256 <digest>' \
    '  --jobs <n> --rounds <r> --out <new dir> [--pairs <p>] [--deadline <seconds>]' \
    '       inbox-thread-parity-launch.sh --gather <dir>' >&2
  exit 64
}
refuse() {
  echo "inbox-thread-parity-launch: $*" >&2
  exit 64
}

verdict_sources=(
  "packages/dispatch/$judge"
  packages/dispatch/e2e/acceptance/inbox-thread-parity-compare.ts
  packages/dispatch/e2e/acceptance/inbox-thread-parity-stage-rules.ts
  packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.json
  packages/dispatch/e2e/inbox-thread-pair-observations.ts
  packages/dispatch/e2e/inbox-open-press-record.ts
  packages/dispatch/web/src/lib/inbox-open-end.ts
  packages/dispatch/web/src/lib/timestamps.ts
  packages/dispatch/web/src/lib/timing-contract.ts
  packages/dispatch/web/src/lib/seeded-delay.ts
  packages/dispatch/e2e/acceptance/timing-job-launch.sh
  packages/dispatch/e2e/acceptance/timing-placement.sh
  packages/dispatch/e2e/acceptance/timing-label
  packages/dispatch/e2e/acceptance/timing-instance-type
  packages/dispatch/e2e/acceptance/timing-calibration.mjs
)
same_sources() {
  git -C "$dispatch/../.." diff --quiet "$1" -- "${verdict_sources[@]}" || {
    echo "inbox-thread-parity-launch: this checkout's verdict sources are not $1's: ${verdict_sources[*]}" >&2
    exit 64
  }
}

gather() {
  local dir=$1 id bucket
  id=$(jq -er .id "$dir/launch.json") || exit 2
  bucket=$(jq -er .bucket "$dir/job-1/launch.json") || exit 2
  same_sources "$(jq -er .ref "$dir/launch.json")"
  mkdir -p "$dir/blocks"
  gcloud storage cp -r "gs://$bucket/out/legion/scored/$id/*" "$dir/blocks/" || exit 2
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
    --label) echo "inbox-thread-parity-launch: every Job carries the committed label value of timing-label; --label is not taken" >&2; exit 64 ;;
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
$chosen_only ||
  [[ -n $jobs && -n $rounds && -n ${LEGION_REMOTE_TEST:-} && -n ${TIMING_KUBECONFIG:-} ]] ||
  usage
if ! $chosen_only; then
  [[ ${DISPATCH_E2E_THREAD_BASE:-} =~ ^[0-9a-f]{40}$ ]] ||
    refuse "DISPATCH_E2E_THREAD_BASE names build B's 40-hex commit, the base the run's refs name; it is '${DISPATCH_E2E_THREAD_BASE:-}'"
  [[ -n ${TIMING_NAMESPACE:-} ]] || refuse "TIMING_NAMESPACE names the namespace the Jobs run in"
  [[ -n ${TIMING_CLASS:-} ]] || refuse "TIMING_CLASS names the compute class the Jobs run on"
  [[ -n $pairs || -n ${TIMING_CLUSTER:-} ]] ||
    refuse "TIMING_CLUSTER names the cluster a decisive launch's timed Jobs run on"
fi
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

(cd "$dispatch" && bun "$judge" --plan --job 1 --jobs "$jobs" --rounds "$rounds" \
  ${pairs:+--pairs "$pairs"} >/dev/null) || exit 64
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

if [[ -n "$pairs" ]]; then
  sizes=(--cpu-request 2 --mem-request 7680Mi --work-disk 14Gi)
  timing=(--untimed)
else
  sizes=(--cpu-request 6 --mem-request 12Gi --work-disk 16Gi)
  timing=(--held "cpu, memory, ephemeral-storage: the thread comparison's decisive run keeps the shape (6 CPU, 12Gi, 16Gi work disk) its controls and earlier runs were measured in; frame timings moved with node load, so a smaller request that admits neighbours would change what it measures")
fi
dirs=()
for ((j = 1; j <= jobs; j++)); do
  dirs+=("$out/job-$j")
  bash "$here/timing-job-launch.sh" launch --ref "$ref" --side candidate "${timing[@]}" \
    --record builds.json --out "$out/job-$j" -- --browser --cpus 6 --mem 12Gi "${sizes[@]}" \
    --deadline "$deadline" --store-key "$id" --artifacts /work/out \
    --title "thread parity $id job $j of $jobs" \
    --sh "DISPATCH_E2E_THREAD_BASE=$DISPATCH_E2E_THREAD_BASE packages/dispatch/e2e/acceptance/inbox-thread-parity-job.sh --job $j --jobs $jobs --rounds $rounds${pairs:+ --pairs $pairs}" ||
    exit
done
echo "inbox-thread-parity-launch: launch $id, store gs://$(jq -r .bucket "$out/job-1/launch.json")/out/legion/scored/$id/"
bash "$here/timing-job-launch.sh" wait "${dirs[@]}"
gather "$out"
