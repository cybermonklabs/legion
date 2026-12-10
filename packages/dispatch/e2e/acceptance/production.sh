#!/usr/bin/env bash
# The driver of this issue's `after_merge` production check `c-production` (root Verification v176).
# It judges what the Dispatch at DISPATCH_URL is running against MERGE_SHA and prints a record
# whose whole output the checking role files as `c-production`'s result.
#
# What it checks, in order:
#   1. Fetches the deployment's production check script at `${PRODUCTION_CHECK_PATH}?ref=main` into
#      a file (never `gh api ... | bash`, which hides a failed fetch) and runs it with `--commit
#      "$MERGE_SHA"`, `--page "/issues/$ISSUE"`, and the two required routes:
#      `/api/v1/issues/$ISSUE/tree` (Decisions view) and `/api/v1/me/inbox` (unified inbox).
#      The retired routes `/api/v1/issues/$ISSUE/decisions` and `/api/v1/inbox` are never asked
#      for and are no fallback.
#   2. Checks the fleet gate through `lib.sh`'s `fleet_commit` and `carries` against `/healthz`
#      so a half-rolled fleet (`fleet_commit` null or behind `MERGE_SHA`) waits rather than passes.
#   3. On each look whose commit comparison alone failed (`other_failed == 0 && commit_failed > 0`),
#      reads the deploy's census Job (`kubectl -n dispatch get job ${CENSUS_JOB:-dispatch-census}
#      -o json`) and, when that Job failed, its container logs from Cloud Logging (`gcloud logging
#      read` over `resource.labels.namespace_name="dispatch"`, `resource.labels.container_name=
#      "census"`, `labels."k8s-pod/job-name"="${CENSUS_LOG_JOB:-$CENSUS_JOB}"`, from the Job's
#      start time, with `--project "$CENSUS_LOGGING_PROJECT"`). Prints `census verdict: <verdict>`
#      and any read census lines.
#   4. Reads the `EXPLAIN (ANALYZE, BUFFERS)` plan of the inbound document references statement
#      (`readEdgeRows` in `packages/envoy/internal/dispatch/refs/graph.go`, schema-qualified with
#      `public.` on every table/view and literal arguments `'${ISSUE}/spec'`, `null`, `'{part_of}'`)
#      through the read-only database login command taken from `${PLAN_READ_DOC_PATH}?ref=main`
#      (the first `sh` code block under `### Dispatch's database`, `<query>` replaced). Retries on
#      `too many connections for role` after 30 s, at most four times. Fails if the statement
#      times out, if the top node read 0 rows, or if the top node's shared buffer hits reach
#      `${REFERENCES_PLAN_BOUND:-4000000}`. Prints `references plan: <verdict>`.
#   5. Prints the running build, fleet commit, merge commit, whether the running build carries
#      this tree's merge, and the check's own verdict line `c-production: <pass|fail|waiting>: ...`.
#
# Required environment variables (unset or malformed exits 2 before reading anything):
#   DISPATCH_URL             Address of the running Dispatch.
#   ISSUE                    Key of the issue this check judges (e.g. ACME-1).
#   PRODUCTION_CHECK_PATH    GitHub contents path (`repos/<owner>/<repo>/contents/<path>`, no ?ref=)
#                            of the deployment's production check script (read at `?ref=main`).
#   CENSUS_LOGGING_PROJECT   Google Cloud project holding the deployment's Cloud Logging entries.
#   PLAN_READ_DOC_PATH       GitHub contents path (`repos/<owner>/<repo>/contents/<path>`, no ?ref=)
#                            of the reads page holding `### Dispatch's database` (read at `?ref=main`).
#   MERGE_SHA                40-character hexadecimal merge commit to verify in production.
#
# Credential for `--route` reads (first matching mode wins; none set exits 2):
#   DISPATCH_TOKEN / DISPATCH_TOKEN_FILE  Agent bearer token (read via lib.sh's `read_bearer`,
#                                         written to a mode-0600 temp file, never printed).
#   DISPATCH_PROXY_SOCKET                 Unix socket of a running `dispatch proxy`.
#   DISPATCH_TOKEN_BROKER=1               Brokered Legion pod: `dispatch-production-check.sh` runs
#                                         one `dispatch proxy` for its route reads.
#   Never sets GH_TOKEN or GITHUB_TOKEN; `gh` uses the pod's configured credentials.
#
# Optional / control inputs:
#   NEXT_LOOK_SECONDS        Seconds until next look in waiting verdict (default 21600, min 60).
#   CENSUS_JOB               Job name in namespace `dispatch` (default `dispatch-census`).
#   CENSUS_JOB_FILE          Path to Job JSON replacing the live Job's state/times/image after the
#                            live `kubectl` read.
#   CENSUS_LOG_FILE          Path to census log lines replacing the Cloud Logging read.
#   CENSUS_LOG_JOB           Job name in the Cloud Logging filter (default `$CENSUS_JOB`).
#   PLAN_READ_COMMAND        Command text (with `<query>` line, or reading SQL on stdin) replacing
#                            the command fetched from `PLAN_READ_DOC_PATH`.
#   REFERENCES_PLAN_BOUND    Shared buffer hit failure threshold (default 4000000).
#   REFERENCES_PLAN_TARGET   Document ref_key substituted for `$1` (default `${ISSUE}/spec`).
#
# Exit statuses (matching production drivers beside this file):
#   0  passed   The check script ended `all N assertions passed`, the fleet carries MERGE_SHA,
#               and the references plan read >= 1 row with shared buffer hits under the bound.
#   1  failed   Script fetch failed, a route or other non-commit assertion failed, script exited 2,
#               census verdict started with `fail`, or references plan failed (timeout, 0 rows,
#               shared buffer hits >= bound, or plan read error).
#   2  usage    Missing or malformed input or missing required command.
#   3  waiting  Nothing failed, and the commit comparison failed, the fleet does not serve one
#               commit carrying MERGE_SHA, no read login is published yet, or the read login hit
#               `too many connections for role` across retries.

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=<running Dispatch URL> \
         ISSUE=<issue key, e.g. ACME-1> \
         PRODUCTION_CHECK_PATH=<repos/<owner>/<repo>/contents/<path>> \
         CENSUS_LOGGING_PROJECT=<gcp-logging-project> \
         PLAN_READ_DOC_PATH=<repos/<owner>/<repo>/contents/<path>> \
         MERGE_SHA=<40-hex merge commit> \
         [NEXT_LOOK_SECONDS=21600] production.sh
       Auth for route reads: DISPATCH_TOKEN or DISPATCH_TOKEN_FILE, or DISPATCH_PROXY_SOCKET,
       or DISPATCH_TOKEN_BROKER=1 (through `dispatch proxy`).
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL ISSUE PRODUCTION_CHECK_PATH CENSUS_LOGGING_PROJECT PLAN_READ_DOC_PATH MERGE_SHA
require_commands awk bash curl date gcloud gh grep jq kubectl sed sleep timeout tr wc

