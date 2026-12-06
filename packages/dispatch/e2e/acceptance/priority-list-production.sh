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

# The probe's three forms, as lib.sh's steps of a probe read them, with lib.sh's numbers. An earlier
# probe, sent while /api/v1 was the route this look read, named `wide` `whole` and lies in the log
# under /api/v1/issues.
readonly forms=(page open wide)
declare -rA title=([page]='the page of 50' [open]='the open page of 250' [wide]='the page of 250')
declare -rA probe_aliases=([whole]=wide)
readonly max_time_s=60 fleet_wait_s=10800
readonly agent_prefix=priority-list-production probe_routes=(/api/v2/issues /api/v1/issues)

work_dir
trap 'rm -rf "$work"' EXIT
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

# probe_first_answer FORM: the probe's first answer of FORM, which send_probe has found 200, holds
# an issue, else the look fails: a list that holds none times nothing the check measures.
probe_first_answer() {
  local issues
  issues="$(jq '.items | length' "$work/body" 2>/dev/null)" ||
    issues=0
  if [[ ! "$issues" =~ ^[0-9]+$ ]] || ((issues == 0)); then
    printf '%s: the first answer of GET %s holds no issue, so its time shows nothing\n' \
      "${title[$1]}" "${probe_path[$1]}"
    exit 1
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

probe_numbers
probe_inputs
if ((replay)); then
  # A look that reads back an earlier probe: it sends nothing.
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

  quoted="$(q "$priority")"
  declare -rA probe_path=(
    [page]="/api/v2/issues?advances=$quoted&limit=50"
    [open]="/api/v2/issues?advances=$quoted&open=true&limit=250"
    [wide]="/api/v2/issues?advances=$quoted&limit=250"
  )
  send_probe
fi
readonly probe_id probe_at probe_at_s stopped

probe_sent
readonly stopped_form

# Fourth: the probe's lines in the container logs, from PROBE_AT to `log_window_s` after it.
probe_lines

# Fifth: each form's p90 by the server's clock.
failed=0
probe_verdicts

((failed == 0)) || exit 1
probe_waits
if ((again_s)); then
  printf 'read again at or after %s with %s\n' "$(stamp "$again_s")" "$again_with"
  exit 3
fi
