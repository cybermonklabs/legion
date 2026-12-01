#!/usr/bin/env bash
# Measures in production the time the server takes to answer the issue list filtered by a priority
# (the check c-both-plans-production): the p90 of the access log's `elapsed_ms` over 200 reads of
# each of three requests this script sends itself, read back from the deployment's container logs.
#
# Inputs: DISPATCH_URL (the deployed Dispatch), DISPATCH_TOKEN or DISPATCH_TOKEN_FILE (an agent
# bearer, read here and never printed), MERGE_SHA (the merge commit the fleet must carry) and
# LOGGING_PROJECT (the project that holds the deployment's container logs). An earlier look's
# values, each printed on the line that ends that look: FLEET_SINCE and FLEET_COMMIT, which a look
# counts from only where the log does not say when the fleet began to serve its commit; and
# PROBE_ID, PROBE_AT and PROBE_STOPPED, all three or none, with which the look sends nothing and
# reads back that probe's lines. BEFORE_DEPLOY=1, which only the check's negative control sets,
# turns each test of a commit around and skips the three-hour wait.
#
# What this checks is the time the server takes to answer ONE request for the issue list filtered by
# a priority: each form is one page, and no request here reads the list to its end, since /api/v2
# pages every list. `page` is `limit=50`, `open` adds `open=true` and asks the biggest page the route
# serves, `limit=250`, and `wide` is that biggest page with no `open` (where /api/v1 answered the same
# query as one unpaged list). The lines a look reads back are those of route /api/v2/issues, and of
# /api/v1/issues too: the probe an earlier look sent while /api/v1 was the route it read (PROBE_ID,
# PROBE_AT and PROBE_STOPPED) lies in the log under that route, and it named `wide` `whole`, in its
# User-Agent and in PROBE_STOPPED, which is read as `wide`. The one list this script reads to its
# end is the priorities, to pick the priority with the most open issues, page by page as the
# dashboard reads such a list (`read_priorities`).
#
# A look: /healthz's `fleet_commit` must carry MERGE_SHA by GitHub's compare (`identical` or
# `ahead`), or with PROBE_ID the commit inside the probe id must; the fleet must have served that
# commit for three hours since FLEET_SINCE; then 200 reads of each form, one at a time, of the
# priority with the most open issues - the page of 50 (`page`), the open page of 250 (`open`), the
# page of 250 (`wide`) - each with the User-Agent `priority-list-production/<probe id>/<form>`, until 21
# reads of one form took over 1,000 ms by curl's `time_total`; then the probe's lines from `gcloud
# logging read`, read again every 30 s for at most 10 minutes; and each form's p90, the value at
# rank ceil(0.9 n).
#
# FLEET_SINCE is the start of a look's three hours, which this look waits out before it sends its
# probe. The server writes the line
# `msg="dispatch: every live server process serves one build; announced it"` once, when every live
# server process serves one build (packages/envoy/internal/dispatch/startup/started.go), and the
# look reads the newest such line of the deployment's container logs over the 7 days before now.
# Where that line's `commit` field names the fleet's commit, a look's three hours start at the
# moment the fleet began to serve it: FLEET_SINCE is the time of that log entry, a fraction of a
# second counted as a whole one. Where it names another commit, or the log holds no such line,
# FLEET_SINCE is the earlier look's value where FLEET_COMMIT is the fleet's commit, and now
# otherwise.
#
# Output: `priority <id>: <n> open issues`, a line per form with curl's p90, `PROBE_ID=<id>
# PROBE_AT=<time> PROBE_STOPPED=<none or form:reads>`, and a line per form from the log: `<form>:
# p90 N ms over M reads, at most 200 ms` (only with all 200 lines) or `..., over 200 ms`, `<form>:
# not read`, or `<form>: stopped after M reads, K of them over 200 ms on the server`. A look that
# waits for the fleet's three hours ends on `production's fleet serves <commit>, and its three
# hours start at <FLEET_SINCE>: read again at or after <FLEET_SINCE + 3 h> with
# FLEET_SINCE=<FLEET_SINCE> FLEET_COMMIT=<commit>`, and one that waits for the probe's lines on
# `read again at or after <time> with ...`, each naming what the next look takes. A look that
# waits for the fleet to carry the merge ends on a line of its own that says which: the fleet
# serves no one commit, it does not (or, with BEFORE_DEPLOY=1, it does) carry MERGE_SHA, GitHub
# did not answer, or GitHub's compare says neither way. That line names no value: the next look
# takes the inputs this one took.
#
# Exit codes: 0 every form at most 200 ms; 1 a form over 200 ms, a line whose status is not 200,
# or a first answer that holds no issue; 2 the look cannot measure (an input unset or malformed, a
# first answer that is not 200, a `gcloud logging read` that fails, an announcement of the fleet's
# commit whose entry holds no time as Logging writes one, no line of the probe after 10 minutes, a
# probe id of another build); 3 a look that waits. Exit 1 comes before exit 3.

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=<deployed Dispatch> DISPATCH_TOKEN=<agent bearer> MERGE_SHA=<merge commit> \
         LOGGING_PROJECT=<project of the container logs> [FLEET_SINCE=<time> FLEET_COMMIT=<commit>] \
         [PROBE_ID=<id> PROBE_AT=<time> PROBE_STOPPED=<value>] [BEFORE_DEPLOY=1] \
         priority-list-production.sh
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN; each time as
       this script prints one, YYYY-MM-DDTHH:MM:SSZ)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL MERGE_SHA LOGGING_PROJECT