# Validate required inputs before reading anything.
# shellcheck disable=SC2153 # caller inputs validated by require_env above
readonly merge_sha="$MERGE_SHA"
[[ "$merge_sha" =~ ^[0-9a-fA-F]{40}$ ]] || {
  printf 'MERGE_SHA is %s, not a 40-character hexadecimal commit id\n' "$merge_sha" >&2
  usage
  exit 2
}

# shellcheck disable=SC2153
readonly issue="$ISSUE"
[[ "$issue" =~ ^[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*$ ]] || {
  printf 'ISSUE is %s, not an issue key such as ACME-1\n' "$issue" >&2
  usage
  exit 2
}

validate_contents_path() {
  local name="$1" value="$2"
  [[ "$value" == repos/*/*/contents/* && "$value" != *\?* && "$value" != *\#* ]] || {
    printf '%s must be repos/<owner>/<repo>/contents/<path> with no ?ref=\n' "$name" >&2
    usage
    exit 2
  }
}
validate_contents_path PRODUCTION_CHECK_PATH "$PRODUCTION_CHECK_PATH"
validate_contents_path PLAN_READ_DOC_PATH "$PLAN_READ_DOC_PATH"

readonly census_logging_project="$CENSUS_LOGGING_PROJECT"
[[ "$census_logging_project" =~ ^[a-z][a-z0-9-]{4,29}$ ]] || {
  printf 'CENSUS_LOGGING_PROJECT is malformed\n' >&2
  usage
  exit 2
}

next_look_seconds="${NEXT_LOOK_SECONDS:-21600}"
[[ "$next_look_seconds" =~ ^[0-9]+$ ]] || {
  printf 'NEXT_LOOK_SECONDS is %s, not a number of seconds\n' "$next_look_seconds" >&2
  usage
  exit 2
}
((next_look_seconds >= 60)) || next_look_seconds=60
readonly next_look_seconds

readonly census_job="${CENSUS_JOB:-dispatch-census}"
readonly census_log_job="${CENSUS_LOG_JOB:-$census_job}"
[[ "$census_job" =~ ^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$ ]] || {
  printf 'CENSUS_JOB is %s, not a Kubernetes Job name\n' "$census_job" >&2
  exit 2
}
[[ "$census_log_job" =~ ^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$ ]] || {
  printf 'CENSUS_LOG_JOB is %s, not a Kubernetes Job name\n' "$census_log_job" >&2
  exit 2
}

readonly census_job_file="${CENSUS_JOB_FILE:-}"
if [[ -n "$census_job_file" && ! -r "$census_job_file" ]]; then
  printf 'CENSUS_JOB_FILE names %s, which cannot be read\n' "$census_job_file" >&2
  exit 2
fi
readonly census_log_file="${CENSUS_LOG_FILE:-}"
if [[ -n "$census_log_file" && ! -r "$census_log_file" ]]; then
  printf 'CENSUS_LOG_FILE names %s, which cannot be read\n' "$census_log_file" >&2
  exit 2
fi

readonly plan_bound="${REFERENCES_PLAN_BOUND:-4000000}"
[[ "$plan_bound" =~ ^[1-9][0-9]*$ ]] || {
  printf 'REFERENCES_PLAN_BOUND is %s, not a positive integer\n' "$plan_bound" >&2
  exit 2
}

readonly plan_target="${REFERENCES_PLAN_TARGET:-$issue/spec}"
[[ "$plan_target" =~ ^[A-Za-z0-9/_-]+$ ]] || {
  printf 'REFERENCES_PLAN_TARGET is %s, not a safe ref_key or id\n' "$plan_target" >&2
  exit 2
}

# Decide how `dispatch-production-check.sh` authenticates `--route` reads.
auth_mode=""
proxy_socket=""
if [[ -n "${DISPATCH_TOKEN:-}" || -n "${DISPATCH_TOKEN_FILE:-}" ]]; then
  read_bearer
  auth_mode="bearer"
elif [[ -n "${DISPATCH_PROXY_SOCKET:-}" ]]; then
  [[ -S "$DISPATCH_PROXY_SOCKET" ]] || {
    printf 'DISPATCH_PROXY_SOCKET names %s, which is not a unix socket\n' "$DISPATCH_PROXY_SOCKET" >&2
    exit 2
  }
  proxy_socket="$DISPATCH_PROXY_SOCKET"
  auth_mode="socket"
elif [[ "${DISPATCH_TOKEN_BROKER:-}" == "1" ]]; then
  require_commands dispatch
  auth_mode="broker"
else
  printf 'no Dispatch route credential: set DISPATCH_TOKEN/DISPATCH_TOKEN_FILE, DISPATCH_PROXY_SOCKET, or DISPATCH_TOKEN_BROKER=1\n' >&2
  usage
  exit 2
fi
readonly auth_mode proxy_socket

# Export DISPATCH_URL for `dispatch-production-check.sh`, and configure lib.sh globals.
# shellcheck disable=SC2031 # caller's DISPATCH_URL, distinct from lib.sh's `cli` subshell
export DISPATCH_URL
# shellcheck disable=SC2031,SC2034 # `base`, `merge`, `max_time_s` are read by lib.sh's fetch/fleet_commit/carries
readonly base="${DISPATCH_URL%/}" merge="$merge_sha" max_time_s=30

# The issue page and the two routes c-production requires (Verification v176):
# `/api/v1/issues/$issue/tree` (Decisions view) and `/api/v1/me/inbox` (unified inbox).
readonly page="/issues/$issue"
readonly routes=("/api/v1/issues/$issue/tree" "/api/v1/me/inbox")

work_dir
readonly token_file="$work/dispatch-token"
readonly check_script="$work/dispatch-production-check.sh"

# shellcheck disable=SC2329 # invoked by the EXIT trap below
cleanup() {
  local code=$?
  rm -f "$token_file"
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if [[ "$auth_mode" == "bearer" ]]; then
  printf '%s\n' "$token" >"$token_file"
  chmod 600 "$token_file"
  token=""
fi

# Non-exiting PASS/FAIL printers so every failing route and check prints before the final verdict.
say_pass() { printf 'PASS: %s %s\n' "$1" "$2"; }
say_fail() { printf 'FAIL: %s %s: %s\n' "$1" "$2" "$3" >&2; }
refuse() {
  say_fail "$@"
  printf 'c-production: fail: %s %s: %s\n' "$1" "$2" "$3"
  exit 1
}

# oneline FILE: collapses FILE onto one space-normalized line, bounded at 600 bytes.
oneline() {
  tr '\r\n\t' '   ' <"$1" | sed -E 's/  +/ /g; s/^ //; s/ $//' | head -c 600
}

# scrub_private TEXT: masks CENSUS_LOGGING_PROJECT, IPv4 addresses, and IAM login names so
# diagnostic stderr printed into a public pull-request record leaks no private names.
scrub_private() {
  local text="$1"
  text="${text//"$census_logging_project"/\$CENSUS_LOGGING_PROJECT}"
  printf '%s' "$text" | sed -E \
    -e 's/[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+/<db-host>/g' \
    -e 's/[A-Za-z0-9._-]+@[A-Za-z0-9._-]+\.iam(\.gserviceaccount\.com)?/<db-login>/g'
}

# Print only the in-cluster Dispatch address or `$DISPATCH_URL`, matching dispatch-production-check.sh.
readonly in_cluster_url='http://dispatch.dispatch.svc.cluster.local:8766'
if [[ "$base" == "$in_cluster_url" ]]; then
  shown_url="$base"
else
  shown_url='$DISPATCH_URL'
fi
readonly shown_url

printf 'production.sh at %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
printf 'dispatch: %s (route auth: %s)\n' "$shown_url" "$auth_mode"
printf 'merge commit (MERGE_SHA): %s\n' "$merge_sha"
printf 'page: %s\n' "$page"
printf 'routes: %s\n\n' "${routes[*]}"

# ------------------------------------------------------------------------------
# 1. Fetch and run the deployment's production check script.
# ------------------------------------------------------------------------------
readonly check_source="${PRODUCTION_CHECK_PATH}?ref=main"
gh api "$check_source" -H 'Accept: application/vnd.github.raw' >"$check_script" 2>"$work/gh.err" </dev/null ||
  refuse fetch "the check script came from gh api $check_source" \
    "gh api exited $?: $(oneline "$work/gh.err")"
[[ -s "$check_script" ]] ||
  refuse fetch "the check script came from gh api $check_source" \
    "gh api exited 0 and wrote an empty file, so there is no check to run"
say_pass fetch "the check script came from gh api $check_source ($(wc -c <"$check_script") bytes)"

script_args=(--commit "$merge_sha" --page "$page")
for route in "${routes[@]}"; do
  script_args+=(--route "$route")
done

script_status=0
case "$auth_mode" in
  bearer)
    env -u DISPATCH_TOKEN -u DISPATCH_PROXY_SOCKET -u DISPATCH_TOKEN_BROKER \
      DISPATCH_TOKEN_FILE="$token_file" \
      bash "$check_script" "${script_args[@]}" >"$work/out" 2>&1 </dev/null || script_status=$?
    ;;
  socket)
    env -u DISPATCH_TOKEN -u DISPATCH_TOKEN_FILE -u DISPATCH_TOKEN_BROKER \
      DISPATCH_PROXY_SOCKET="$proxy_socket" \
      bash "$check_script" "${script_args[@]}" >"$work/out" 2>&1 </dev/null || script_status=$?
    ;;
  broker)
    env -u DISPATCH_TOKEN -u DISPATCH_TOKEN_FILE -u DISPATCH_PROXY_SOCKET \
      DISPATCH_TOKEN_BROKER=1 \
      bash "$check_script" "${script_args[@]}" >"$work/out" 2>&1 </dev/null || script_status=$?
    ;;
esac

# Print the check script's entire output verbatim so its summary line (`all N assertions passed`)
# and per-assertion lines appear in the record.
cat "$work/out"
printf '\n'

last_line="$(tail -n 1 "$work/out")"
case "$script_status" in
  0)
    [[ "$last_line" =~ ^all\ [0-9]+\ assertions\ passed$ ]] ||
      refuse run "the check script ends in its own summary line" \
        "it exited 0 and its last line reads \"$last_line\""
    ;;
  1) ;;
  2)
    refuse run "the check script took its arguments and its environment" \
      "it exited 2, a usage or environment error: $last_line"
    ;;
  *)
    refuse run "the check script ran to a verdict" "it exited $script_status: $last_line"
    ;;
esac
say_pass run "the check script ran against $shown_url and ended: $last_line"

mapfile -t failed_lines < <(grep '^FAIL ' "$work/out" || true)
if ((script_status != 0 && ${#failed_lines[@]} == 0)); then
  refuse run "the check script names every assertion it failed" \
    "it exited $script_status and printed no FAIL line: $last_line"
fi

running_commit=""
health_line="$(grep -m 1 '^PASS the running build answers /healthz' "$work/out" || true)"
if [[ "$health_line" =~ names\ commit\ ([0-9a-fA-F]{7,40}) ]]; then
  running_commit="${BASH_REMATCH[1]}"
fi

is_commit_failure() {
  [[ "$1" == *"repos/cybermonklabs/legion/compare/"* || "$1" == *"the compare was not asked for"* ]]
}

route_failure() {
  local line
  for line in "${failed_lines[@]}"; do
    [[ "$line" == *"$1"* ]] || continue
    printf '%s' "$line"
    return 0
  done
  return 1
}
route_status() {
  local paren_re='\(([0-9]{3})([^)]*)\)'
  if [[ "$1" =~ answered\ ([0-9]{3}) ]]; then
    printf 'HTTP %s' "${BASH_REMATCH[1]}"
  elif [[ "$1" =~ $paren_re ]]; then
    printf 'HTTP %s%s' "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}"
  elif [[ "$1" =~ its\ ([0-9]{3})\  ]]; then
    printf 'HTTP %s' "${BASH_REMATCH[1]}"
  else
    printf 'no answer'
  fi
}

commit_failed=0
other_failed=0
for line in "${failed_lines[@]}"; do
  if is_commit_failure "$line"; then
    commit_failed=$((commit_failed + 1))
    continue
  fi
  other_failed=$((other_failed + 1))
done

for route in "${routes[@]}"; do
  if route_line="$(route_failure "$route")"; then
    say_fail route "$route exists in the running build" \
      "the running build answered $(route_status "$route_line") for $route: $route_line"
  else
    say_pass route "$route exists in the running build"
  fi
done

if ((commit_failed == 0)); then
  say_pass commit "the running build carries $merge_sha (it runs ${running_commit:-the commit /healthz named})"
else
  say_fail commit "the running build carries $merge_sha" \
    "it runs ${running_commit:-a commit /healthz named none of}"
fi

# ------------------------------------------------------------------------------
# 2. Fleet-gate check (modeled on lib.sh's `fleet_commit` and `carries`).
# ------------------------------------------------------------------------------
fleet_commit_val=""
fleet_waiting=0
fleet_note=""
fetch "$work/healthz" "$base/healthz"
fleet_rc=0
(
  fleet_commit "$code"
  printf '%s\n' "$fleet"
) >"$work/fleet.out" 2>"$work/fleet.err" || fleet_rc=$?
if ((fleet_rc == 0)); then
  fleet_commit_val="$(<"$work/fleet.out")"
  carries_rc=0
  (
    carries "$fleet_commit_val"
    printf '%s %s\n' "$carried" "$compared"
  ) >"$work/carries.out" 2>"$work/carries.err" || carries_rc=$?
  if ((carries_rc == 0)); then
    read -r fleet_carried fleet_compared <"$work/carries.out"
    if [[ "$fleet_carried" == "yes" ]]; then
      say_pass fleet "the fleet serves $fleet_commit_val, which carries $merge_sha ($fleet_compared)"
    else
      fleet_waiting=1
      fleet_note="production's fleet serves $fleet_commit_val, which does not carry $merge_sha (GitHub's compare: $fleet_compared)"
      say_fail fleet "the fleet carries $merge_sha" "$fleet_note"
    fi
  else
    fleet_waiting=1
    fleet_note="$(oneline "$work/carries.out")"
    [[ -n "$fleet_note" ]] || fleet_note="$(oneline "$work/carries.err")"
    say_fail fleet "GitHub confirmed whether fleet commit $fleet_commit_val carries $merge_sha" "$fleet_note"
  fi
elif ((fleet_rc == 3)); then
  fleet_waiting=1
  fleet_note="$(oneline "$work/fleet.out")"
  say_fail fleet "the fleet serves one commit" "$fleet_note"
else
  fleet_waiting=1
  fleet_note="$(oneline "$work/fleet.err")"
  say_fail fleet "GET /healthz answered for fleet check" "$fleet_note"
fi

# ------------------------------------------------------------------------------
# 3. Census read (runs on each look whose commit comparison alone failed).
# ------------------------------------------------------------------------------
census_verdict=""
census_failed=0

read_census() {
  local live_rc=0 live_err="" job_json="" job_state="" job_start="" job_end="" job_image="" job_digest=""
  local gcloud_rc=0 gcloud_err="" filter=""
  local -a gcloud_args=()

  timeout 30 kubectl -n dispatch get job "$census_job" -o json \
    >"$work/census-job.live.json" 2>"$work/census-job.err" </dev/null || live_rc=$?
  live_err="$(oneline "$work/census-job.err")"

  if ((live_rc != 0)) && grep -qiE 'Forbidden|cannot get resource' "$work/census-job.err"; then
    census_verdict="fail: Forbidden: $(scrub_private "$live_err")"
    census_failed=1
    printf 'census verdict: %s\n' "$census_verdict"
    return 0
  fi

  if [[ -n "$census_job_file" ]]; then
    job_json="$census_job_file"
  elif ((live_rc != 0)); then
    if grep -qiE 'NotFound|not found' "$work/census-job.err"; then
      census_verdict="waiting: no census output"
    else
      census_verdict="waiting: the census read failed: $(scrub_private "${live_err:-kubectl exited $live_rc}")"
    fi
    printf 'census verdict: %s\n' "$census_verdict"
    return 0
  else
    job_json="$work/census-job.live.json"
  fi

  if ! jq -e 'type == "object"' "$job_json" >/dev/null 2>"$work/census-jq.err"; then
    census_verdict="waiting: the census read failed: invalid Job JSON: $(oneline "$work/census-jq.err")"
    printf 'census verdict: %s\n' "$census_verdict"
    return 0
  fi

  # The Job's state is its terminal condition alone: Failed=True (a pod failure past backoffLimit,
  # or activeDeadlineSeconds passed, reason DeadlineExceeded) or Complete=True. The counters are no
  # verdict: between retries a Job holds `failed > 0` and `active == 0` and still runs, and
  # `succeeded > 0` can precede Complete. A Job with neither condition still runs, and a running
  # Job, like a completed one, takes the verdict `none`.
  job_state="$(jq -r '
    if any(.status.conditions[]?; .type == "Failed" and .status == "True") then "Failed"
    elif any(.status.conditions[]?; .type == "Complete" and .status == "True") then "Complete"
    else "Running"
    end' "$job_json")"
  job_start="$(jq -r '.status.startTime // .metadata.creationTimestamp // ""' "$job_json")"
  job_end="$(jq -r '.status.completionTime // (first(.status.conditions[]? | select(.type == "Failed" and .status == "True") | .lastTransitionTime) // "")' "$job_json")"
  job_image="$(jq -r '(first(.spec.template.spec.containers[]? | select(.name == "census") | .image) // .spec.template.spec.containers[0].image // "")' "$job_json")"
  if [[ "$job_image" =~ @(sha256:[0-9a-fA-F]+) ]]; then
    job_digest="${BASH_REMATCH[1]}"
  else
    job_digest="none"
  fi

  printf 'census job: %s state=%s start=%s end=%s image_digest=%s\n' \
    "$census_job" "$job_state" "${job_start:-unknown}" "${job_end:-none}" "$job_digest"

  if [[ "$job_state" != "Failed" ]]; then
    census_verdict="none"
    printf 'census verdict: %s\n' "$census_verdict"
    return 0
  fi

  if [[ -n "$census_log_file" ]]; then
    cp "$census_log_file" "$work/census-lines.raw"
  else
    filter="resource.type=\"k8s_container\" AND resource.labels.namespace_name=\"dispatch\" AND resource.labels.container_name=\"census\" AND labels.\"k8s-pod/job-name\"=\"$census_log_job\""
    gcloud_args=(logging read)
    if [[ -n "$job_start" ]]; then
      filter="$filter AND timestamp>=\"$job_start\""
    else
      gcloud_args+=(--freshness=30d)
    fi
    gcloud_args+=("$filter" --project "$census_logging_project" --order=asc --limit=1000 --format='value(textPayload)')
    timeout 60 gcloud "${gcloud_args[@]}" >"$work/census-lines.raw" 2>"$work/gcloud.err" </dev/null || gcloud_rc=$?
    if ((gcloud_rc != 0)); then
      gcloud_err="$(scrub_private "$(oneline "$work/gcloud.err")")"
      if grep -qiE 'PERMISSION_DENIED|Forbidden|does not have permission|not authorized|403' "$work/gcloud.err"; then
        census_verdict="fail: Forbidden: ${gcloud_err:-gcloud exited $gcloud_rc}"
        census_failed=1
      else
        census_verdict="waiting: the census read failed: ${gcloud_err:-gcloud exited $gcloud_rc}"
      fi
      printf 'census verdict: %s\n' "$census_verdict"
      return 0
    fi
  fi

  # Keep only non-blank lines.
  grep -E '[^[:space:]]' "$work/census-lines.raw" >"$work/census-lines.txt" || true
  if [[ ! -s "$work/census-lines.txt" ]]; then
    census_verdict="waiting: no census output"
    printf 'census verdict: %s\n' "$census_verdict"
    return 0
  fi

  local pending_line="" pending_name=""
  if grep -q '^census: REFUSED rehearsal:' "$work/census-lines.txt"; then
    census_verdict="fail: the rehearsal refused"
    census_failed=1
  elif pending_line="$(grep -m 1 '^census: the rehearsal refuses the pending migration ' "$work/census-lines.txt" || true)" && [[ -n "$pending_line" ]]; then
    pending_name="${pending_line#census: the rehearsal refuses the pending migration }"
    pending_name="${pending_name#"${pending_name%%[![:space:]]*}"}"
    pending_name="${pending_name%"${pending_name##*[![:space:]]}"}"
    census_verdict="waiting: a pending migration refused: $pending_name"
  else
    census_verdict="waiting: the census refused"
  fi

  printf 'census verdict: %s\n' "$census_verdict"
  sed 's/^/  /' "$work/census-lines.txt"
}

if ((other_failed == 0 && commit_failed > 0)); then
  printf '\n'
  read_census
fi

# ------------------------------------------------------------------------------
# 4. References plan look (inbound document references statement).
# ------------------------------------------------------------------------------
plan_status=""
plan_line=""

write_references_sql() {
  # Production SQL emitted by `readEdgeRows` (`packages/envoy/internal/dispatch/refs/graph.go`)
  # for `GET /api/v1/references?to=dispatch://<ISSUE>/spec` (Direction "in", Kind "artifact",
  # WholeDocuments false, ExcludeKinds ["part_of"]), with `public.` before each of its 13 tables
  # and views and before no keyword or function name.
  cat >"$work/plan-template.sql" <<'REFERENCES_SQL'
explain (analyze, buffers)
select kind, other_kind, other_id, created_at, source_seq, at_block from (select g.kind, g.from_kind, (case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from public.artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end), g.created_at, g.source_seq, null::text
			from public.graph_edges g where g.to_kind = 'artifact' and g.to_id = (select $1::text) and not (g.kind = 'mentions' and ((g.from_kind = 'artifact' and exists (
		select 1 from public.block_refs b where b.to_kind = g.to_kind and b.to_id = g.to_id
		and b.artifact_id::text = g.from_id)) or (g.from_kind = 'comment' and exists (
		select 1 from public.comment_block_refs b where b.to_kind = g.to_kind and b.to_id = g.to_id
		and b.comment_id::text = g.from_id)) or (g.from_kind = 'message' and exists (
		select 1 from public.message_block_refs b where b.to_kind = g.to_kind and b.to_id = g.to_id
		and b.message_id::text = g.from_id)) or (g.from_kind = 'ask' and exists (
		select 1 from public.ask_block_refs b where b.to_kind = g.to_kind and b.to_id = g.to_id
		and b.ask_id::text = g.from_id)))) and /* visibility predicate: every kind */(((case when g.from_kind = 'block' and ((case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from public.artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end) like 'lens/%') then 'lens_block' else g.from_kind end) not in ('constraint', 'interaction', 'lens', 'lens_block', 'risk') or coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($2::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false) end)
		from public.graph_nodes visible_node where visible_node.kind = (case g.from_kind when 'lens_block' then 'block' else g.from_kind end) and visible_node.id = case g.from_kind when 'artifact' then (select store_artifact.ref_key from public.artifacts store_artifact where store_artifact.id::text = (case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from public.artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end)) else (case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from public.artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end) end), true)) and not (case when (case when g.from_kind = 'block' and ((case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from public.artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end) like 'lens/%') then 'lens_block' else g.from_kind end) in ('constraint', 'lens', 'lens_block', 'risk')
		then exists (with recursive stale_walk (kind, id, below) as (
			select (g.from_kind)::text, ((case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from public.artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end))::text, null::text
			union
			select placed.to_kind, placed.to_id, case when stale_walk.kind = 'lens' then stale_walk.id end
			from stale_walk
			cross join lateral (
				select newest.to_kind, newest.to_id from (
					select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted
			from public.graph_tuples t
			where t.from_kind = (case stale_walk.kind when 'lens_block' then 'block' else stale_walk.kind end) and t.from_id = stale_walk.id and t.kind = 'part_of'
						and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
				) newest
				where newest.asserted
				order by newest.to_kind, newest.to_id
				limit 1
			) placed
			where (case when stale_walk.kind = 'block' and (stale_walk.id like 'lens/%') then 'lens_block' else stale_walk.kind end) in ('constraint', 'lens', 'lens_block', 'risk')
		)
		select 1 from stale_walk stale_foot
		cross join lateral (
			select stale_lens.attributes->>'artifact_id' as recorded
			from public.graph_nodes stale_lens
			where stale_lens.kind = 'lens' and stale_lens.id = stale_foot.below
			offset 0
		) stale_lens
		where (case when stale_foot.kind = 'block' and (stale_foot.id like 'lens/%') then 'lens_block' else stale_foot.kind end) not in ('constraint', 'lens', 'lens_block', 'risk')
		  and stale_lens.recorded is not null
		  and (select stale_row.id::text from public.artifacts stale_row
		       where stale_row.ref_key = split_part(stale_foot.id, '#', 1)) is distinct from stale_lens.recorded) else false end))
			union all
			select g.kind, g.from_kind, g.from_id, g.created_at, g.source_seq, g.to_id
			from (select d.node_id from public.document_blocks d join public.artifacts a on a.id = d.artifact_id where a.ref_key = $1) k (node_id)
			cross join lateral (
				select r.from_kind, r.from_id, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
				from public.refs r where r.to_kind = 'block' and r.to_id = k.node_id
				union all
				select 'block', b.from_node, b.kind, b.to_kind, b.to_id, b.created_at, b.source_seq
				from public.block_refs b where b.to_kind = 'block' and b.to_id = k.node_id
				and (b.to_types is null or block_ref_listed(b.to_types, b.to_id)) and b.node_kind is null
				union all
				select 'comment_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
				from public.comment_block_refs r join public.comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
				where r.to_kind = 'block' and r.to_id = k.node_id and b.position is not null
				union all
				select 'message_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
				from public.message_block_refs r join public.message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
				where r.to_kind = 'block' and r.to_id = k.node_id and b.position is not null
				union all
				select 'ask_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
				from public.ask_block_refs r join public.ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
				where r.to_kind = 'block' and r.to_id = k.node_id and b.position is not null
				union all
				select b.node_kind, b.node_address, b.kind, b.to_kind, b.to_id, newest.at, newest.legacy_source_seq
				from public.block_refs b
				cross join lateral (select distinct on (t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id) t.at, t.legacy_source_seq, t.asserted
			from public.graph_tuples t
			where t.from_kind = b.node_kind and t.from_id = b.node_address and t.kind = b.kind
					and t.to_kind = b.to_kind and t.to_id = b.to_id and t.to_kind <> 'value'
			order by t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.seq desc
				) newest
				where b.to_kind = 'block' and b.to_id = k.node_id and b.node_kind is not null and newest.asserted
				and (b.kind = 'mentions' or block_ref_listed(block_pointer_targets(b.node_address, b.kind), b.to_id))
				and exists (select 1 from public.graph_nodes live
					where live.kind = b.node_kind and live.id = b.node_address and live.state <> 'gone')
				union all
				select (case when newest.from_kind = 'block' and (newest.from_id like 'lens/%') then 'lens_block' else newest.from_kind end),
				       newest.from_id, newest.kind, newest.to_kind, newest.to_id, newest.at, newest.legacy_source_seq
				from (select distinct on (t.kind, t.from_kind, t.from_id) t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.at, t.legacy_source_seq, t.asserted
			from public.graph_tuples t
			where t.to_kind = 'block' and t.to_id = k.node_id
					and (t.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by') or t.kind in ('part_of', 'authored_by') and (t.from_kind in ('interaction', 'lens', 'risk', 'constraint') or t.from_kind = 'block' and (t.from_id like 'lens/%')))
			order by t.kind, t.from_kind, t.from_id, t.seq desc
				) newest
				where newest.asserted and exists (select 1 from public.graph_nodes live
					where live.kind = newest.from_kind and live.id = newest.from_id and live.state <> 'gone')
			) g (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq)
			where not (g.kind = 'mentions' and ((g.from_kind = 'artifact' and exists (
		select 1 from public.block_refs b where b.to_kind = g.to_kind and b.to_id = g.to_id
		and b.artifact_id::text = g.from_id)) or (g.from_kind = 'comment' and exists (
		select 1 from public.comment_block_refs b where b.to_kind = g.to_kind and b.to_id = g.to_id
		and b.comment_id::text = g.from_id)) or (g.from_kind = 'message' and exists (
		select 1 from public.message_block_refs b where b.to_kind = g.to_kind and b.to_id = g.to_id
		and b.message_id::text = g.from_id)) or (g.from_kind = 'ask' and exists (
		select 1 from public.ask_block_refs b where b.to_kind = g.to_kind and b.to_id = g.to_id
		and b.ask_id::text = g.from_id)))) and /* visibility predicate: every kind */(((case when g.from_kind = 'block' and ((case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from public.artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end) like 'lens/%') then 'lens_block' else g.from_kind end) not in ('constraint', 'interaction', 'lens', 'lens_block', 'risk') or coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($2::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false) end)
		from public.graph_nodes visible_node where visible_node.kind = (case g.from_kind when 'lens_block' then 'block' else g.from_kind end) and visible_node.id = case g.from_kind when 'artifact' then (select store_artifact.ref_key from public.artifacts store_artifact where store_artifact.id::text = (case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from public.artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end)) else (case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from public.artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end) end), true)) and not (case when (case when g.from_kind = 'block' and ((case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from public.artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end) like 'lens/%') then 'lens_block' else g.from_kind end) in ('constraint', 'lens', 'lens_block', 'risk')
		then exists (with recursive stale_walk (kind, id, below) as (
			select (g.from_kind)::text, ((case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from public.artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end))::text, null::text
			union
			select placed.to_kind, placed.to_id, case when stale_walk.kind = 'lens' then stale_walk.id end
			from stale_walk
			cross join lateral (
				select newest.to_kind, newest.to_id from (
					select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted
			from public.graph_tuples t
			where t.from_kind = (case stale_walk.kind when 'lens_block' then 'block' else stale_walk.kind end) and t.from_id = stale_walk.id and t.kind = 'part_of'
						and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
				) newest
				where newest.asserted
				order by newest.to_kind, newest.to_id
				limit 1
			) placed
			where (case when stale_walk.kind = 'block' and (stale_walk.id like 'lens/%') then 'lens_block' else stale_walk.kind end) in ('constraint', 'lens', 'lens_block', 'risk')
		)
		select 1 from stale_walk stale_foot
		cross join lateral (
			select stale_lens.attributes->>'artifact_id' as recorded
			from public.graph_nodes stale_lens
			where stale_lens.kind = 'lens' and stale_lens.id = stale_foot.below
			offset 0
		) stale_lens
		where (case when stale_foot.kind = 'block' and (stale_foot.id like 'lens/%') then 'lens_block' else stale_foot.kind end) not in ('constraint', 'lens', 'lens_block', 'risk')
		  and stale_lens.recorded is not null
		  and (select stale_row.id::text from public.artifacts stale_row
		       where stale_row.ref_key = split_part(stale_foot.id, '#', 1)) is distinct from stale_lens.recorded) else false end)) and /* visibility predicate: block */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false)
		from public.graph_nodes visible_node where visible_node.kind = 'block' and visible_node.id = g.to_id), true) and true))
		as e (kind, other_kind, other_id, created_at, source_seq, at_block) where true and not (kind = any($3)) order by created_at desc, kind, other_kind, other_id, at_block;
