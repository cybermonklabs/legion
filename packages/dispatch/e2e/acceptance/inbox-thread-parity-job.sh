#!/usr/bin/env bash
# One Job of the thread comparison's launch (inbox-open-press.md, "The two-build rule"), run by
# inbox-thread-parity-launch.sh at the repository root of a build Job's checkout:
#
#   DISPATCH_E2E_THREAD_BASE=<40-hex commit> \
#     packages/dispatch/e2e/acceptance/inbox-thread-parity-job.sh --job <j> --jobs <n> \
#     --rounds <r> [--pairs <p>] [--out <dir>]
#
# DISPATCH_E2E_THREAD_BASE names build B's commit, the frozen base the run's refs name.
# It builds that base, and this checkout's web app three times, each stamped with the
# checkout's commit as a production build is: as it is (the candidate), with the full-frame delay
# control's hook turned on, and with the seeded positive control's hook turned on
# (web/vite.config.ts, web/src/lib/e2e-delay.ts). It records each bundle's digest, each hook's
# commit, sources and settings, and the hook's marker strings each bundle holds in builds.json,
# stores it as job-<j>/builds.json in the launch's store (`rt-store`, legion-remote-test.sh
# --store-key), and stops if the candidate's bundle holds a marker. <p> overrides every
# pairing's pair count for a smoke launch. It then runs the blocks
# `inbox-thread-parity-judge.ts --plan` gives Job <j>, each with A's web dist set to its arm's
# build. Before each block it stores the block's started.json, and after it the block's
# pairs.json, both under job-<j>/<block>/. After the last block, in a Job that
# timing-job-launch.sh launched, it writes the Job's placement (timing-placement.sh) into
# builds.json, stores builds.json again and copies it to <dir>/builds.json, the record that the
# launch names (--record builds.json).
# It exits 64, before it builds anything, when an argument or DISPATCH_E2E_THREAD_BASE is missing
# or malformed; 3 when a build, its record or a block's started.json fails, at once, so the
# blocks it did not start are the judge's to name; and 1, after every block, when a block's rows
# or its pairs.json store failed or the placement was not written, stored and copied.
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
  sed -n '5,7p' "$0" >&2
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
# The frozen base's and this tree's web bundles are built here, and have run out of node's
# default heap in a build Job; a larger heap changes no output.
export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--max-old-space-size=6144"
# A build Job's /work is root's, and the command writes only in the test user's directories
# (legion-remote-test.md, "Root and the test user"): its temporary directory holds the builds.
work=${TMPDIR:-/work/tmp}/thread-parity
mkdir -p "$work" || exit 3

started=$SECONDS
bun install --frozen-lockfile --ignore-scripts || exit 3
if [[ $(git rev-parse --is-shallow-repository) == true ]]; then
  git fetch --unshallow --filter=blob:none --no-tags origin || exit 3
fi
git fetch --filter=blob:none --no-tags origin tag legion-envoy-v30.11.0 || exit 3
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

# A bundle's digest: the sha256 of its files' `sha256sum` lines, sorted by path.
digest() {
  (cd "$1" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum) | sha256sum | cut -d' ' -f1
}
markers=$(bun "$judge" --markers) || exit 3
# The hook's marker strings a bundle holds, as a JSON list.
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
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_RUM_FIXTURE=1 \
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
  # The rows' titles hold no space or `|`, which `bun run` would hand on to its shell unquoted:
  # `equal-delivery` names the selected-conversation row and every reply-pair row of the file.
  grep=equal-delivery
  [[ $rows == all ]] || grep=frozen.oracle
  rm -rf web/dist && cp -a "$dist" web/dist || exit 3
  # The block's start is on record before it runs, so a block whose pairs.json is lost below is
  # told apart from one that never ran. Playwright empties the block's own output directory when
  # the run starts, so the marker is written beside it.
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
