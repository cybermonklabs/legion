# shellcheck shell=bash disable=SC2016 # the single-quoted jq filters name jq variables


id_of() { printf '%s' "$((run_base + $1))"; }

webhook_secret="$(openssl rand -hex 32)"
readonly webhook_secret

sign() {
  CI_CHECK_WEBHOOK_SECRET="$webhook_secret" CI_CHECK_BODY="$1" "$bun_bin" -e '
    const { createHmac } = require("node:crypto");
    const { readFileSync } = require("node:fs");
    process.stdout.write(createHmac("sha256", process.env.CI_CHECK_WEBHOOK_SECRET)
      .update(readFileSync(process.env.CI_CHECK_BODY)).digest("hex"));'
}

post_delivery() {
  local signature
  signature="$(sign "$2")" || return 1
  curl -sS -o "$work/listener-body" -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
    -H "X-GitHub-Event: $1" -H "X-GitHub-Delivery: $3" -H "X-Hub-Signature-256: sha256=$signature" \
    --data-binary "@$2" "$listener_base/webhook/github" 2>"$work/curl"
}

start_listener() {
  local line port code deadline=$((SECONDS + 120))
  mkdir "$work/bin"
  { go -C "$script_dir/../../../envoy" build -o "$work/bin/listener" ./cmd/listener &&
    go -C "$script_dir/../../../envoy" build $("$script_dir/../../../envoy/scripts/nats-server-stamp.sh") -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets; } \
    >"$work/build.log" 2>&1 ||
    fail setup "build this checkout's listener and fixturebuckets" "$(tail -n 20 "$work/build.log")"
  DISPATCH_E2E_LISTENER_BIN="$work/bin/listener" DISPATCH_E2E_NATS_URLS="$nats_urls" \
    DISPATCH_E2E_GITHUB_WEBHOOK_SECRET="$webhook_secret" \
    bash "$script_dir/../run-github-listener.sh" >"$work/listener.log" 2>&1 &
  listener_pid="$!"
  until line="$(grep -m 1 -oE '"msg":"envoy-listener listening".*"addr":"127\.0\.0\.1:[0-9]+"' "$work/listener.log")"; do
    kill -0 "$listener_pid" 2>/dev/null ||
      fail setup "start the listener" "it exited: $(tail -n 20 "$work/listener.log")"
    ((SECONDS < deadline)) ||
      fail setup "start the listener" "it logged no address within 120 s: $(tail -n 20 "$work/listener.log")"
    sleep 0.2
  done
  port="${line##*:}"
  listener_base="http://127.0.0.1:${port%\"}"
  until [[ "$(curl -sS "$listener_base/healthz" 2>/dev/null | jq -r '.status' 2>/dev/null)" == healthy ]]; do
    ((SECONDS < deadline)) ||
      fail setup "start the listener" "its /healthz was not healthy within 120 s: $(tail -n 20 "$work/listener.log")"
    sleep 0.2
  done
  printf '%s' '{"zen": "Keep it logically awesome.", "hook_id": 1}' >"$work/ping.json"
  until code="$(post_delivery ping "$work/ping.json" "ci-check-$run_tag-ping")" && [[ "$code" == 2?? ]]; do
    ((SECONDS < deadline)) ||
      fail setup "start the listener" "its webhook route answered a ping HTTP ${code:-none}: $(head -c 300 "$work/listener-body" 2>/dev/null)"
    sleep 0.2
  done
  pass setup "the listener of this checkout serves at $listener_base, publishing the CI copies to $nats_urls"
}

intake_bound() {
  local deadline=$((SECONDS + 60))
  while :; do
    sql setup "read the CI intake's position" <<'SQL'
select count(*) from ci_event_positions where durable = 'dispatch-ci-copies';
SQL
    [[ "$(<"$work/sql")" == 0 ]] || break
    ((SECONDS < deadline)) ||
      fail setup "the server's CI intake records its position dispatch-ci-copies" "ci_event_positions holds no such row after 60 s: start the server with DISPATCH_E2E_NATS_URLS=$nats_urls"
    sleep 0.2
  done
  pass setup "the server's CI intake has recorded its position dispatch-ci-copies in ci_event_positions"
}