REFERENCES_SQL

  awk -v target="$plan_target" '{
    gsub(/\$1/, "\x27" target "\x27")
    gsub(/\$2/, "null")
    gsub(/\$3/, "\x27{part_of}\x27")
    print
  }' "$work/plan-template.sql" >"$work/plan.sql"
  if grep -qE '\$[123]([^0-9]|$)' "$work/plan.sql"; then
    refuse plan "substitute literal parameters in the references query" "an unsubstituted parameter remained"
  fi
}

extract_plan_command() {
  local doc_source="${PLAN_READ_DOC_PATH}?ref=main"
  if [[ -n "${PLAN_READ_COMMAND:-}" ]]; then
    printf '%s\n' "$PLAN_READ_COMMAND" >"$work/plan-cmd-template.sh"
    return 0
  fi

  if ! gh api "$doc_source" -H 'Accept: application/vnd.github.raw' >"$work/reads.md" 2>"$work/reads.err" </dev/null || [[ ! -s "$work/reads.md" ]]; then
    plan_status="waiting"
    plan_line="references plan: waiting: could not read $doc_source ($(oneline "$work/reads.err"))"
    return 1
  fi

  # Extract the first ```sh code block under `### Dispatch's database`.
  awk '
    /^### Dispatch\x27s database[[:space:]]*$/ { in_sec = 1; next }
    in_sec && /^#+[[:space:]]/ { exit }
    in_sec && !in_blk && /^```sh[[:space:]]*$/ { in_blk = 1; found = 1; next }
    in_blk && /^```[[:space:]]*$/ { exit }
    in_blk { print }
    END { if (!found) exit 3 }
  ' "$work/reads.md" >"$work/plan-cmd-template.sh" || {
    plan_status="waiting"
    plan_line="references plan: waiting: no read login"
    return 1
  }

  if ! grep -q '^[[:space:]]*<query>[[:space:]]*$' "$work/plan-cmd-template.sh"; then
    plan_status="waiting"
    plan_line="references plan: waiting: no read login"
    return 1
  fi
  return 0
}

