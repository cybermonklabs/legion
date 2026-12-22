# shellcheck shell=bash disable=SC2016 # the single-quoted jq filters name jq variables
# The listener of ci-check.sh and its feed of Dispatch's CI record, which that driver sources from
# beside it after its fake GitHub's functions. Sourced, never run. It starts this checkout's
# listener on the server's bus (start_listener), makes Dispatch's CI lane active from long before
# the run's CI (lane_active), posts each head's CI deliveries to the listener, signed, as GitHub
# delivers them (feed, runs_at, rerun), and waits until Dispatch's CI intake has bound its durable
# and applied every delivery (intake_bound, applied). Its functions read and set the driver's own
# variables.

# --- the listener and Dispatch's CI record ------------------------------------------------------

# id_of N: GitHub's id N of a check run, a check suite or a workflow run, as one of the run's own
# (run_base). id_of 0 is the id of the driven repository.
id_of() { printf '%s' "$((run_base + $1))"; }

# The webhook secret the run's listener checks each delivery's signature with, made for the run.
# It reaches the listener and sign through their environment alone, never an argument.
webhook_secret="$(openssl rand -hex 32)"
readonly webhook_secret

# sign FILE: the hex HMAC-SHA256 of FILE's bytes under the webhook secret, as GitHub signs a
# delivery's body in X-Hub-Signature-256.
sign() {
  CI_CHECK_WEBHOOK_SECRET="$webhook_secret" CI_CHECK_BODY="$1" "$bun_bin" -e '
    const { createHmac } = require("node:crypto");
    const { readFileSync } = require("node:fs");
    process.stdout.write(createHmac("sha256", process.env.CI_CHECK_WEBHOOK_SECRET)
      .update(readFileSync(process.env.CI_CHECK_BODY)).digest("hex"));'
}

# post_delivery EVENT FILE ID: posts FILE's exact bytes to the listener's /webhook/github as GitHub
# delivers EVENT under the delivery id ID, signed (sign); prints the listener's HTTP status, its
# body in $work/listener-body, or fails the curl.
post_delivery() {
  local signature
  signature="$(sign "$2")" || return 1
  curl -sS -o "$work/listener-body" -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
    -H "X-GitHub-Event: $1" -H "X-GitHub-Delivery: $3" -H "X-Hub-Signature-256: sha256=$signature" \
    --data-binary "@$2" "$listener_base/webhook/github" 2>"$work/curl"
}

