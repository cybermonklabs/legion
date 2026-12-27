#!/usr/bin/env bash



set -uo pipefail

job="" jobs="" rounds="" pairs="" out=/work/out
while (($# > 1)); do
  case $1 in
    --job) job=$2 ;;
    --jobs) jobs=$2 ;;
    --rounds) rounds=$2 ;;
    --pairs) pairs=$2 ;;
    --out) out=$2 ;;
    *) break ;;
  esac
  shift 2
done
if (($# > 0)) || [[ -z $job || -z $jobs || -z $rounds ]]; then
  printf '%s\n' 'Usage: DISPATCH_E2E_THREAD_BASE=<commit> inbox-thread-parity-job.sh' \
    '  --job <j> --jobs <n> --rounds <r> [--pairs <p>] [--out <dir>]' >&2
  exit 64
fi
base=${DISPATCH_E2E_THREAD_BASE:-}
[[ $base =~ ^[0-9a-f]{40}$ ]] || {
  echo "inbox-thread-parity-job: DISPATCH_E2E_THREAD_BASE names build B's 40-hex commit, the base the run's refs name; it is '$base'" >&2
  exit 64
}

cd "$(git rev-parse --show-toplevel)" || exit 3
judge=e2e/acceptance/inbox-thread-parity-judge.ts
config=packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.json
ref=$(git rev-parse HEAD) || exit 3
export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--max-old-space-size=6144"
work=${TMPDIR:-/work/tmp}/thread-parity
mkdir -p "$work" || exit 3

started=$SECONDS
bun install --frozen-lockfile --ignore-scripts || exit 3
if [[ $(git rev-parse --is-shallow-repository) == true ]]; then
  git fetch --unshallow --filter=blob:none --no-tags origin || exit 3
fi
git fetch --filter=blob:none --no-tags origin tag legion-envoy-v30.11.0 || exit 3
if ! bash packages/dispatch/e2e/acceptance/browser-stack.sh "$work/browser-stack.env" \
  >"$work/browser-stack.log" 2>&1; then
  tail -c 3000 "$work/browser-stack.log"
  exit 3
fi
# shellcheck disable=SC1091 # the file browser-stack.sh just wrote, under the Job's own work directory
. "$work/browser-stack.env"
packages/envoy/scripts/build-dispatch-build.sh --commit "$base" --out "$work/base-dispatch" || exit 3
read -r delayed positive_event one_in seed < <(bun -e '
  const config = await Bun.file(process.argv[1]).json();
  const positive = config.positiveControl;
  console.log(config.delayControl.event, positive.event, Math.round(1 / positive.rate), positive.seed);' "$config") ||
  exit 3
cd packages/dispatch || exit 3
bun run build:contracts || exit 3
delay_env=(DISPATCH_E2E_DELAYED_EVENT="$delayed")
positive_env=(DISPATCH_E2E_DELAYED_EVENT="$positive_event" DISPATCH_E2E_DELAY_ONE_IN="$one_in"
  DISPATCH_E2E_DELAY_SEED="$seed")
for build in candidate delay positive; do
  case $build in
    candidate) settings=() ;;
    delay) settings=("${delay_env[@]}") ;;
    positive) settings=("${positive_env[@]}") ;;
  esac
  env DISPATCH_BUILD="$ref" "${settings[@]}" bun run build:web && cp -a web/dist "$work/dist-$build" ||
    exit 3
done