run_references_plan() {
  if ! extract_plan_command; then
    printf '%s\n' "$plan_line"
    return 0
  fi

  write_references_sql
  printf 'references plan query (target=%s):\n' "$plan_target"
  sed 's/^/  /' "$work/plan.sql"

  local uses_placeholder=0
  if grep -q '^[[:space:]]*<query>[[:space:]]*$' "$work/plan-cmd-template.sh"; then
    uses_placeholder=1
    awk -v sqlfile="$work/plan.sql" '
      /^[[:space:]]*<query>[[:space:]]*$/ {
        while ((getline line < sqlfile) > 0) print line
        close(sqlfile)
        next
      }
      { print }
    ' "$work/plan-cmd-template.sh" >"$work/plan-cmd.sh"
  else
    cp "$work/plan-cmd-template.sh" "$work/plan-cmd.sh"
  fi

  local attempt=0 rc=0
  while :; do
    attempt=$((attempt + 1))
    rc=0
    if ((uses_placeholder)); then
      bash "$work/plan-cmd.sh" >"$work/plan.out" 2>"$work/plan.err" </dev/null || rc=$?
    else
      bash "$work/plan-cmd.sh" >"$work/plan.out" 2>"$work/plan.err" <"$work/plan.sql" || rc=$?
    fi
    cat "$work/plan.out" "$work/plan.err" >"$work/plan.both"
    if grep -qi 'too many connections for role' "$work/plan.both"; then
      if ((attempt <= 4)); then
        printf 'references plan: attempt %d hit too many connections for role; waiting 30 s\n' "$attempt"
        sleep 30
        continue
      fi
      plan_status="waiting"
      plan_line="references plan: waiting: too many connections for role (after $attempt attempts)"
      printf '%s\n' "$plan_line"
      return 0
    fi
    break
  done

  if grep -qi 'canceling statement due to statement timeout' "$work/plan.both"; then
    plan_status="fail"
    plan_line="references plan: fail: canceling statement due to statement timeout"
    printf '%s\n' "$plan_line"
    return 0
  fi

  if ((rc != 0)); then
    local err_note=""
    err_note="$(scrub_private "$(oneline "$work/plan.err")")"
    [[ -n "$err_note" ]] || err_note="$(scrub_private "$(oneline "$work/plan.out")")"
    plan_status="fail"
    plan_line="references plan: fail: plan read exited $rc: ${err_note:-no output}"
    printf '%s\n' "$plan_line"
    return 0
  fi

  printf 'references plan output:\n'
  sed 's/^/  /' "$work/plan.out"

  # Parse top node actual rows, top node shared buffer hits/reads (before first `->` child or
  # Planning/Execution lines), and Execution Time.
  local parsed="" top_found="" top_rows="" top_hits="" top_reads="" exec_time=""
  parsed="$(awk '
    BEGIN { found = 0; in_top = 0; rows = ""; hits = 0; reads = 0; exec_t = "unknown" }
    {
      line = $0
      if (!found && match(line, /\(actual [^)]*rows=([0-9]+(\.[0-9]+)?)/)) {
        seg = substr(line, RSTART, RLENGTH)
        sub(/^.*rows=/, "", seg)
        rows = seg
        found = 1
        in_top = 1
        next
      }
      if (in_top) {
        if (line ~ /^[[:space:]]*->/ || line ~ /^[[:space:]]*(Planning|Execution|Settings|Query Identifier|JIT|Triggers)/) {
          in_top = 0
        } else if (line ~ /^[[:space:]]*Buffers:/) {
          shared = line
          sub(/^.*Buffers:[[:space:]]*/, "", shared)
          if (shared ~ /^shared[[:space:]]/) {
            sub(/,.*$/, "", shared)
            if (match(shared, /hit=([0-9]+)/)) {
              h = substr(shared, RSTART + 4, RLENGTH - 4)
              hits = h + 0
            }
            if (match(shared, /read=([0-9]+)/)) {
              r = substr(shared, RSTART + 5, RLENGTH - 5)
              reads = r + 0
            }
          }
        }
      }
      if (match(line, /Execution Time:[[:space:]]*[0-9]+(\.[0-9]+)?[[:space:]]*ms/)) {
        et = substr(line, RSTART, RLENGTH)
        sub(/^Execution Time:[[:space:]]*/, "", et)
        gsub(/[[:space:]]+/, " ", et)
        exec_t = et
      }
    }
    END {
      printf "%d\t%s\t%d\t%d\t%s\n", found, rows, hits, reads, exec_t
    }
  ' "$work/plan.out")"
  IFS=$'\t' read -r top_found top_rows top_hits top_reads exec_time <<<"$parsed"

  if [[ "$top_found" != "1" || -z "$top_rows" ]]; then
    plan_status="fail"
    plan_line="references plan: fail: could not parse top node from EXPLAIN (ANALYZE, BUFFERS) output"
    printf '%s\n' "$plan_line"
    return 0
  fi

  printf 'references plan summary: rows=%s shared_hit=%s shared_read=%s bound=%s execution_time=%s\n' \
    "$top_rows" "$top_hits" "$top_reads" "$plan_bound" "$exec_time"

  if awk -v r="$top_rows" 'BEGIN { exit !(r + 0 == 0) }'; then
    plan_status="fail"
    plan_line="references plan: fail: the top node read no row"
  elif ((top_hits >= plan_bound)); then
    plan_status="fail"
    plan_line="references plan: fail: ${top_hits} shared buffers hit, at or above ${plan_bound}"
  else
    plan_status="pass"
    plan_line="references plan: pass: ${top_hits} shared buffers hit, under ${plan_bound} (rows=${top_rows}, shared_read=${top_reads}, execution_time=${exec_time})"
  fi
  printf '%s\n' "$plan_line"
}