readonly suite_created_at="2026-11-12T09:00:00Z"
readonly lane_activated_at="2000-01-01T00:00:00Z"

lane_active() {
  local activated after backfilled
  sql setup "seed a CI lane activation with its full backfill recorded if the test database has no controls" \
    -v at="$lane_activated_at" <<'SQL'
insert into ci_lane_controls
  (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, backfill_completed_at)
select 1, 'activate', 'ci-check-long-ago', 'ci-check', :'at'::timestamptz, 0, 0,
  'lane-control:1:ci-check-long-ago', '{}'::jsonb, clock_timestamp()
where not exists (select 1 from ci_lane_controls);
SQL
  sql setup "read the CI lane's latest control" -v created="$suite_created_at" <<'SQL'
select coalesce(c.recorded_at::text, '') || '|' ||
  coalesce(c.op = 'activate' and c.recorded_at + interval '5 minutes' < :'created'::timestamptz, false) || '|' ||
  coalesce(c.backfill_completed_at is not null, false)
from (select 1) one
left join lateral (select op, recorded_at, backfill_completed_at from ci_lane_controls order by generation desc limit 1) c on true;
SQL
  IFS='|' read -r activated after backfilled <"$work/sql"
  [[ "$after" == true ]] ||
    fail setup "Dispatch's CI lane is active from before the run's CI" "its latest control, at $activated, is not an activation more than 5 minutes before $suite_created_at, the earliest GitHub time the run's deliveries carry, so every name the run feeds would read unread"
  [[ "$backfilled" == true ]] ||
    fail setup "Dispatch's CI lane's latest activation has its full backfill recorded" "its activation at $activated records no full backfill, so every name the run feeds would read unread"
  pass setup "Dispatch's CI lane is active since $activated, with its full backfill recorded, before every GitHub time the run's deliveries carry"
}

posted=()
delivery_count=0

deliver() {
  local code id
  delivery_count=$((delivery_count + 1))
  id="ci-check-$run_tag-$delivery_count"
  printf '%s' "$4" >"$work/delivery.json"
  code="$(post_delivery "$3" "$work/delivery.json" "$id")" ||
    fail "$1" "$2" "post the $3 delivery $id: $(<"$work/curl")"
  [[ "$code" == 2?? ]] ||
    fail "$1" "$2" "the listener answered the $3 delivery $id HTTP $code: $(head -c 300 "$work/listener-body")"
  posted+=("$id")
}

applied() {
  local deadline=$((SECONDS + 60)) applied_count parked
  [[ "${#posted[@]}" -gt 0 ]] || fail "$1" "$2" "the run posted no delivery to wait for"
  while :; do
    sql "$1" "$2: read what Dispatch's CI intake applied" -v ids="${posted[*]}" <<'SQL'
select (select count(distinct a.delivery_id) from applied_deliveries a
        where a.delivery_id = any(string_to_array(:'ids', ' ')) and a.effect like 'ci\_%'
          and not exists (select 1 from ci_event_held h
                          where h.delivery_id = a.delivery_id and h.effect = a.effect))
    || '|' || (select count(*) from ci_event_parked p where p.delivery = any(string_to_array(:'ids', ' ')));
SQL
    IFS='|' read -r applied_count parked <"$work/sql"
    [[ "$parked" == 0 ]] ||
      fail "$1" "$2" "Dispatch's CI intake parked $parked of the deliveries ${posted[*]}; see ci_event_parked"
    [[ "$applied_count" != "${#posted[@]}" ]] || break
    ((SECONDS < deadline)) ||
      fail "$1" "$2" "Dispatch's CI intake applied $applied_count of the ${#posted[@]} deliveries ${posted[*]} within 60 s"
    sleep 0.2
  done
  pass "$1" "Dispatch's CI record holds the ${#posted[@]} deliveries of $2"
  posted=()
}

readonly actions_app='{"id": 15368, "slug": "github-actions"}'
readonly ci_workflow=".github/workflows/ci.yaml"