digest() {
  (cd "$1" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum) | sha256sum | cut -d' ' -f1
}
markers=$(bun "$judge" --markers) || exit 3
found() {
  local marker
  for marker in $markers; do
    grep -rqF -- "$marker" "$1" && printf '%s\n' "$marker"
  done | jq -R . | jq -cs .
}
sources=$(for path in web/src/lib/e2e-delay.ts web/src/lib/seeded-delay.ts web/vite.config.ts; do
  jq -n --arg path "packages/dispatch/$path" --arg blob "$(git rev-parse "HEAD:packages/dispatch/$path")" \
    '{($path): $blob}'
done | jq -cs add) || exit 3
env_json() { printf '%s\n' "$@" | jq -R 'split("=") | {(.[0]): (.[1:] | join("="))}' | jq -cs add; }
jq -n --argjson job "$job" --arg ref "$ref" \
  --arg candidate "$(digest "$work/dist-candidate")" --arg delay "$(digest "$work/dist-delay")" \
  --arg positive "$(digest "$work/dist-positive")" --arg base "$(digest "$work/base-dispatch/web")" \
  --arg server "$(sha256sum "$work/base-dispatch/envoy-dispatch" | cut -d' ' -f1)" \
  --argjson sources "$sources" --argjson delay_env "$(env_json "${delay_env[@]}")" \
  --argjson positive_env "$(env_json "${positive_env[@]}")" \
  --argjson found_candidate "$(found "$work/dist-candidate")" \
  --argjson found_delay "$(found "$work/dist-delay")" \
  --argjson found_positive "$(found "$work/dist-positive")" \
  '{job: $job, ref: $ref,
    web: {candidate: $candidate, "delay-control": $delay, "positive-control": $positive, base: $base},
    baseServer: $server,
    hooks: {
      "delay-control": {commit: $ref, sources: $sources, env: $delay_env},
      "positive-control": {commit: $ref, sources: $sources, env: $positive_env}
    },
    markers: {candidate: $found_candidate, "delay-control": $found_delay,
      "positive-control": $found_positive}}' >"$work/builds.json" || exit 3
cat "$work/builds.json"
if [[ -n ${RT_STORE:-} ]]; then
  "$RT_STORE" put "$work/builds.json" "job-$job/builds.json" || exit 3
fi
[[ $(jq -r '.markers.candidate | length' "$work/builds.json") == 0 ]] || {
  echo "the candidate's bundle holds the hook's markers $(jq -c .markers.candidate "$work/builds.json")" >&2
  exit 3
}

plan=$(bun "$judge" --plan --job "$job" --jobs "$jobs" --rounds "$rounds" ${pairs:+--pairs "$pairs"}) ||
  exit 3
echo "BUILDS done in $((SECONDS - started)) s"
export DISPATCH_E2E_RUM_FIXTURE=1 \
  DISPATCH_E2E_BINARY_B="$work/base-dispatch/envoy-dispatch" \
  DISPATCH_E2E_WEB_DIST_B="$work/base-dispatch/web"
rc=0
while read -r arm pairing first round runs rows offset; do
  name="$arm-$pairing-$first-r$round"
  dir="$out/job-$job/$name"
  case $arm in
    candidate) dist="$work/dist-candidate" ;;
    delay-control) dist="$work/dist-delay" ;;
    positive-control) dist="$work/dist-positive" ;;
  esac
  grep=equal-delivery
  [[ $rows == all ]] || grep=frozen.oracle
  rm -rf web/dist && cp -a "$dist" web/dist || exit 3
  mark="$out/job-$job/started-$name"
  mkdir -p "$mark" &&
    bun "$judge" --started "$mark" --job "$job" --block "$arm $pairing $first $round $runs $rows $offset" ||
    exit 3
  if [[ -n ${RT_STORE:-} ]]; then
    "$RT_STORE" put "$mark/started.json" "job-$job/$name/started.json" || exit 3
  fi
  echo "BLOCK $name: $runs runs"
  block_started=$SECONDS
  env DISPATCH_E2E_THREAD_PAIRING="$pairing" DISPATCH_E2E_THREAD_FIRST="$first" \
    DISPATCH_E2E_PAIR_OFFSET="$offset" \
    bun run e2e:multiprocess:run -- inbox-thread-old-client.multiprocess --project=chromium \
    --workers=1 --retries=0 --grep "$grep" --repeat-each "$runs" --output "$dir"
  status=$?
  mkdir -p "$dir"
  bun "$judge" --pairs-of "$dir" --job "$job" \
    --block "$arm $pairing $first $round $runs $rows $offset" --exit "$status" || rc=1
  if [[ -n ${RT_STORE:-} ]]; then
    "$RT_STORE" put "$dir/pairs.json" "job-$job/$name/pairs.json" || rc=1
  fi
  echo "BLOCK $name exit $status in $((SECONDS - block_started)) s"
  ((status == 0)) || rc=1
done <<<"$plan"
if [[ -n ${TIMING_PLACEMENT_STATE:-} ]]; then
  bash e2e/acceptance/timing-placement.sh end "$work/builds.json" && cp "$work/builds.json" "$out/builds.json" ||
    rc=1
  if [[ -n ${RT_STORE:-} ]]; then
    "$RT_STORE" put "$work/builds.json" "job-$job/builds.json" || rc=1
  fi
fi
exit $rc