printf '\n'
run_references_plan

# ------------------------------------------------------------------------------
# 5. Final verdict for c-production (exit 0 passed, 1 failed, 3 waiting).
# ------------------------------------------------------------------------------
printf '\n'
printf 'running build: %s\n' "${running_commit:-unknown: /healthz named no commit}"
printf 'fleet commit: %s\n' "${fleet_commit_val:-none}"
printf 'merge commit (MERGE_SHA): %s\n' "$merge_sha"

fail_reasons=()
if ((other_failed > 0)); then
  fail_reasons+=("$other_failed non-commit assertion(s) of the check script failed")
fi
if ((census_failed > 0)); then
  fail_reasons+=("census verdict: $census_verdict")
fi
if [[ "$plan_status" == "fail" ]]; then
  fail_reasons+=("$plan_line")
fi

wait_reasons=()
if ((commit_failed > 0)); then
  wait_reasons+=("the commit comparison failed")
fi
if ((fleet_waiting > 0)); then
  wait_reasons+=("${fleet_note:-fleet does not serve MERGE_SHA}")
fi
if [[ -n "$census_verdict" && "$census_verdict" == waiting:* ]]; then
  wait_reasons+=("census verdict: $census_verdict")
fi
if [[ "$plan_status" == "waiting" ]]; then
  wait_reasons+=("$plan_line")