check_run() {
  jq -cn --argjson id "$(id_of "$1")" --arg name "$2" --arg conclusion "$3" --arg status "${4:-completed}" \
    --arg repo "$driven_repo" \
    '{id: $id, name: $name, status: $status,
      conclusion: (if $status == "completed" then $conclusion else null end),
      html_url: "https://github.com/\($repo)/actions/runs/40/job/\($id)",
      output: {title: "\($name) \($conclusion)", summary: "The \($name) job concluded \($conclusion)."}}'
}

readonly whole_head='
  def at($minutes): "2026-11-12T09:00:00Z" | fromdateiso8601 + ($attempt - 1) * 7200 + $minutes * 60 | todateiso8601;
  ($repo | split("/")) as [$owner, $name]
  | {id: $repo_id, name: $name, full_name: $repo, owner: {login: $owner}, default_branch: "main"} as $repository
  | {login: "github-actions[bot]", type: "Bot"} as $sender
  | ($suite + 50000) as $workflow_run
  | ($workflow | split("/") | last) as $file
  | ($runs | map(. + {head_sha: $sha,
      check_suite: {id: $suite, head_branch: "ci-check", head_sha: $sha, created_at: $suite_created},
      app: (.app // $app), pull_requests: [], started_at: at(30),
      completed_at: (if .status == "completed" then at(60) else null end)})) as $runs
  | ($runs | all(.status == "completed")) as $completed
  | (if $runs | all(.conclusion == "success" or .conclusion == "neutral" or .conclusion == "skipped")
     then "success" else "failure" end) as $conclusion
  | ($runs[] | {event: "check_run", body: {action: (if .status == "completed" then "completed" else "created" end),
      check_run: ., repository: $repository, sender: $sender}}),
    (if $attempt > 1 then $runs[] | {event: "workflow_job", body: {
      action: (if .status == "completed" then "completed" else "in_progress" end),
      workflow_job: {id: .id, run_id: $workflow_run, run_attempt: $attempt, name: .name, workflow_name: $file,
        head_sha: $sha, status: .status, conclusion: .conclusion, started_at: .started_at,
        completed_at: .completed_at, html_url: .html_url},
      repository: $repository, sender: $sender}} else empty end),
    {event: "workflow_run", body: {action: (if $completed then "completed" else "in_progress" end),
      workflow_run: {id: $workflow_run, name: $file, path: $workflow, head_sha: $sha, head_branch: "ci-check",
        event: "pull_request", status: (if $completed then "completed" else "in_progress" end),
        conclusion: (if $completed then $conclusion else null end), run_attempt: $attempt,
        run_started_at: at(0), check_suite_id: $suite, pull_requests: [],
        repository: $repository, head_repository: $repository,
        html_url: "https://github.com/\($repo)/actions/runs/\($workflow_run)"},
      repository: $repository, sender: $sender}},
    (if $completed then {event: "check_suite", body: {action: "completed",
      check_suite: {id: $suite, head_sha: $sha, head_branch: "ci-check", status: "completed",
        created_at: $suite_created,
        conclusion: $conclusion, latest_check_runs_count: ($runs | length), app: $app,
        pull_requests: [], updated_at: at(65)},
      repository: $repository, sender: $sender}} else empty end)'

feed() {
  local line
  fake "$1" "$2: the fake holds $3" '.commits |= (. + [$sha] | unique)' --arg sha "$3"
  jq -cn --arg repo "$driven_repo" --argjson repo_id "$(id_of 0)" --arg sha "$3" --argjson suite "$4" \
    --argjson attempt "$5" --argjson runs "$6" --argjson app "$actions_app" --arg workflow "$ci_workflow" \
    --arg suite_created "$suite_created_at" \
    "$whole_head" >"$work/deliveries" 2>&1 || fail "$1" "$2" "jq: $(<"$work/deliveries")"
  while IFS= read -r line; do
    deliver "$1" "$2" "$(jq -r '.event' <<<"$line")" "$(jq -c '.body' <<<"$line")"
  done <"$work/deliveries"
  applied "$1" "$2"
}

suites_fed=0

runs_at() {
  suites_fed=$((suites_fed + 1))
  suite="$(id_of $((41000 + suites_fed)))"
  feed "$1" "$2" "$3" "$suite" 1 "$4"
}

rerun() { feed "$1" "$2" "$3" "$suite" "$4" "$5"; }