# start_listener: builds this checkout's listener and fixturebuckets into the run's directory and
# starts the listener on the server's bus through e2e/run-github-listener.sh, which provisions the
# bus with fixturebuckets first and runs the listener with GitHub's webhooks alone, the CI copies on
# and the run's webhook secret. It sets $listener_base from the address the listener logs once it
# serves, and returns once its /healthz reports it healthy and its webhook route takes a ping: the
# route answers 503 until then.
start_listener() {
  local line port code deadline=$((SECONDS + 120))
  mkdir "$work/bin"
  { go -C "$script_dir/../../../envoy" build -o "$work/bin/listener" ./cmd/listener &&
    go -C "$script_dir/../../../envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets; } \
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

# intake_bound: waits until the server's CI intake has bound its durable dispatch-ci on the bus,
# which its first watch records as the durable's position (ci_event_positions): a server started
# without the bus, or on another, never binds it, and would apply none of the run's deliveries.
intake_bound() {
  local deadline=$((SECONDS + 60))
  while :; do
    sql setup "read the CI intake's position" <<'SQL'
select count(*) from ci_event_positions where durable = 'dispatch-ci';
SQL
    [[ "$(<"$work/sql")" == 0 ]] || break
    ((SECONDS < deadline)) ||
      fail setup "the server's CI intake binds dispatch-ci" "it holds no position after 60 s: start the server with DISPATCH_E2E_NATS_URLS=$nats_urls"
    sleep 0.2
  done
  pass setup "the server's CI intake has bound its durable dispatch-ci"
}

# When GitHub created each check suite the run feeds: when the suite's workflow run started its
# first attempt (whole_head), before any run of the suite started. It is the earliest GitHub time
# the run's deliveries carry.
readonly suite_created_at="2026-11-12T09:00:00Z"
# The time of the activation of Dispatch's CI lane lane_active records: long before every GitHub
# time the run's deliveries carry.
readonly lane_activated_at="2000-01-01T00:00:00Z"

# lane_active: makes Dispatch's CI lane active from long before every GitHub time the run's
# deliveries carry. Until an activation is recorded (ci_lane_controls), and while the latest control
# is a suspension, the record reads no head whole; while it is active, a fact whose GitHub source
# time (its check suite's created_at, its workflow run attempt's run_started_at) is not more than 5
# minutes after the latest activation reads incomplete (packages/envoy/internal/dispatch/cievents/
# lanestart.go). Either way every name the run feeds would read unread for read_failed. Where the
# server's database holds no lane control, it records an activation at $lane_activated_at,
# generation 1, as the CI intake writes one from the operator's lane control but for its time,
# which the intake takes from the database's clock; a later run finds it and records nothing. It
# fails the run where the latest control is a suspension, or the latest activation is not more than
# 5 minutes before $suite_created_at.
lane_active() {
  local op activated after
  sql setup "make Dispatch's CI lane active" -v at="$lane_activated_at" -v created="$suite_created_at" <<'SQL'
insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
select 1, 'activate', 'ci-check-long-ago', 'ci-check', :'at'::timestamptz, 0, 0, 'lane-control:1:ci-check-long-ago', '{}'::jsonb
where not exists (select 1 from ci_lane_controls);
select l.op || '|' || a.recorded_at || '|' || (a.recorded_at + interval '5 minutes' < :'created'::timestamptz)
from (select op from ci_lane_controls order by generation desc limit 1) l,
  (select recorded_at from ci_lane_controls where op = 'activate' order by generation desc limit 1) a;
SQL
  IFS='|' read -r op activated after <"$work/sql"
  [[ "$op" == activate ]] ||
    fail setup "Dispatch's CI lane is active" "its latest control is a suspension (ci_lane_controls), so the record reads no head whole"
  [[ "$after" == true ]] ||
    fail setup "Dispatch's CI lane is active from before the run's CI" "its latest activation, at $activated, is not more than 5 minutes before $suite_created_at, the earliest GitHub time the run's deliveries carry, so every name the run feeds would read unread"
  pass setup "Dispatch's CI lane is active since $activated, before every GitHub time the run's deliveries carry"
}

# The deliveries posted since the last applied, by delivery id, and the count of every delivery
# the run posted, which numbers each one's id.
posted=()
delivery_count=0

# deliver SECTION WHAT EVENT BODY: posts BODY, a JSON object, to the listener as GitHub delivers
# EVENT (post_delivery), under a delivery id of the run's own, which joins $posted. The listener
# answers 2xx once the stream holds the delivery's copy.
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

# applied SECTION WHAT: waits until Dispatch's CI intake has applied each delivery of $posted to
# Dispatch's CI record, and empties $posted: applied_deliveries holds the intake's claim of it (an
# effect named ci_*), which the intake writes in the transaction that writes the record's rows, and
# no hold of that claim is pending (ci_event_held). A delivery the intake parked (ci_event_parked)
# never applies, so it fails the run at once; so does an empty $posted, which would wait for nothing.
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

# GitHub Actions' App, whose check suites Dispatch's record holds whole only beside their workflow
# run, and the workflow each fed suite is a pull_request run of.
readonly actions_app='{"id": 15368, "slug": "github-actions"}'
readonly ci_workflow=".github/workflows/ci.yaml"

# check_run ID NAME CONCLUSION [STATUS]: one check run as GitHub's check_run delivery names it, the
# job id_of ID of the workflow run 40, its output naming its job and its conclusion; feed gives it
# its head, its suite, its App and its times. A STATUS other than completed leaves it unconcluded.
check_run() {
  jq -cn --argjson id "$(id_of "$1")" --arg name "$2" --arg conclusion "$3" --arg status "${4:-completed}" \
    --arg repo "$driven_repo" \
    '{id: $id, name: $name, status: $status,
      conclusion: (if $status == "completed" then $conclusion else null end),
      html_url: "https://github.com/\($repo)/actions/runs/40/job/\($id)",
      output: {title: "\($name) \($conclusion)", summary: "The \($name) job concluded \($conclusion)."}}'
}

# The deliveries of one attempt of a suite's workflow run at a head, one JSON object a line,
# {event, body}, in the order feed posts them: each run's check_run; for an attempt after the
# first, each run's workflow_job, which places the run in its attempt; the attempt's workflow_run;
# and, once every run completed, the suite's completed check_suite, counting the runs. Attempt n
# starts 2(n-1) hours after 09:00 on 2026-11-12, each of its runs half an hour after that and ends
# half an hour later, and the suite's completion is updated after the attempt's last run ended.
# Each check_run and check_suite delivery carries the suite's created_at ($suite_created), the
# start of the first attempt, as GitHub's do.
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

# feed SECTION WHAT SHA SUITE ATTEMPT RUNS: delivers attempt ATTEMPT of the workflow run of check
# suite SUITE at SHA, whose runs are RUNS, a JSON array of check_run objects, to the listener as
# GitHub delivers it (whole_head), and returns once Dispatch's CI record holds every delivery
# (applied). SHA joins the commits the fake holds, as GitHub holds a commit its CI ran at.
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

# The suites the run has fed, which numbers the next one's id.
suites_fed=0

# runs_at SECTION WHAT SHA RUNS: feeds RUNS at SHA as the one attempt of a new workflow run, whose
# check suite is new to the run (feed), and sets $suite to that suite's id.
runs_at() {
  suites_fed=$((suites_fed + 1))
  suite="$(id_of $((41000 + suites_fed)))"
  feed "$1" "$2" "$3" "$suite" 1 "$4"
}

# rerun SECTION WHAT SHA ATTEMPT RUNS: feeds RUNS at SHA as attempt ATTEMPT of the workflow run of
# the suite runs_at last fed ($suite), a re-run of the attempt before it (feed).
rerun() { feed "$1" "$2" "$3" "$suite" "$4" "$5"; }