fi

if ((${#fail_reasons[@]} > 0)); then
  if ((commit_failed > 0 || fleet_waiting > 0)); then
    printf "the running build does not carry this tree's merge.\n"
  else
    printf "the running build carries this tree's merge.\n"
  fi
  joined_fail="$(printf '%s; ' "${fail_reasons[@]}")"
  printf 'c-production: fail: %s\n' "${joined_fail%; }"
  exit 1
fi

if ((${#wait_reasons[@]} > 0)); then
  if ((commit_failed > 0 || fleet_waiting > 0)); then
    printf "the running build does not carry this tree's merge.\n"
  else
    printf "the running build carries this tree's merge.\n"
  fi
  now_s="$(now)"
  next_look="$(stamp $((now_s + next_look_seconds)))"
  printf 'next look: %s\n' "$next_look"
  printf "report that time as wake_at on every look but the last. The final look, which starts at\n"
  printf "the check's own bound, takes a pending with no wake_at, and a time there is refused\n"
  printf "CHECK_WAKE_UNEXPECTED. This driver cannot tell which look it is; the task that opened\n"
  printf "the look says so.\n"
  joined_wait="$(printf '%s; ' "${wait_reasons[@]}")"
  printf 'c-production: waiting: %s\n' "${joined_wait%; }"
  exit 3
fi

printf "the running build carries this tree's merge.\n"
printf 'c-production: pass: %s; %s\n' "$last_line" "$plan_line"
exit 0
