#!/usr/bin/env bash
# Run in the project's remote browser Job. BASE_SHA defaults to the merge-base with origin/main;
# CANDIDATE_SHA defaults to this HEAD. SAMPLES=small is a 20/40 driver check, not release evidence.
# The Job may archive the private sample files with --artifacts and RT_ARTIFACTS.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd -- "$here/../../../.." && pwd -P)
cd -- "$root"

if [[ ${1:-} != --isolated ]]; then
  work=$(mktemp -d "${TMPDIR:-/tmp}/inbox-felt-speed.XXXXXXXX")
  printf 'felt-speed work=%s\n' "$work"
  driver_sha=$(git rev-parse HEAD)
  candidate=$(git rev-parse --verify "${CANDIDATE_SHA:-HEAD}^{commit}" 2>/dev/null || true)
  # A runner's shallow checkout does not contain the build helper's release floor or ancestry.
  if [[ $(git rev-parse --is-shallow-repository) == true ]]; then
    git fetch --unshallow --filter=blob:none --no-tags origin "$driver_sha" \
      "${CANDIDATE_SHA:-$driver_sha}" "${BASE_SHA:-refs/heads/main}" \
      '+refs/heads/main:refs/remotes/origin/main' \
      '+refs/tags/legion-envoy-v30.11.0:refs/tags/legion-envoy-v30.11.0'
  elif [[ -z $candidate ]]; then
    git fetch --filter=blob:none --no-tags origin "$CANDIDATE_SHA"
  fi
  candidate=$(git rev-parse --verify "${CANDIDATE_SHA:-HEAD}^{commit}")
  baseline=$(git rev-parse --verify "${BASE_SHA:-$(git merge-base origin/main "$candidate")}^{commit}")
  git merge-base --is-ancestor "$baseline" "$candidate"
  echo "felt-speed driver=$driver_sha baseline=$baseline candidate=$candidate"

  # The control is a scratch child of the baseline. Give the full-build helper a scratch HEAD
  # that descends from both arms without touching the measurement source or any published ref.
  index="$work/control.index"
  env GIT_INDEX_FILE="$index" git read-tree "$baseline"
  env GIT_INDEX_FILE="$index" git apply --cached "$here/control-first-paint-delay.patch"
  control_tree=$(env GIT_INDEX_FILE="$index" git write-tree)
  who=(-c user.name='Dispatch browser proof' -c user.email='dispatch-proof@example.com')
  control=$(git "${who[@]}" commit-tree "$control_tree" -p "$baseline" -m 'Control: delay Inbox paints by 150 ms')
  echo "felt-speed delay150=$control"
  git diff --stat "$baseline" "$control"
  envelope=$(git "${who[@]}" commit-tree "${driver_sha}^{tree}" -p "$candidate" -p "$control" -m 'Build inputs for Inbox browser proof')
  build_repo="$work/build-repo"
  git worktree add --detach --no-checkout "$build_repo" "$envelope"
  trap 'git worktree remove --force "$build_repo" || printf "felt-speed scratch worktree retained: %s\\n" "$build_repo" >&2' EXIT
  mkdir -p "$build_repo/packages/envoy/scripts"
  build="$build_repo/packages/envoy/scripts/build-dispatch-build.sh"
  cp -- "$root/packages/envoy/scripts/build-dispatch-build.sh" "$build"
  # Fetch/install/build before isolation; the timing run itself has only its own network.
  bash "$root/packages/dispatch/e2e/own-network.sh" true
  bun install --frozen-lockfile
  env -C "$root/packages/dispatch" bun run build:contracts
  bun test "$here/bootstrap.test.ts"
  bash "$build" --commit "$baseline" --out "$work/baseline"
  bash "$build" --commit "$baseline" --out "$work/aa"
  bash "$build" --commit "$control" --out "$work/delay150"
  bash "$build" --commit "$candidate" --out "$work/candidate"
  # Run the seed at the driver revision, which pins the corpus for all four build revisions.
  env -C "$root/packages/envoy" go build -o "$work/dispatch-seed" ./cmd/dispatch-seed
  result=0
  caller_net=$(readlink /proc/self/ns/net)
  bash "$root/packages/dispatch/e2e/own-network.sh" bash "$0" --isolated "$work" "$caller_net" ||
    result=$?
  printf 'felt-speed total_duration_s=%s exit=%s\n' "$SECONDS" "$result"
  exit "$result"
