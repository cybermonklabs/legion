#!/usr/bin/env bash
# One Job of the thread comparison's launch (inbox-open-press.md, "The two-build rule"), run by
# inbox-thread-parity-launch.sh at the repository root of a build Job's checkout:
#
#   packages/dispatch/e2e/acceptance/inbox-thread-parity-job.sh --job <j> --jobs <n> \
#     --rounds <r> [--pairs <p>] [--positive-revert <40-hex commit>] [--out <dir>]
#
# It builds the frozen base; the positive control in the fixed input file's form: this checkout
# with --positive-revert (the refresh fix, an ancestor of it) reverted as one commit on top
# (`unrepaired-head`), or this checkout's web app delaying the refresh's event by one frame in the
# pairs its seed picks (`seeded-refresh-delay`); and this checkout's web app as it is and with the
# fixed input file's delayed event handled one animation frame late (the full-frame delay
# control, web/vite.config.ts). <p> overrides every pairing's pair count for a smoke launch. It
# then runs the blocks `inbox-thread-parity-judge.ts --plan` gives Job <j>, each with A's web dist
# and server set to its arm's build, and after each block writes the block's pairs.json and
# stores it under job-<j>/<block>/ in the launch's store (`rt-store`, legion-remote-test.sh
# --store-key).
# It exits 3 when a build fails and 1 when a block's rows or its store failed, after every block.
set -uo pipefail

job="" jobs="" rounds="" pairs="" revert="" out=/work/out
while (($# > 1)); do
  case $1 in
    --job) job=$2 ;;
    --jobs) jobs=$2 ;;
    --rounds) rounds=$2 ;;
    --pairs) pairs=$2 ;;
    --positive-revert) revert=$2 ;;
    --out) out=$2 ;;
    *) break ;;
  esac
  shift 2
done
if (($# > 0)) || [[ -z $job || -z $jobs || -z $rounds ]] ||
  [[ -n $revert && ! $revert =~ ^[0-9a-f]{40}$ ]]; then
  sed -n '5,6p' "$0" >&2
  exit 64
fi

cd "$(git rev-parse --show-toplevel)" || exit 3
base=aa8dc2d493a6bf87db13eeed418ff02ef512e217
judge=e2e/acceptance/inbox-thread-parity-judge.ts
config=packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.json

started=$SECONDS
bun install --frozen-lockfile --ignore-scripts || exit 3
if [[ $(git rev-parse --is-shallow-repository) == true ]]; then
  git fetch --unshallow --filter=blob:none --no-tags origin || exit 3
fi
git fetch --filter=blob:none --no-tags origin tag legion-envoy-v30.11.0 || exit 3
packages/envoy/scripts/build-dispatch-build.sh --commit "$base" --out /work/base-dispatch || exit 3
read -r delayed form positive_event one_in seed < <(bun -e '
  const config = await Bun.file(process.argv[1]).json();
  const positive = config.positiveControl;
  console.log(config.delayControl.event, positive.form, positive.event ?? "-",
    positive.rate === undefined ? 1 : Math.round(1 / positive.rate), positive.seed ?? 0);' "$config") ||
  exit 3
positive_server=()
if [[ $form == unrepaired-head ]]; then
  [[ -n $revert ]] || {
    echo "the unrepaired-head positive control needs --positive-revert" >&2
    exit 64
  }
  # build-dispatch-build.sh builds an ancestor of HEAD, so it runs in a worktree whose HEAD is
  # the revert commit.
  git worktree add --detach /work/positive-src HEAD || exit 3
  git -C /work/positive-src -c user.name=thread-parity -c user.email=thread-parity@invalid \
    revert --no-edit "$revert" || exit 3
  (cd /work/positive-src && packages/envoy/scripts/build-dispatch-build.sh --commit HEAD \
    --out /work/positive-dispatch) || exit 3
  echo "POSITIVE CONTROL $(git -C /work/positive-src rev-parse HEAD): HEAD with $revert reverted"
  cp -a /work/positive-dispatch/web /work/dist-positive || exit 3
  positive_server=("DISPATCH_E2E_SERVER_BIN=/work/positive-dispatch/envoy-dispatch")
fi
cd packages/dispatch || exit 3
bun run build:contracts || exit 3
bun run build:web && cp -a web/dist /work/dist-candidate || exit 3
DISPATCH_E2E_DELAYED_EVENT=$delayed bun run build:web && cp -a web/dist /work/dist-delay || exit 3
if [[ $form == seeded-refresh-delay ]]; then
  DISPATCH_E2E_DELAYED_EVENT=$positive_event DISPATCH_E2E_DELAY_ONE_IN=$one_in \
    DISPATCH_E2E_DELAY_SEED=$seed bun run build:web && cp -a web/dist /work/dist-positive || exit 3
  echo "POSITIVE CONTROL: $positive_event one frame late in one pair of each $one_in, seed $seed"
fi

plan=$(bun "$judge" --plan --job "$job" --jobs "$jobs" --rounds "$rounds" ${pairs:+--pairs "$pairs"}) ||
  exit 3
echo "BUILDS done in $((SECONDS - started)) s"
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_RUM_FIXTURE=1 \
  DISPATCH_E2E_BINARY_B=/work/base-dispatch/envoy-dispatch \
  DISPATCH_E2E_WEB_DIST_B=/work/base-dispatch/web
rc=0
while read -r arm pairing first round runs rows offset; do
  name="$arm-$pairing-$first-r$round"
  dir="$out/job-$job/$name"
  server=()
  case $arm in
    candidate) dist=/work/dist-candidate ;;
    delay-control) dist=/work/dist-delay ;;
    positive-control)
      dist=/work/dist-positive
      server=("${positive_server[@]}")
      ;;
  esac
  # The rows' titles hold no space or `|`, which `bun run` would hand on to its shell unquoted:
  # `equal-delivery` names the selected-conversation row and every reply-pair row of the file.
  grep=equal-delivery
  [[ $rows == all ]] || grep=frozen.oracle
  rm -rf web/dist && cp -a "$dist" web/dist || exit 3
  echo "BLOCK $name: $runs runs"
  block_started=$SECONDS
  env DISPATCH_E2E_THREAD_PAIRING="$pairing" DISPATCH_E2E_THREAD_FIRST="$first" \
    DISPATCH_E2E_PAIR_OFFSET="$offset" "${server[@]}" \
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
exit $rc