read_bearer
require_commands curl gcloud gh jq od sleep sort

# shellcheck disable=SC2031 # the DISPATCH_URL `cli` exports is its own; this one is the caller's
readonly base="${DISPATCH_URL%/}"
readonly merge="$MERGE_SHA"
[[ "$merge" =~ ^[0-9a-f]{40}$ ]] || cannot_measure "MERGE_SHA is $merge, not a commit's 40 hex digits"
case "${BEFORE_DEPLOY:-}" in
  '') before_deploy=0 ;;
  1) before_deploy=1 ;;
  *) cannot_measure "BEFORE_DEPLOY is $BEFORE_DEPLOY: only 1 sets it" ;;
esac
readonly before_deploy

readonly forms=(page open wide)
declare -rA title=([page]='the page of 50' [open]='the open page of 250' [wide]='the page of 250')
readonly reads_per_form=200 stop_after=21 slow_read_us=1000000 bound_ms=200
readonly max_time_s=60 fleet_wait_s=10800 log_window_s=7200 log_pause_s=30 log_pauses=20
readonly agent_prefix=priority-list-production

work_dir
trap 'rm -rf "$work"' EXIT
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

now() { date -u +%s; }

# fetch OUT URL [CURL-ARGS...]: one GET of URL, its body in OUT. Sets `code`, 000 where no answer
# came, and `elapsed_us`, curl's time_total in microseconds, the whole --max-time where curl wrote
# none.
fetch() {
  local out="$1" url="$2" total=''
  shift 2
  curl --compressed --max-time "$max_time_s" -sS -o "$out" -w '%{http_code} %{time_total}\n' \
    "$@" "$url" >"$work/written" 2>"$work/curl" </dev/null || true
  read -r code total <"$work/written" || true
  [[ "$code" =~ ^[0-9]{3}$ ]] || code=000
  if [[ "$total" =~ ^([0-9]+)\.([0-9]+)$ ]]; then
    local fraction="${BASH_REMATCH[2]}000000"
    elapsed_us=$((10#${BASH_REMATCH[1]} * 1000000 + 10#${fraction:0:6}))
  elif [[ "$total" =~ ^[0-9]+$ ]]; then
    elapsed_us=$((10#$total * 1000000))
  else
    elapsed_us=$((max_time_s * 1000000))
  fi
}

# read_priorities: every live priority of GET /api/v2/priorities into $work/priorities as one answer
# with all of them in `items`. The route pages its list (limit 0 to 200), and a priority made or
# ended joins or leaves it during the read, so it is read as the dashboard reads such a list (`by key`,
# web/src/api/whole-list.ts): every page at the present, each priority kept once by its id, and the
# read begins again, at most three more times, when a page holds an id an earlier page held, a later
# page's `total` differs from the first page's, or the priorities kept differ in number from `total`.
read_priorities() {
  local attempt offset count total first_total repeats changed
  for ((attempt = 0; attempt <= 3; attempt++)); do
    offset=0 first_total='' changed=0
    printf '{"items":[]}' >"$work/priorities"
    while :; do
      fetch "$work/page" "$base/api/v2/priorities?limit=200&offset=$offset" -H "@$work/auth"
      [[ "$code" == 200 ]] ||
        cannot_measure "GET /api/v2/priorities answered HTTP $code: $(head -c 300 "$work/page" 2>/dev/null)"
      count="$(jq '.items | length' "$work/page" 2>/dev/null)" || count=''
      total="$(jq '.total' "$work/page" 2>/dev/null)" || total=''
      [[ "$count" =~ ^[0-9]+$ && "$total" =~ ^[0-9]+$ ]] ||
        cannot_measure "GET /api/v2/priorities answered no page of priorities: $(head -c 300 "$work/page")"
      [[ -n "$first_total" ]] || first_total="$total"
      [[ "$total" == "$first_total" ]] || changed=1
      repeats="$(jq -s '[.[0].items[].id] as $held | [.[1].items[].id | select(. as $id | $held | index($id))] | length' \
        "$work/priorities" "$work/page")"
      ((repeats == 0)) || changed=1
      jq -s '{items: (.[0].items + .[1].items)}' "$work/priorities" "$work/page" >"$work/priorities.next"
      mv "$work/priorities.next" "$work/priorities"
      offset=$((offset + count))
      ((count > 0 && offset < first_total)) || break
    done
    if ((changed == 0)) && [[ "$(jq '.items | length' "$work/priorities")" == "$first_total" ]]; then return 0; fi
  done
  cannot_measure "GET /api/v2/priorities changed under the read in each of 4 reads, or its pages did not add up to its total"
}

# A look holds that the commit it measures carries MERGE_SHA, and BEFORE_DEPLOY=1 that it does not.
if ((before_deploy)); then wanted=no; else wanted=yes; fi
readonly wanted

if [[ -n "${PROBE_ID:-}${PROBE_AT:-}${PROBE_STOPPED:-}" ]]; then
  # A look that reads back an earlier probe: it sends nothing.
  [[ -n "${PROBE_ID:-}" && -n "${PROBE_AT:-}" && -n "${PROBE_STOPPED:-}" ]] ||
    cannot_measure "PROBE_ID, PROBE_AT and PROBE_STOPPED come together, as the line that ends a look prints them"
  [[ "$PROBE_ID" =~ ^([0-9a-f]{40})/[0-9a-f]{16}$ ]] ||
    cannot_measure "PROBE_ID is $PROBE_ID, not a commit's 40 hex digits, a slash and 16 hex digits"
  probe_commit="${BASH_REMATCH[1]}"
  probe_id="$PROBE_ID"
  probe_at="$PROBE_AT"
  epoch PROBE_AT
  probe_at_s="$epoch_s"
  stopped="$PROBE_STOPPED"
  if [[ "$stopped" =~ ^(page|open|wide|whole):([0-9]+)$ ]]; then
    ((10#${BASH_REMATCH[2]} >= stop_after && 10#${BASH_REMATCH[2]} <= reads_per_form)) ||
      cannot_measure "PROBE_STOPPED is $stopped: a probe stops after $stop_after to $reads_per_form reads of a form"
    stopped="${stopped/#whole:/wide:}"
  elif [[ "$stopped" != none ]]; then
    cannot_measure "PROBE_STOPPED is $stopped, not none or a form and the reads sent of it, as page:21"
  fi
  carries "$probe_commit"
  if [[ "$carried" != "$wanted" ]]; then
    if [[ "$carried" == yes ]]; then relation='carries'; else relation='does not carry'; fi
    cannot_measure "probe $probe_id read $probe_commit, which $relation $merge (GitHub's compare: $compared)${BEFORE_DEPLOY:+ under BEFORE_DEPLOY=1}: it read another build"
  fi
  printf 'PROBE_ID given: this look sends nothing and reads back the lines of probe %s\n' "$probe_id"
else
  # First: the commit every live server process serves, and whether it carries the merge.
  fetch "$work/healthz" "$base/healthz"
  fleet_commit "$code"
  readonly fleet
  carries "$fleet"
  if [[ "$carried" != "$wanted" ]]; then
    if [[ "$carried" == yes ]]; then
      printf "production's fleet serves %s, which carries %s (GitHub's compare: %s), and BEFORE_DEPLOY=1 measures a fleet that does not\n" \
        "$fleet" "$merge" "$compared"
    else
      printf "production's fleet serves %s, which does not carry %s (GitHub's compare: %s)\n" \
        "$fleet" "$merge" "$compared"
    fi
    exit 3
  fi

  # Second: the fleet has served that commit for three hours, which BEFORE_DEPLOY=1 skips.
  if ((before_deploy)); then
    printf "production's fleet serves %s, which does not carry %s (GitHub's compare: %s): BEFORE_DEPLOY=1 measures it\n" \
      "$fleet" "$merge" "$compared"
  else
    now_s="$(now)"
    fleet_since "$now_s"
    fleet_waits "$now_s" "$fleet_wait_s"
  fi

  # Third: the priority with the most open issues, and the probe's reads of it.
  read_priorities
  largest="$(jq -r '[.items[]? | {id, open: ([.work.by_status[]?] | add // 0)}]
    | sort_by(-.open) | .[0] // empty | "\(.id) \(.open)"' "$work/priorities" 2>/dev/null)" || largest=''
  read -r priority open_issues <<<"$largest" || true
  [[ -n "${priority:-}" && "${open_issues:-0}" =~ ^[1-9][0-9]*$ ]] ||
    cannot_measure "no live priority has an open issue: $(head -c 300 "$work/priorities")"
  readonly priority open_issues
  printf 'priority %s: %s open issues\n' "$priority" "$open_issues"

  probe_id="$fleet/$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
  [[ "$probe_id" =~ ^[0-9a-f]{40}/[0-9a-f]{16}$ ]] || cannot_measure "no probe id could be made: $probe_id"
  quoted="$(q "$priority")"
  declare -rA path=(
    [page]="/api/v2/issues?advances=$quoted&limit=50"
    [open]="/api/v2/issues?advances=$quoted&open=true&limit=250"
    [wide]="/api/v2/issues?advances=$quoted&limit=250"
  )
  probe_at_s=$(($(now) - 60))
  probe_at="$(stamp "$probe_at_s")"
  stopped=none
  declare -A client_reads=()
  for form in "${forms[@]}"; do
    [[ "$stopped" == none ]] || break
    slow=0
    : >"$work/client-$form"
    for ((i = 1; i <= reads_per_form; i++)); do
      fetch "$work/body" "$base${path[$form]}" -H "@$work/auth" -A "$agent_prefix/$probe_id/$form"
      client_reads[$form]=$i
      if ((i == 1)); then
        [[ "$code" == 200 ]] ||
          cannot_measure "${title[$form]}: the first answer of GET ${path[$form]} is HTTP $code, not 200: $(head -c 300 "$work/body" 2>/dev/null)"
        issues="$(jq '.items | length' "$work/body" 2>/dev/null)" ||
          issues=0
        if [[ ! "$issues" =~ ^[0-9]+$ ]] || ((issues == 0)); then
          printf '%s: the first answer of GET %s holds no issue, so its time shows nothing\n' \
            "${title[$form]}" "${path[$form]}"
          exit 1
        fi
      fi
      printf '%d\n' $((elapsed_us / 1000)) >>"$work/client-$form"
      ((elapsed_us <= slow_read_us)) || slow=$((slow + 1))
      if ((slow >= stop_after)); then
        stopped="$form:$i"
        break
      fi
    done
  done
  for form in "${forms[@]}"; do
    if [[ -n "${client_reads[$form]:-}" ]]; then
      printf "%s by curl's clock: p90 %s ms over %d reads\n" \
        "${title[$form]}" "$(p90 "$work/client-$form")" "${client_reads[$form]}"
    else
      printf "%s by curl's clock: not read\n" "${title[$form]}"
    fi
  done
  printf 'PROBE_ID=%s PROBE_AT=%s PROBE_STOPPED=%s\n' "$probe_id" "$probe_at" "$stopped"
fi
readonly probe_id probe_at probe_at_s stopped

# What the probe sent of each form: 200 of each before the one that stopped, the reads sent of that
# one, and none after it.
declare -A sent=()
stopped_form=''
[[ "$stopped" == none ]] || stopped_form="${stopped%%:*}"
readonly stopped_form
after_stop=0
for form in "${forms[@]}"; do
  if ((after_stop)); then
    sent[$form]=0
  elif [[ "$form" == "$stopped_form" ]]; then
    sent[$form]="$((10#${stopped#*:}))"
    after_stop=1
  else
    sent[$form]=$reads_per_form
  fi
done

# Fourth: the probe's lines in the container logs, from PROBE_AT to two hours after it.
printf -v log_until 'timestamp<="%s"' "$(stamp $((probe_at_s + log_window_s)))"
readonly log_terms=(
  "textPayload:\"user_agent=$agent_prefix/$probe_id/\""
  "timestamp>=\"$probe_at\""
  "$log_until"
)
readonly agent_field=" user_agent=$agent_prefix/$probe_id/(page|open|wide|whole) "
readonly status_field=' status=([0-9]+) ' elapsed_field=' elapsed_ms=([0-9]+) '

# read_log: the probe's lines the log holds now. For each form it sets `held` (its lines), `over`
# (those over 200 ms), `failed_status` (those whose status is not 200), `statuses` (those
# statuses) and `values` (each line's elapsed_ms, one a line).
declare -A held=() over=() failed_status=() statuses=() values=()
read_log() {
  local line form status elapsed
  local -a lines
  access_log "${log_terms[@]}"
  for form in "${forms[@]}"; do
    held[$form]=0 over[$form]=0 failed_status[$form]=0 statuses[$form]='' values[$form]=''
  done
  mapfile -t lines <"$work/log"
  for line in "${lines[@]}"; do
    line=" $line "
    [[ "$line" == *' msg="dispatch: request" '* && "$line" == *' method=GET '* &&
      ("$line" == *' route=/api/v1/issues '* || "$line" == *' route=/api/v2/issues '*) && "$line" =~ $agent_field ]] || continue
    form="${BASH_REMATCH[1]/whole/wide}"
    [[ "$line" =~ $status_field ]] || cannot_measure "a line of probe $probe_id holds no status:$line"
    status=$((10#${BASH_REMATCH[1]}))
    [[ "$line" =~ $elapsed_field ]] || cannot_measure "a line of probe $probe_id holds no elapsed_ms:$line"
    elapsed=$((10#${BASH_REMATCH[1]}))
    values[$form]+="$elapsed"$'\n'
    held[$form]=$((held[$form] + 1))
    ((elapsed <= bound_ms)) || over[$form]=$((over[$form] + 1))
    if ((status != 200)); then
      failed_status[$form]=$((failed_status[$form] + 1))
      statuses[$form]="${statuses[$form]:+${statuses[$form]} }$status"
    fi
  done
}

# complete: whether the log holds as many lines of each form as the probe sent.
complete() {
  local form
  for form in "${forms[@]}"; do
    ((held[$form] >= sent[$form])) || return 1
  done
}

read_log
pauses=0
until complete || ((pauses >= log_pauses)); do
  sleep "$log_pause_s"
  pauses=$((pauses + 1))
  read_log
done
for form in "${forms[@]}"; do
  printf '%s' "${values[$form]}" >"$work/elapsed-$form"
done
((held[page] + held[open] + held[wide] > 0)) ||
  cannot_measure "no line of probe $probe_id reached the log in $((log_pause_s * log_pauses / 60)) minutes: its User-Agent header did not reach it"
printf 'the log holds lines of probe %s: %d of the page of 50, %d of the open page of 250, %d of the page of 250\n' \
  "$probe_id" "${held[page]}" "${held[open]}" "${held[wide]}"

# Fifth: each form's p90 by the server's clock.
# form_over: the p90 of `form`, `value`, is over the bound, which fails the look.
form_over() {
  printf '%s: p90 %d ms over %d reads, over %d ms\n' \
    "${title[$form]}" "$value" "${held[$form]}" "$bound_ms"
  failed=1
}
failed=0 missing=0 restart=0
for form in "${forms[@]}"; do
  name="${title[$form]}"
  if ((sent[$form] == 0)); then
    printf '%s: not read\n' "$name"
    continue
  fi
  if ((held[$form] == 0)); then
    printf '%s: none of the %d reads sent is in the log\n' "$name" "${sent[$form]}"
    missing=1
    continue
  fi
  if [[ "$form" == "$stopped_form" ]]; then
    # 21 lines over 200 ms put the p90 of any 200 reads over 200 ms; fewer say the network was
    # slow and the server was not, and a new probe is owed.
    if ((over[$form] >= stop_after)); then
      value="$(p90 "$work/elapsed-$form")"
      form_over
    elif ((held[$form] < sent[$form])); then
      printf '%s: %d of the %d reads sent are in the log\n' "$name" "${held[$form]}" "${sent[$form]}"
      missing=1
    else
      printf '%s: stopped after %d reads, %d of them over %d ms on the server\n' \
        "$name" "${sent[$form]}" "${over[$form]}" "$bound_ms"
      restart=1
    fi
  elif ((held[$form] >= sent[$form])); then
    value="$(p90 "$work/elapsed-$form")"
    if ((value > bound_ms)); then
      form_over
    else
      printf '%s: p90 %d ms over %d reads, at most %d ms\n' \
        "$name" "$value" "${held[$form]}" "$bound_ms"
    fi
  elif ((over[$form] >= stop_after)); then
    # The lines still missing cannot bring the p90 of 200 reads back to 200 ms.
    value="$(p90 "$work/elapsed-$form")"
    form_over
  else
    printf '%s: %d of the %d reads sent are in the log\n' "$name" "${held[$form]}" "${sent[$form]}"
    missing=1
  fi
  if ((failed_status[$form] > 0)); then
    printf '%s: %d of its lines answered a status other than 200 (%s)\n' \
      "$name" "${failed_status[$form]}" "${statuses[$form]}"
    failed=1
  fi
done

((failed == 0)) || exit 1
if ((missing)); then
  now_s="$(now)"
  if ((now_s < probe_at_s + log_window_s)); then
    printf 'read again at or after %s with PROBE_ID=%s PROBE_AT=%s PROBE_STOPPED=%s\n' \
      "$(stamp $((now_s + 600)))" "$probe_id" "$probe_at" "$stopped"
  else
    printf 'the lines of probe %s the log lacks are lost: two hours have passed since PROBE_AT\n' "$probe_id"
    printf 'read again at or after %s with no PROBE_ID\n' "$(stamp $((now_s + 3600)))"
  fi
  exit 3
fi
if ((restart)); then
  printf 'read again at or after %s with no PROBE_ID\n' "$(stamp $(($(now) + 3600)))"
  exit 3
fi