fi

work=$2
[[ $3 != "$(readlink /proc/self/ns/net)" ]] ||
  { echo 'felt-speed: network wrapper did not change network namespace' >&2; exit 70; }
driver=inbox-felt-speed
# shellcheck source=lib-processes.sh
. "$here/lib-processes.sh"
pg_bin=${DISPATCH_E2E_PG_BIN:-$(pg_config --bindir)}
pg_running=0
server_pids=()
cleanup() {
  local exit_status=$?
  for pid in "${server_pids[@]}"; do
    baseline_stop_pid "$pid"
  done
  stop_processes
  if ((pg_running)); then "$pg_bin/pg_ctl" -D "$work/pgdata" -m fast -w stop; fi
  if [[ -n ${RT_ARTIFACTS:-} ]]; then
    mkdir -p -- "$RT_ARTIFACTS"
    local files=("$work"/*.log "$work"/*.jsonl "$work"/round-*/)
    for file in "${files[@]}"; do
      if [[ -e $file ]]; then cp -R -- "$file" "$RT_ARTIFACTS/"; fi
    done
  fi
  printf 'felt-speed duration_s=%s exit=%s work=%s\n' "$SECONDS" "$exit_status" "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
started=$SECONDS

mkdir -- "$work/pgsocket"
"$pg_bin/initdb" -D "$work/pgdata" -U postgres --locale=C --encoding=UTF8 --auth=trust >"$work/initdb.log" 2>&1
"$pg_bin/pg_ctl" -D "$work/pgdata" -l "$work/postgres.log" -w start \
  -o "-k $work/pgsocket -h '' -c shared_preload_libraries=pg_textsearch"
pg_running=1
psql_args=(-h "$work/pgsocket" -U postgres -X -v ON_ERROR_STOP=1)
psql() { "$pg_bin/psql" "${psql_args[@]}" "$@"; }
psql postgres -c 'CREATE DATABASE felt_seed'
seed_dsn="postgresql://postgres@/felt_seed?host=$work/pgsocket"
"$work/dispatch-seed" --database-url "$seed_dsn" --profile expert-press --scale 0.1 \
  --inbox-reader inbox-reader@example.com | tee "$work/seed-corpus.log"
start_fakes
signin_key=$(bun -e 'import { randomBytes } from "node:crypto"; process.stdout.write(randomBytes(32).toString("base64url"));')

start_server() {
  local arm=$1 port=$2 dsn=$3 build=$4
  env -u DISPATCH_E2E_SIGNIN -u DISPATCH_E2E_LISTEN_FROM -u DISPATCH_E2E_SERVER_URL \
    -u DISPATCH_E2E_SERVER_WEB_DIST -u DISPATCH_E2E_IDENTITY \
    DATABASE_URL="$dsn" FAKE_ENVOY_PORT="$envoy_port" FAKE_GITHUB_PORT="$github_port" \
    DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_RUM_FIXTURE=1 DISPATCH_E2E_PORT="$port" \
    DISPATCH_E2E_SERVER_PORT="$port" DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY="$signin_key" \
    DISPATCH_E2E_AGENT_SECRETS_URL= DISPATCH_E2E_SERVER_BIN="$build/envoy-dispatch" \
    DISPATCH_E2E_WEB_DIST="$build/web" bash "$e2e_dir/run-server.sh" >"$work/$arm.log" 2>&1 &
  server_pids+=("$!")
  await_line server "$arm" "$!" "$work/$arm.log" "msg=\"dispatch: listening\" addr=127\\.0\\.0\\.1:$port"
}

start_server seed 9180 "$seed_dsn" "$work/baseline"
seed_pid=${server_pids[0]}
fill_query="SELECT r.version FROM text_tree_rebuild r JOIN text_tree_builds b ON b.version=r.version
  WHERE r.done AND b.build_commit='$(cat "$work/baseline/COMMIT")'"
fill_until=$((SECONDS + 3600))
until version=$(psql felt_seed -Atc "$fill_query") && [[ -n $version ]]; do
  if ((SECONDS >= fill_until)) || ! kill -0 "$seed_pid" 2>/dev/null; then
    cat "$work/seed.log"
    echo 'felt-speed: seed server did not finish text-tree-fill' >&2
    exit 70
  fi
  sleep 2
done
echo "felt-speed text-tree-fill version=$version done"
baseline_stop_pid "$seed_pid"
server_pids=()

# Read an actual enrolled mention, not a synthetic stand-in or an empty locator.
mention=$(psql felt_seed -Atc "SELECT json_build_object('id', c.id, 'issue', c.issue_key)
  FROM comments c JOIN user_threads t ON t.thread_id=c.id
  WHERE t.login='inbox-reader@example.com' AND t.kind='comment' AND t.dismissed_at IS NULL
    AND c.body LIKE '%dispatch://person/inbox-reader@example.com%'
  ORDER BY t.replied_at DESC, c.id LIMIT 1")
[[ -n $mention ]] || { echo 'felt-speed: seed has no enrolled mention' >&2; exit 70; }
printf 'felt-speed mention=%s\n' "$mention"

case ${SAMPLES:-full} in
  small) screens=20; opens=40; rounds=1 ;;
  full) screens=120; opens=200; rounds=3 ;;
  *) echo 'SAMPLES must be full or small' >&2; exit 64 ;;
esac
printf 'felt-speed setup_s=%s mode=%s\n' "$((SECONDS - started))" "${SAMPLES:-full}"

arms=(baseline aa delay150 candidate)
for ((round=1; round<=rounds; round++)); do
  round_dir="$work/round-$round"
  mkdir -- "$round_dir"
  for i in "${!arms[@]}"; do
    arm=${arms[i]}
    db="felt_${round}_${arm}"
    port=$((9181 + i))
    psql postgres -c "CREATE DATABASE $db TEMPLATE felt_seed STRATEGY FILE_COPY"
    start_server "$arm-$round" "$port" "postgresql://postgres@/$db?host=$work/pgsocket" "$work/$arm"
  done
  inputs=$(jq -cn --argjson screens "$screens" --argjson opens "$opens" --argjson mention "$mention" \
    '{screens:$screens,opens:$opens,mention:$mention,origins:{baseline:"http://127.0.0.1:9181",aa:"http://127.0.0.1:9182",delay150:"http://127.0.0.1:9183",candidate:"http://127.0.0.1:9184"}}')
  round_start=$SECONDS
  printf 'felt-speed round=%s screens_per_arm=%s opens_per_arm=%s\n' "$round" "$screens" "$opens"
  env -C "$root/packages/dispatch" INBOX_FELT_SPEED="$inputs" DISPATCH_E2E_REUSE_SERVERS=1 \
    bunx --no-install playwright test --config e2e/playwright.config.ts e2e/inbox-felt-speed.e2e.ts \
    --project=chromium --project=iphone --workers=1 --retries=0 --reporter=list --output="$round_dir"
  shopt -s nullglob
  parts=("$round_dir"/*/samples.jsonl)
  ((${#parts[@]} == 2)) || { echo "felt-speed: expected two browser output files, got ${#parts[@]}" >&2; exit 70; }
  samples="$work/round-$round.jsonl"
  cat -- "${parts[@]}" >"$samples"
  printf 'FELT_SPEED_SAMPLES_BEGIN round=%s file=%s\n' "$round" "$samples"
  cat -- "$samples"
  printf 'FELT_SPEED_SAMPLES_END round=%s\n' "$round"
  result=0
  bun "$here/bootstrap.ts" "$samples" "$screens" "$opens" >"$work/summary-$round.log" || result=$?
  cat -- "$work/summary-$round.log"
  printf 'felt-speed round=%s duration_s=%s verdict_exit=%s\n' "$round" "$((SECONDS-round_start))" "$result"
  for pid in "${server_pids[@]}"; do baseline_stop_pid "$pid"; done
  server_pids=()
  for arm in "${arms[@]}"; do psql postgres -c "DROP DATABASE felt_${round}_${arm}"; done
  if ((result != 2)); then exit "$result"; fi
  screens=$((screens * 2))
  opens=$((opens * 2))
done
exit 2
