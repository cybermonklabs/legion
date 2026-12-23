#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
read_script="$script_dir/dispatch-browser-run-reads.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

run_attempt=4
caller=dispatch-browser

mkdir -p "$work/bin" "$work/calls"
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
# The stand-in. It records the whole argument list of every call, one file per call, so a case
# can hold the route to the attempt endpoint, and answers from the files the case wrote: it
# refuses its first \`refuse\` calls with \`stderr\` on its own stderr and prints \`page.json\`
# for the calls after those. A case whose attempts are refused for different reasons writes
# \`stderr.<n>\` for the n-th call, counting from 0, and that file answers in place of
# \`stderr\` for that call alone.
#
# A case that writes \`kill-wrapper.<n>\` asks the timeout stand-in to kill its direct parent,
# the browser bash wrapper, only after joining the real timeout/helper subtree. This stages a
# missing wrapper status after gh has finished, not an arbitrary mid-gh death. Ordinary timeout
# calls exec. The kill counter is timeout calls, from 0, exactly the attempts it wraps.
# The script's stderr/status files count attempts from 1. Gh stderr fixtures still count gh
# calls from 0, so a timeout answered without gh moves only that numbering.
# A failed kill emits the explicit staging diagnostic and exits 70.
#
# \`gh api rate_limit\`, which gh-read.sh's wait reads a spent budget's reset from, is answered
# apart: it prints \`reset\` (what gh's \`--jq\` would print, the reset of a budget at 0, or 0) and
# is recorded under \`rate-calls\`, not \`calls\`, so it neither counts as an attempt nor moves the
# per-call files above.
#
# A case that writes \`run-jobs.json\`, the whole job list of an attempt, is answered as GitHub
# answers this endpoint, a page at a time: \`per_page\` jobs to a page (30 where the route names
# none), every page under \`--paginate\` and the first alone without it, and the pages in one array
# under \`--slurp\`. A page that would hold more than 50 of those jobs is refused with
# \`gh: Server Error (HTTP 502)\` on every call, as GitHub refused each page of 100 of the 122 jobs
# of run 46179591750 in the merge jobs of its attempts 2, 3 and 4.
set -euo pipefail
if [ "\${1:-}" = api ] && [ "\${2:-}" = rate_limit ]; then
  n=\$(find "$work/rate-calls" -maxdepth 1 -type f | wc -l)
  printf '%s\n' "\$*" > "$work/rate-calls/call.\$n"
  cat "$work/reset"
  exit 0
fi
calls=\$(find "$work/calls" -maxdepth 1 -type f | wc -l)
printf '%s\n' "\$*" > "$work/calls/call.\$calls"
if [ "\$((calls + 1))" -le "\$(cat "$work/refuse")" ]; then
  if [ -f "$work/stderr.\$calls" ]; then
    cat "$work/stderr.\$calls" >&2
  else
    cat "$work/stderr" >&2
  fi
  exit 1
fi
if [ -f "$work/run-jobs.json" ]; then
  per_page=\$(sed -n 's/.*[?&]per_page=\([0-9][0-9]*\).*/\1/p' <<<"\${@: -1}")
  per_page=\${per_page:-30}
  if [ "\$per_page" -gt 50 ] && [ "\$(jq length "$work/run-jobs.json")" -gt 50 ]; then
    echo "gh: Server Error (HTTP 502)" >&2
    exit 1
  fi
  paginate=false
  slurp=false
  for arg in "\$@"; do
    case \$arg in --paginate) paginate=true ;; --slurp) slurp=true ;; esac
  done
  jq -c --argjson per "\$per_page" --argjson all "\$paginate" --argjson slurp "\$slurp" '
    length as \$total
    | [range(0; [\$total, 1] | max; \$per) as \$at | {total_count: \$total, jobs: .[\$at:\$at + \$per]}]
    | if \$all then . else .[:1] end
    | if \$slurp then . else .[] end' "$work/run-jobs.json"
  exit 0
fi
cat "$work/page.json"
GH
chmod +x "$work/bin/gh"

real_timeout=$(type -P timeout) ||
  { echo "dispatch-browser-run-reads.test.sh needs timeout (GNU coreutils) on PATH" >&2
    exit 1; }

real_strace=$(type -P strace) ||
  { echo "dispatch-browser-run-reads.test.sh needs strace on PATH for its negative control" >&2
    exit 1; }
TIMED_WAITS='/^(nanosleep|clock_nanosleep(_time64)?|select|_newselect|pselect6(_time64)?|poll|ppoll(_time64)?|epoll_wait|epoll_pwait|epoll_pwait2|rt_sigtimedwait(_time64)?|futex(_time64|_waitv|_wait)?|semtimedop(_time64)?|mq_timedreceive(_time64)?|mq_timedsend(_time64)?|recvmmsg(_time64)?|io_getevents|io_pgetevents(_time64)?|io_uring_setup|io_uring_enter|io_uring_register|timerfd_settime(64)?|setitimer|alarm|sched_setattr|setsockopt|pause|flock|fcntl(64)?|ioctl)$'

timed_waits() {
  { grep -E '^[0-9]+[[:space:]]+[a-z_0-9]+\(' "$1" || true; } |
    { grep -Ev '^[0-9]+[[:space:]]+(futex(_time64|_waitv|_wait)?|fcntl(64)?|ioctl)\(' || true; }
  grep -E '^[0-9]+[[:space:]]+futex(_time64|_waitv|_wait)?\(.*\{tv_sec=' "$1" || true
  grep -E '^[0-9]+[[:space:]]+fcntl(64)?\([^,]*, F_((OFD_)?SETLKW|SETLEASE)' "$1" || true
  grep -E '^[0-9]+[[:space:]]+ioctl\([^,]*, (TCSET[SAX]|TCSBRK|TIOCSSERIAL)' "$1" || true
}

cat > "$work/bin/timeout" <<TIMEOUT
#!/usr/bin/env bash
set -euo pipefail
if [ "\${2:-} \${3:-} \${4:-}" = "gh api rate_limit" ]; then
  exec $real_timeout "\$@"
fi
calls=\$(find "$work/timeout-calls" -maxdepth 1 -type f | wc -l)
printf '%s\n' "\$*" > "$work/timeout-calls/call.\$calls"
if [ -f "$work/kill-wrapper.\$calls" ]; then
  wrapper=\$PPID
  status=0
  $real_timeout "\$@" &
  child=\$!
  wait "\$child" || status=\$?
  if ! kill -9 "\$wrapper"; then
    echo "dispatch-browser-run-reads.test.sh could not stage a killed wrapper: the kill of" \
      "the wrapper this stand-in was run by failed, so what follows is this harness failing" \
      "and not the script" >&2
    exit 70
  fi
  exit "\$status"
fi
if [ ! -f "$work/stub-timeout.\$calls" ]; then
  exec $real_timeout "\$@"
fi
answered=\$(cat "$work/stub-timeout.\$calls")
exit "\${answered:-124}"
TIMEOUT
chmod +x "$work/bin/timeout"

cat > "$work/bin/sleep" <<SLEEP
#!/usr/bin/env bash
set -euo pipefail
calls=\$(find "$work/sleep-calls" -maxdepth 1 -type f | wc -l)
printf '%s\n' "\$*" > "$work/sleep-calls/call.\$calls"
SLEEP
chmod +x "$work/bin/sleep"

ln -s "$(type -P bash)" "$work/bin/Runner.Worker"

page() {
  jq -n '[{total_count: ($ARGS.positional | length),
    jobs: [$ARGS.positional[] | split("|")
      | {id: (.[0] | tonumber), name: .[1],
         conclusion: (if .[2] == "null" then null else .[2] end), run_attempt: 2}]}]' \
    --args "$@" > "$work/page.json"
}

happy_page() {
  page "11|dispatch-browser / shard-share (1)|success" \
    "12|dispatch-browser / shard-share (2)|failure" \
    "13|dispatch-browser / alone-share (webkit-alone)|success" \
    "14|dispatch-browser / multiprocess|skipped" \
    "15|dispatch-browser / merge|null" \
    "16|lint|success" \
    "17|dispatch-multiprocess|success" \
    "18|dispatch-browser / visual|failure" \
    "22|dispatch-browser / verified-github|failure" \
    "19|dispatch-browser-pr / shard-share (1)|failure" \
    "20|dispatch-browser-pr / merge|null"
}

outer_page() {
  page "31|approval / dispatch-browser / shard-share (1)|success" \
    "32|approval / dispatch-browser / shard-share (2)|failure" \
    "33|approval / dispatch-browser / alone-share (webkit-alone)|success" \
    "34|approval / dispatch-browser / multiprocess|success" \
    "48|approval / dispatch-browser / multiprocess-witness|failure" \
    "35|approval / dispatch-browser / embedder|success" \
    "36|approval / dispatch-browser / visual|failure" \
    "47|approval / dispatch-browser / verified-github|failure" \
    "37|approval / dispatch-browser / merge|null" \
    "38|approval / changes|success" \
    "39|approval / dispatch-multiprocess / dispatch-multiprocess|success" \
    "40|approval / dispatch-browser-pr / shard-share (1)|failure" \
    "41|approval / dispatch-browser-pr / merge|null" \
    "42|approval / dispatch-references / shard-share (1)|failure" \
    "43|approval / dispatch-references / merge|null" \
    "44|approval / ci-ok|null" \
    "45|approval / nightly / dispatch-browser / shard-share (3)|failure"
}

fixture() {
  rm -rf "$work/calls" "$work/out.json" "$work/timeout-calls" "$work/sleep-calls" "$work/rate-calls"
  rm -f "$work"/stderr.* "$work"/stub-timeout.* "$work"/kill-wrapper.* "$work/run-jobs.json"
  mkdir -p "$work/calls" "$work/timeout-calls" "$work/sleep-calls" "$work/rate-calls"
  printf '%s\n' "${1:-0}" > "$work/refuse"
  printf '%s\n' "${2:-HTTP 502}" > "$work/stderr"
  printf '0\n' > "$work/reset"
  retry_seconds=0
  happy_page
}

drive() {
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
    GITHUB_RUN_ATTEMPT=$run_attempt GH_RETRY_SECONDS=$retry_seconds "$read_script" "$@" 2>&1)
  status=$?
  set -e
}

drive_limited() {
  local -a assignments=()
  while [ "$1" != -- ]; do
    assignments+=("$1")
    shift
  done
  shift
  set +e
  out=$(env -u JOB_TIMEOUT_MINUTES -u STEP_TIMEOUT_MINUTES PATH="$work/bin:$PATH" GH_TOKEN=t \
    GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GITHUB_RUN_ATTEMPT=$run_attempt \
    GH_RETRY_SECONDS=$retry_seconds "${assignments[@]}" \
    "$work/bin/Runner.Worker" -c '"$@"; exit $?' worker "$read_script" "$@" 2>&1)
  status=$?
  set -e
}
rate_calls() { find "$work/rate-calls" -maxdepth 1 -type f | wc -l | tr -d ' '; }
utc() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }

calls() { find "$work/calls" -maxdepth 1 -type f | wc -l | tr -d ' '; }
args() { cat "$work/calls/call.0"; }
timeout_calls() { find "$work/timeout-calls" -maxdepth 1 -type f | wc -l | tr -d ' '; }
timeout_args() { cat "$work/timeout-calls/call.0"; }
entries() { jq -r 'length' "$work/out.json"; }
job_records() { jq -cS 'sort_by(.id)' "$work/out.json"; }
field() { jq -r --argjson id "$1" ".[] | select(.id == \$id) | $2" "$work/out.json"; }
errors() { grep -c '::error::' <<<"$out" || true; }
error_line() { grep '::error::' <<<"$out" || true; }
wrote_out_file() { [ -e "$work/out.json" ] && echo yes || echo no; }
sleeps() {
  local n=0 waits=""
  while [ -f "$work/sleep-calls/call.$n" ]; do
    waits="$waits${waits:+|}$(cat "$work/sleep-calls/call.$n")"
    n=$((n + 1))
  done
  echo "$waits"
}

echo "case: this attempt's jobs become the four fields the readings consume"
fixture 0
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "reports exactly this lane's seven job ids, each once" \
  "$(is "$(jq -c 'map(.id) | sort' "$work/out.json")" '[11,12,13,14,15,18,22]')"
check "each entry holds the four fields and no other" \
  "$(is "$(jq -r '.[0] | keys | join(",")' "$work/out.json")" "conclusion,id,leg,name")"
check "a shard job's id, name and conclusion travel unchanged" \
  "$(is "$(field 12 '"\(.id) \(.name) \(.conclusion)"')" '12 dispatch-browser / shard-share (2) failure')"
check "the alone job's too" \
  "$(is "$(field 13 '"\(.id) \(.name) \(.conclusion)"')" \
    '13 dispatch-browser / alone-share (webkit-alone) success')"
check "the first shard leg reads shard-1" "$(is "$(field 11 .leg)" shard-1)"
check "the second reads shard-2" "$(is "$(field 12 .leg)" shard-2)"
check "the alone leg reads alone-webkit-alone" "$(is "$(field 13 .leg)" alone-webkit-alone)"
check "the multiprocess job carries a null leg" "$(is "$(field 14 .leg)" null)"
check "and keeps its conclusion" "$(is "$(field 14 .conclusion)" skipped)"
check "the merge job carries a null leg" "$(is "$(field 15 .leg)" null)"
check "and its conclusion, which is null while it runs" "$(is "$(field 15 .conclusion)" null)"
check "the visual job is kept, with a null leg" "$(is "$(field 18 .leg)" null)"
check "and keeps its conclusion, so reading three can name it when it is red" \
  "$(is "$(field 18 .conclusion)" failure)"
check "a failed verified GitHub job is reported by name, not as a browser leg" \
  "$(is "$(field 22 '"\(.name) \(.conclusion) \(.leg)"')" 'dispatch-browser / verified-github failure null')"
check "the caller's own jobs are dropped" \
  "$(is "$(jq -r '[.[] | select(.id == 16 or .id == 17)] | length' "$work/out.json")" 0)"
check "and so are the other caller's" \
  "$(is "$(jq -r '[.[] | select(.id == 19 or .id == 20)] | length' "$work/out.json")" 0)"
check "prints no ::error:: line" "$(is "$(errors)" 0)"
immediate_jobs=$(job_records)

echo "case: the layout job is a blob leg under its target's project name, under any caller depth"
fixture 0
page "51|dispatch-browser / layout|failure" \
  "52|approval / dispatch-browser / layout|cancelled" \
  "53|dispatch-browser-pr / layout|failure" \
  "54|dispatch-browser / layout extra|failure"
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "keeps this caller's two layout jobs and no other" \
  "$(is "$(jq -c 'map(.id) | sort' "$work/out.json")" '[51,52]')"
check "the layout job reads alone-chromium-layout and keeps its failed conclusion" \
  "$(is "$(field 51 '"\(.leg) \(.conclusion)"')" 'alone-chromium-layout failure')"
check "and under an outer caller keeps its cancelled conclusion" \
  "$(is "$(field 52 '"\(.leg) \(.conclusion)"')" 'alone-chromium-layout cancelled')"

echo "case: the route is this run's attempt endpoint"
check "names this run's attempt" "$(contains "$(args)" "/attempts/$run_attempt/jobs")"
check "under this repository and run" "$(contains "$(args)" 'repos/o/r/actions/runs/41/')"
check "thirty to a page" "$(contains "$(args)" 'jobs?per_page=30')"
check "and holds no filter=all" "$(is "$(contains "$(args)" 'filter=all')" false)"
check "slurps the pages, since gh refuses --slurp beside --jq" \
  "$(contains "$(args)" '--paginate --slurp')"

echo "case: an attempt of more jobs than a page: thirty to a page, and every page read"
fixture 0
jq -n '[range(1; 123) as $n | {id: $n, name: "ci job \($n)", conclusion: "success", run_attempt: 2}]
  | .[0].name = "dispatch-browser / multiprocess"
  | .[44].name = "dispatch-browser / shard-share (1)"
  | .[74] += {name: "dispatch-browser / shard-share (2)", conclusion: "failure"}
  | .[104].name = "dispatch-browser / alone-share (webkit-alone)"
  | .[121] += {name: "dispatch-browser / merge", conclusion: null}' > "$work/run-jobs.json"
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "reads the list in one attempt" "$(is "$(calls)" 1)"
check "at thirty to a page" "$(contains "$(args)" 'jobs?per_page=30')"
check "writes the lane's five jobs, from the first page to the fifth, and no other" \
  "$(is "$(jq -r '[.[].id] | join(" ")' "$work/out.json")" '1 45 75 105 122')"
check "the shard leg on page 3 keeps its leg and its conclusion" \
  "$(is "$(field 75 '"\(.leg) \(.conclusion)"')" 'shard-2 failure')"
check "the alone leg on page 4 keeps its leg" "$(is "$(field 105 .leg)" alone-webkit-alone)"
check "and the merge job on page 5 is in it" "$(is "$(field 122 .name)" 'dispatch-browser / merge')"
check "prints no ::error:: line" "$(is "$(errors)" 0)"

echo "case: the other caller's merge job reads its own jobs alone"
fixture 0
drive jobs "$work/out.json" dispatch-browser-pr
check "exits 0" "$(is "$status" 0)"
check "writes that caller's two jobs and no other" "$(is "$(entries)" 2)"
check "its shard leg reads shard-1" "$(is "$(field 19 .leg)" shard-1)"
check "with its own conclusion" "$(is "$(field 19 .conclusion)" failure)"
check "and dispatch-browser's shard-share (1) is not in it" "$(is "$(jq -r '[.[] | select(.id == 11)] | length' "$work/out.json")" 0)"

echo "case: under an outer job's name, the caller's legs are found, each with its leg"
fixture 0
outer_page
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "writes every job of this workflow under the outer name and no other" "$(is "$(entries)" 9)"
check "a shard job's id, name and conclusion travel unchanged" \
  "$(is "$(field 32 '"\(.id) \(.name) \(.conclusion)"')" \
    '32 approval / dispatch-browser / shard-share (2) failure')"
check "the first shard leg reads shard-1" "$(is "$(field 31 .leg)" shard-1)"
check "the second reads shard-2" "$(is "$(field 32 .leg)" shard-2)"
check "the alone leg reads alone-webkit-alone" "$(is "$(field 33 .leg)" alone-webkit-alone)"
check "the multiprocess job is kept, with a null leg" "$(is "$(field 34 .leg)" null)"
check "the two-process witness job is kept, with a null leg and its conclusion" \
  "$(is "$(field 48 '"\(.leg) \(.conclusion)"')" 'null failure')"
check "the embedder job is kept, with a null leg" "$(is "$(field 35 .leg)" null)"
check "the visual job is kept, with a null leg and its conclusion" \
  "$(is "$(field 36 '"\(.leg) \(.conclusion)"')" 'null failure')"
check "the verified GitHub job is kept, with a null leg and its conclusion" \
  "$(is "$(field 47 '"\(.leg) \(.conclusion)"')" 'null failure')"
check "the merge job is kept, with a null leg" "$(is "$(field 37 .leg)" null)"
check "ci.yaml's own jobs under the outer name are dropped" \
  "$(is "$(jq -r '[.[] | select(.id == 38 or .id == 39 or .id == 44)] | length' "$work/out.json")" 0)"
check "and so are the other two callers' jobs under the same outer name" \
  "$(is "$(jq -r '[.[] | select(.id >= 40 and .id <= 43)] | length' "$work/out.json")" 0)"
check "and a leg named under two outer names" \
  "$(is "$(jq -r '[.[] | select(.id == 45)] | length' "$work/out.json")" 0)"
check "prints no ::error:: line" "$(is "$(errors)" 0)"

echo "case: under the same outer name, the other caller's merge job reads its own jobs alone"
fixture 0
outer_page
drive jobs "$work/out.json" dispatch-browser-pr
check "exits 0" "$(is "$status" 0)"
check "writes that caller's two jobs and no other" "$(is "$(entries)" 2)"
check "its shard leg reads shard-1" "$(is "$(field 40 .leg)" shard-1)"
check "its merge job carries a null leg" "$(is "$(field 41 .leg)" null)"
check "and dispatch-browser's shard-share (1) is not in it" \
  "$(is "$(jq -r '[.[] | select(.id == 31)] | length' "$work/out.json")" 0)"

echo "case: a project name holding a digit, a capital and a space is one leg"
fixture 0
page "21|dispatch-browser / alone-share (Edge 2 alone)|success"
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "reads one leg, not three" "$(is "$(entries)" 1)"
check "holding the project whole" "$(is "$(field 21 .leg)" 'alone-Edge 2 alone')"

echo "case: a project name holding a caller separator stays one normalized artifact key"
fixture 0
page "21|dispatch-browser / alone-share (Edge / 2 alone)|success"
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "reads one leg" "$(is "$(entries)" 1)"
check "holding the project whole" "$(is "$(field 21 .leg)" 'alone-Edge / 2 alone')"

echo "case: other job names, extra suffixes and sibling caller segments are not this lane's jobs"
fixture 0
page "1|dispatch-browser / shard (1)|failure" \
  "2|dispatch-browser / alone (webkit-alone)|failure" \
  "3|dispatch-browser / shard-share (1) extra|failure" \
  "4|dispatch-browser / alone-share (webkit-alone) extra|failure" \
  "5|dispatch-browser / shard-share (one)|failure" \
  "6|dispatch-browser / unrecognized-job|failure" \
  "7|dispatch-browser / visual (1)|failure" \
  "8|dispatch-browser-sibling / shard-share (1)|failure" \
  "9|approval / dispatch-browser-pr / alone-share (webkit-alone)|failure" \
  "10|approval / nightly / dispatch-browser / shard-share (1)|failure" \
  "11|dispatch-browser / shard-share (1) / merge|failure" \
  "13|dispatch-browser / binaries|failure" \
  "14|dispatch-browser / dashboard|failure" \
  "12|dispatch-browser / shard-share (1)|success"
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "a job under the caller whose name is none of this workflow's jobs is not kept" \
  "$(is "$(jq -c '[.[] | select(.id == 1 or .id == 2 or .id == 13 or .id == 14)] | length' "$work/out.json")" 0)"
check "keeps only an exact job name under the exact caller" \
  "$(is "$(jq -c 'map(.id)' "$work/out.json")" '[12]')"
check "the artifact key stays shard-1" "$(is "$(field 12 .leg)" shard-1)"

echo "case: every attempt refused with HTTP 502"
fixture 3 "HTTP 502"
retry_seconds=1
drive jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "tried three times" "$(is "$(calls)" 3)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "naming the endpoint it read" \
  "$(contains "$(error_line)" 'GET repos/o/r/actions/runs/41/attempts/4/jobs?per_page=30')"
check "the status gh last printed" "$(contains "$(error_line)" 'HTTP 502')"
check "the ladder's attempts and this run attempt" \
  "$(contains "$(error_line)" '3 attempts, all on run attempt 4')"
check "and that this error is a failed read and not a failed row" \
  "$(contains "$(error_line)" 'This error is a failed read of the jobs API, not a failed browser row\. Re-running this job reads the list again\.$')"
check "nor that no row failed, which this job did not read" \
  "$(is "$(contains "$(error_line)" 'no row of the suite failed')" false)"
check "every attempt's gh output still reaches the log" \
  "$(is "$(grep -c '^HTTP 502$' <<<"$out" || true)" 3)"
check "and the ladder waited 1 s and then 2 s" "$(is "$(sleeps)" "1|2")"

echo "case: a refusal gh printed no HTTP status for"
fixture 3 "could not resolve host: api.github.com"
drive jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "which names the exit status and says gh printed none" \
  "$(contains "$(error_line)" 'exited 1, printing no HTTP status')"
check "and names no status of its own" \
  "$(is "$(contains "$(error_line)" 'HTTP [0-9][0-9][0-9]')" false)"
check "while gh's own words reach the log" \
  "$(contains "$out" '^could not resolve host: api.github.com$')"

echo "case: an earlier attempt answered a status and the last attempt did not"
fixture 3 "error connecting to api.github.com"
printf '%s\n' 'gh: Server Error (HTTP 502)' > "$work/stderr.0"
drive jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "tried three times" "$(is "$(calls)" 3)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "does not hand the deciding attempt a status only an earlier one answered" \
  "$(is "$(contains "$(error_line)" 'decided the failure, answered HTTP 502')" false)"
check "says that attempt exited with no status of its own" \
  "$(contains "$(error_line)" 'decided the failure, exited 1, printing no HTTP status')"
check "and names the earlier attempt that was answered one, with its own attempt number" \
  "$(contains "$(error_line)" 'where attempt 1 answered HTTP 502')"
check "while every attempt's own words still reach the log" \
  "$(contains "$out" '^gh: Server Error (HTTP 502)$')"
check "the later attempts' too" \
  "$(is "$(grep -c '^error connecting to api.github.com$' <<<"$out" || true)" 2)"

echo "case: an attempt the 30 s bound ended is reported as a timeout and not as a bare refusal"
fixture 0
touch "$work/stub-timeout.0" "$work/stub-timeout.1" "$work/stub-timeout.2"
drive jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "bounds each of the ladder's three attempts" "$(is "$(timeout_calls)" 3)"
check "with 30 seconds" "$(is "$(cut -d' ' -f1 <<<"$(timeout_args)")" 30)"
check "and gh as the command it wraps" "$(is "$(cut -d' ' -f2 <<<"$(timeout_args)")" gh)"
check "which is this run's attempt read itself" \
  "$(contains "$(timeout_args)" '^30 gh api --paginate --slurp repos/o/r/actions/runs/41/')"
check "so no gh call is made outside the bound" "$(is "$(calls)" 0)"
check "and the ladder's two waits are this case's 0 s" "$(is "$(sleeps)" "0|0")"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "naming the bound that ended the attempt that decided the failure" \
  "$(contains "$(error_line)" 'attempt 3, which decided the failure, stopped at its 30 s bound')"
check "and not the words an exit with no status of its own gets" \
  "$(is "$(contains "$(error_line)" 'printing no HTTP status')" false)"
check "and says nothing of the earlier attempts, which ended the same way" \
  "$(is "$(contains "$(error_line)" 'where attempt')" false)"

echo "case: the bound ended the first two attempts and the third answered a status"
fixture 3 "HTTP 502"
touch "$work/stub-timeout.0" "$work/stub-timeout.1"
drive jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "bounds each of the ladder's three attempts" "$(is "$(timeout_calls)" 3)"
check "and gh runs only on the attempt the bound did not end" "$(is "$(calls)" 1)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "naming the status the deciding attempt was answered" \
  "$(contains "$(error_line)" 'attempt 3, which decided the failure, answered HTTP 502')"
check "and not saying that attempt stopped at the bound" \
  "$(is "$(contains "$(error_line)" 'decided the failure, stopped at its 30 s bound')" false)"
check "while the two that did stop at it are named, each with its own attempt number" \
  "$(contains "$(error_line)" \
    'where attempt 1 stopped at its 30 s bound and attempt 2 stopped at its 30 s bound')"

echo "case: the first two attempts answered a status and the bound ended the third"
fixture 3 "HTTP 502"
touch "$work/stub-timeout.2"
drive jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "bounds each of the ladder's three attempts" "$(is "$(timeout_calls)" 3)"
check "and gh runs on the two the bound did not end" "$(is "$(calls)" 2)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "naming the bound for the attempt that decided the failure" \
  "$(contains "$(error_line)" 'attempt 3, which decided the failure, stopped at its 30 s bound')"
check "and not handing that attempt the status only the earlier two were answered" \
  "$(is "$(contains "$(error_line)" 'decided the failure, answered HTTP 502')" false)"
check "while those two are named with it, each with its own attempt number" \
  "$(contains "$(error_line)" \
    'where attempt 1 answered HTTP 502 and attempt 2 answered HTTP 502')"

echo "case: the deciding attempt exited a status that is neither 1 nor 124"
fixture 3 "HTTP 502"
printf '%s\n' 127 > "$work/stub-timeout.2"
drive jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "bounds each of the ladder's three attempts" "$(is "$(timeout_calls)" 3)"
check "and gh runs on the two the stand-in did not answer for" "$(is "$(calls)" 2)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "naming the status the deciding attempt exited" \
  "$(contains "$(error_line)" 'decided the failure, exited 127, printing no HTTP status')"
check "and not the 1 that the attempts gh refused exited" \
  "$(is "$(contains "$(error_line)" 'decided the failure, exited 1,')" false)"
check "nor the bound, which no call in this drive was answered with" \
  "$(is "$(contains "$(error_line)" 'stopped at its 30 s bound')" false)"
check "while the two that were answered a status are named with their own numbers" \
  "$(contains "$(error_line)" \
    'where attempt 1 answered HTTP 502 and attempt 2 answered HTTP 502')"

echo "case: an attempt whose wrapper was killed leaves no exit status on record"
fixture 3 "HTTP 502"
: > "$work/stderr.2"
touch "$work/kill-wrapper.2"
drive jobs "$work/out.json" "$caller"
check "the harness staged the kill" \
  "$(is "$(contains "$out" 'could not stage a killed wrapper')" false)"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "tried three times" "$(is "$(calls)" 3)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "says the deciding attempt left no exit status on record and printed no HTTP status" \
  "$(contains "$(error_line)" \
    'attempt 3, which decided the failure, left no exit status on record, printing no HTTP status')"
check "and names no exit status for it, there being none to name" \
  "$(is "$(contains "$(error_line)" 'decided the failure, exited')" false)"
check "nor hands it a status an earlier attempt was answered" \
  "$(is "$(contains "$(error_line)" 'decided the failure, answered HTTP 502')" false)"
check "while the two that were answered are named, each with its own attempt number" \
  "$(contains "$(error_line)" \
    'where attempt 1 answered HTTP 502 and attempt 2 answered HTTP 502')"
check "and the attempt the wrapper never finished is still counted" \
  "$(contains "$(error_line)" 'the ladder made 3 attempts')"

echo "case: a killed wrapper whose gh had printed a status before it died"
fixture 3 "HTTP 502"
printf '%s\n' 'gh: Server Error (HTTP 503)' > "$work/stderr.2"
touch "$work/kill-wrapper.2"
drive jobs "$work/out.json" "$caller"
check "the harness staged the kill" \
  "$(is "$(contains "$out" 'could not stage a killed wrapper')" false)"
check "and the killed wrapper never echoed the stderr its gh had written" \
  "$(is "$(grep -c '^gh: Server Error (HTTP 503)$' <<<"$out" || true)" 0)"
check "fails the step" "$(is "$status" 1)"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"
check "tried three times" "$(is "$(calls)" 3)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "reads the deciding attempt from the stderr its gh had written" \
  "$(contains "$(error_line)" 'attempt 3, which decided the failure, answered HTTP 503')"
check "rather than from the status file nothing wrote" \
  "$(is "$(contains "$(error_line)" 'decided the failure, left no exit status')" false)"
check "while the two earlier attempts keep the status they were answered" \
  "$(contains "$(error_line)" \
    'where attempt 1 answered HTTP 502 and attempt 2 answered HTTP 502')"
check "and the attempt the wrapper never finished is still counted" \
  "$(contains "$(error_line)" 'the ladder made 3 attempts')"

for capture in api-404 pages-json-404-slurp; do
  echo "case: permanent browser read emits one failure with no output ($capture)"
  fixture 1
  cp "$script_dir/testdata/gh-read/$capture.stderr" "$work/stderr.0"
  drive jobs "$work/out.json" "$caller"
  check "reader normalizes its result to 1" "$(is "$status" 1)"
  check "one command and no budget probe or pause" "$(is "$(calls)|$(rate_calls)|$(sleeps)" '1|0|')"
  check "no output file" "$(is "$(wrote_out_file)" no)"
  check "one contextual error" "$(is "$(errors)" 1)"
  check "failure context names this attempt's jobs route" "$(contains "$(error_line)" 'of GET repos/o/r/actions/runs/41/attempts/4/jobs?per_page=30, attempt 1')"
done

echo "case: refused once, answered on the second attempt"
fixture 1
retry_seconds=1
drive jobs "$work/out.json" "$caller"
check "exits 0" "$(is "$status" 0)"
check "tried twice" "$(is "$(calls)" 2)"
check "the retry returns the same job records as an immediate answer" \
  "$(is "$(job_records)" "$immediate_jobs")"
check "with its legs" "$(is "$(field 13 .leg)" alone-webkit-alone)"
check "prints no ::error:: line" "$(is "$(errors)" 0)"
check "and waited the ladder's first second" "$(is "$(sleeps)" 1)"

echo "case: the negative control, a gh that answers at once"
fixture 0
set +e
out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
  GITHUB_RUN_ATTEMPT=$run_attempt GH_RETRY_SECONDS=100000 "$real_strace" -f -qq -e signal=none \
  -e trace="$TIMED_WAITS" -o "$work/waits" "$real_timeout" 120 "$read_script" jobs "$work/out.json" "$caller" 2>&1)
status=$?
set -e
check "exits 0" "$(is "$status" 0)"
check "calls gh once" "$(is "$(calls)" 1)"
check "and asks sleep for no wait" "$(is "$(sleeps)" "")"
waits=$(timed_waits "$work/waits")
check "and makes none of the calls the trace lists" "$(is "$(grep -c . <<<"$waits" || true)" 0)"
[ -z "$waits" ] || sed 's/^/    traced: /' <<<"$waits"

echo "case: timed_waits reads a trace line whatever the padding of its pid and the ABI's names"
while IFS='|' read -r want line; do
  printf '%s\n' "$line" > "$work/trace-line"
  got=no
  [ -z "$(timed_waits "$work/trace-line")" ] || got=yes
  check "$want: $line" "$(is "$got" "$want")"
done <<'TRACE'
yes|4     futex(0x7ffc5cf8d2dc, FUTEX_WAIT_PRIVATE, 0, {tv_sec=1, tv_nsec=0}) = -1 ETIMEDOUT (Connection timed out)
yes|3278182 futex(0x7ffc5cf8d2dc, FUTEX_WAIT_PRIVATE, 0, {tv_sec=1, tv_nsec=0}) = -1 ETIMEDOUT (Connection timed out)
yes|4     futex(0x7ffc5cf8d2dc, FUTEX_WAIT_PRIVATE, 0, {tv_sec=1, tv_nsec=0} <unfinished ...>
yes|5     clock_nanosleep(CLOCK_REALTIME, 0, {tv_sec=0, tv_nsec=10000000}, 0x7ffeea4c2ac0) = 0
yes|3662081 clock_nanosleep(CLOCK_REALTIME, 0, {tv_sec=1, tv_nsec=0}, 0x7fff1f4bea20) = 0
yes|27    pselect6(1, [0], NULL, NULL, {tv_sec=0, tv_nsec=999984000}, {sigmask=[CHLD], sigsetsize=8}) = 0 (Timeout)
yes|4     futex_waitv([{val=0, uaddr=0x7fff242ac83c, flags=FUTEX2_SIZE_U32|FUTEX2_PRIVATE}], 1, 0, {tv_sec=1403474, tv_nsec=902920133}, CLOCK_MONOTONIC) = -1 ETIMEDOUT (Connection timed out)
yes|4     clock_nanosleep_time64(CLOCK_MONOTONIC, 0, {tv_sec=0, tv_nsec=10000000}, NULL) = 0
yes|4     pselect6_time64(0, NULL, NULL, NULL, {tv_sec=0, tv_nsec=10000000}, NULL) = 0 (Timeout)
yes|4     ppoll_time64(NULL, 0, {tv_sec=0, tv_nsec=0}, NULL, 8) = 0 (Timeout)
yes|4     rt_sigtimedwait_time64([USR1], NULL, {tv_sec=0, tv_nsec=0}, 8) = -1 EAGAIN (Resource temporarily unavailable)
yes|4     futex_time64(0x804b010, FUTEX_WAIT_PRIVATE, 0, {tv_sec=1, tv_nsec=0}) = -1 ETIMEDOUT (Connection timed out)
yes|3250631 futex_time64(0x804b010, FUTEX_WAIT_PRIVATE, 0, {tv_sec=1, tv_nsec=0}) = -1 ETIMEDOUT (Connection timed out)
yes|4     _newselect(0, NULL, NULL, NULL, {tv_sec=0, tv_usec=10000}) = 0 (Timeout)
yes|4     semtimedop(21, [{sem_num=0, sem_op=-1, sem_flg=0}], 1, {tv_sec=1, tv_nsec=0}) = -1 EAGAIN (Resource temporarily unavailable)
yes|4     mq_timedreceive(3, 0x7ffe9d83f428, 8, NULL, {tv_sec=1795260801, tv_nsec=515330836}) = -1 ETIMEDOUT (Connection timed out)
yes|4     timerfd_settime(3, 0, {it_interval={tv_sec=0, tv_nsec=0}, it_value={tv_sec=1, tv_nsec=0}}, NULL) = 0
yes|4     alarm(1)                          = 0
yes|4     pause()                           = ? ERESTARTNOHAND (To be restarted if no handler)
yes|4     flock(4, LOCK_EX)                 = ? ERESTARTSYS (To be restarted if SA_RESTART is set)
yes|4     setsockopt(3, SOL_SOCKET, SO_RCVTIMEO_OLD, "\1\0\0\0\0\0\0\0\0\0\0\0\0\0\0\0", 16) = 0
yes|4     setsockopt(3, SOL_SOCKET, SO_RCVTIMEO_OLD, "\1\0\0\0\0\0\0\0", 8) = 0
yes|4     semtimedop(47, [{sem_num=0, sem_op=-1, sem_flg=0}], 1, {tv_sec=0, tv_nsec=10000000}) = -1 EAGAIN (Resource temporarily unavailable)
yes|4     io_uring_enter(3, 0, 1, IORING_ENTER_GETEVENTS|IORING_ENTER_EXT_ARG, 0x7ffd7597e5e0, 24) = -1 ETIME (Timer expired)
yes|2224  io_uring_enter(3, 0, 1, IORING_ENTER_GETEVENTS|IORING_ENTER_EXT_ARG, 0xffffeaa74640, 24) = -1 ETIME (Timer expired)
yes|4     futex_wait(0x7ffd40f58180, 0, FUTEX_BITSET_MATCH_ANY, FUTEX2_SIZE_U32|FUTEX2_PRIVATE, {tv_sec=1414019, tv_nsec=781690059}, CLOCK_MONOTONIC) = -1 ETIMEDOUT (Connection timed out)
yes|2229  futex_wait(0xffffcd665e70, 0, FUTEX_BITSET_MATCH_ANY, FUTEX2_SIZE_U32|FUTEX2_PRIVATE, {tv_sec=774, tv_nsec=700571771}, CLOCK_MONOTONIC) = -1 ETIMEDOUT (Connection timed out)
yes|4     fcntl(4, F_OFD_SETLKW, {l_type=F_WRLCK, l_whence=SEEK_SET, l_start=0, l_len=0}) = ? ERESTARTSYS (To be restarted if SA_RESTART is set)
yes|2239  fcntl(4, F_OFD_SETLKW, {l_type=F_WRLCK, l_whence=SEEK_SET, l_start=0, l_len=0}) = ? ERESTARTSYS (To be restarted if SA_RESTART is set)
yes|4     fcntl64(4, F_SETLKW, {l_type=F_WRLCK, l_whence=SEEK_SET, l_start=0, l_len=0}) = ? ERESTARTSYS (To be restarted if SA_RESTART is set)
yes|4     sched_setattr(0, {size=56, sched_policy=SCHED_DEADLINE, sched_flags=0, sched_nice=0, sched_priority=0, sched_runtime=10000000, sched_deadline=1000000000, sched_period=1000000000, sched_util_min=0, sched_util_max=0}, 0) = -1 EPERM (Operation not permitted)
yes|4     setsockopt(4, SOL_SOCKET, SO_LINGER, {l_onoff=1, l_linger=1}, 8) = 0
yes|4     setsockopt(3, SOL_TCP, TCP_USER_TIMEOUT, [1000], 4) = 0
yes|4     setsockopt(3, SOL_SOCKET, SO_BUSY_POLL, [1000], 4) = 0
yes|4     setsockopt(3, SOL_SOCKET, SO_RCVBUF, [1024], 4) = 0
yes|4     ioctl(4, TCSETS, {c_iflag=, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|ONLCR, c_cflag=B38400|CS8|CREAD, c_lflag=ECHOE|ECHOK|ECHOCTL|ECHOKE, ...}) = 0
yes|4     ioctl(4, TCSETA, {c_iflag=, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|, c_cflag=B38400|CS8|CREAD, c_lflag=, ...}) = 0
yes|4     ioctl(4, TCSETAW, {c_iflag=, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|, c_cflag=B38400|CS8|CREAD, c_lflag=, ...}) = 0
yes|4     ioctl(4, TCSETS2, {c_iflag=, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|, c_cflag=B38400|CS8|CREAD, c_lflag=, ...}) = 0
yes|4     ioctl(4, TCSBRKP, 10)             = 0
yes|4     ioctl(4, TIOCSSERIAL)             = -1 ENOTTY (Inappropriate ioctl for device)
yes|2178  ioctl(4, TCSETA, {c_iflag=, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|, c_cflag=B38400|CS8|CREAD, c_lflag=, ...}) = 0
yes|2156  ioctl(4, TCSETAW, {c_iflag=, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|, c_cflag=B38400|CS8|CREAD, c_lflag=, ...}) = 0
yes|2149  ioctl(4, TCSETS2, {c_iflag=, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|, c_cflag=B38400|CS8|CREAD, c_lflag=, ...}) = 0
yes|2164  ioctl(4, TCSBRKP, 10)             = 0
yes|4     fcntl64(3, F_SETLKW64, {l_type=F_WRLCK, l_whence=SEEK_SET, l_start=0, l_len=0}) = 0
yes|4     fcntl(3, F_SETLEASE, F_RDLCK)     = 0
no|4     futex(0x7ffc5cf8d2dc, FUTEX_WAIT_PRIVATE, 2, NULL) = 0
no|2256817 futex(0x76abf580572c, FUTEX_WAKE_PRIVATE, 2147483647) = 0
no|4     futex(0x76abf580572c, FUTEX_WAKE_PRIVATE, 2147483647) = 0
no|4     futex_time64(0x804b010, FUTEX_WAIT_PRIVATE, 2, NULL) = 0
no|4     futex_time64(0x804b010, FUTEX_WAKE_PRIVATE, 2147483647) = 0
no|4     ioctl(4, TCGETS, {c_iflag=ICRNL|IXON, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|OPOST|ONLCR, c_cflag=B38400|CS8|CREAD, c_lflag=ISIG|ICANON|ECHO|ECHOE|ECHOK|IEXTEN|ECHOCTL|ECHOKE, ...}) = 0
no|4     ioctl(3, TIOCGPTN, [19])          = 0
no|4     ioctl(4, TCGETA, {c_iflag=ICRNL|IXON, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|OPOST|ONLCR, c_cflag=B38400|CS8|CREAD, c_lflag=ISIG|ICANON|ECHO|ECHOE|ECHOK|IEXTEN|ECHOCTL|ECHOKE, ...}) = 0
no|4     ioctl(4, TCGETS2, {c_iflag=ICRNL|IXON, c_oflag=NL0|CR0|TAB0|BS0|VT0|FF0|OPOST|ONLCR, c_cflag=B38400|CS8|CREAD, c_lflag=ISIG|ICANON|ECHO|ECHOE|ECHOK|IEXTEN|ECHOCTL|ECHOKE, ...}) = 0
no|4     fcntl64(4, F_SETFD, FD_CLOEXEC)   = 0
no|4     futex_wait(0x7ffe02ed1ba0, 1, FUTEX_BITSET_MATCH_ANY, FUTEX2_SIZE_U32|FUTEX2_PRIVATE, NULL, CLOCK_MONOTONIC) = -1 EAGAIN (Resource temporarily unavailable)
no|2234  futex_wait(0xffffc227b690, 1, FUTEX_BITSET_MATCH_ANY, FUTEX2_SIZE_U32|FUTEX2_PRIVATE, NULL, CLOCK_MONOTONIC) = -1 EAGAIN (Resource temporarily unavailable)
no|4     fcntl(3, F_OFD_SETLK, {l_type=F_WRLCK, l_whence=SEEK_SET, l_start=0, l_len=0}) = 0
no|4     fcntl(0, F_SETFD, FD_CLOEXEC)     = 0
no|4     <... futex resumed>) = -1 ETIMEDOUT (Connection timed out)
no|3662081 <... clock_nanosleep resumed>0x7fff1f4bea20) = 0
TRACE

rate_limited="gh: API rate limit exceeded for installation (HTTP 403)"

echo "case: RATE_LIMITED, the reset before the job's limit: the read waits for it and answers"
fixture 1 "$rate_limited"
reset=$(($(date +%s) + 20))
echo "$reset" > "$work/reset"
drive_limited JOB_TIMEOUT_MINUTES=10 -- jobs "$work/out.json" "$caller"
wait_asked=$(sleeps)
check "exits 0" "$(is "$status" 0)"
check "reads the reset from the rate_limit route once" "$(is "$(rate_calls)" 1)"
check "calls the jobs route twice: refused, then answered" "$(is "$(calls)" 2)"
check "the read after the rate reset returns the same job records as an immediate answer" \
  "$(is "$(job_records)" "$immediate_jobs")"
check "logs the wait, naming the reset and the job's limit" \
  "$(contains "$out" "^::warning::the API budget is spent until $(utc "$reset"); waiting [0-9]* s for it, within this job's limit at ")"
check "asks sleep once, for the seconds to a second past the reset" \
  "$([[ $wait_asked =~ ^[0-9]+$ ]] && [ "$wait_asked" -ge 15 ] && [ "$wait_asked" -le 21 ] && echo true || echo false)"
check "prints no ::error:: line" "$(is "$(errors)" 0)"

echo "case: RATE_LIMITED, the reset past the job's limit: the read fails by name at once"
fixture 3 "$rate_limited"
echo "$(($(date +%s) + 3600))" > "$work/reset"
drive_limited JOB_TIMEOUT_MINUTES=10 -- jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "calls the jobs route once: no ladder after a wait past the limit" "$(is "$(calls)" 1)"
check "asks sleep for nothing" "$(is "$(sleeps)" '')"
check "names the reset and the job's limit it falls past" \
  "$(contains "$out" "^::error::the API budget is spent until .*, past this job's limit at ")"
check "and the read's own line names the attempt that decided it" \
  "$(contains "$out" "attempt 1, which decided the failure, answered HTTP 403")"
check "writes no out-file" "$(is "$(wrote_out_file)" no)"

echo "case: RATE_LIMITED, no limit set: no wait, and the ladder still makes its three attempts"
fixture 3 "$rate_limited"
echo "$(($(date +%s) + 3600))" > "$work/reset"
drive_limited -- jobs "$work/out.json" "$caller"
check "fails the step" "$(is "$status" 1)"
check "after the ladder's three attempts" "$(is "$(calls)" 3)"
check "each naming the limit it lacks" \
  "$(is "$(grep -c 'names no time limit to wait within' <<<"$out")" 3)"
check "asks sleep only for the ladder's two waits" "$(is "$(sleeps)" '0|0')"

echo "case: blobs-refused names the download step that failed and nothing beyond it"
fixture 0
set +e
out=$(PATH="$work/bin:$PATH" GITHUB_REPOSITORY='' GITHUB_RUN_ID='' \
  GITHUB_RUN_ATTEMPT=$run_attempt "$read_script" blobs-refused 2>&1)
status=$?
set -e
check "exits 0, since the download step already failed the job" "$(is "$status" 0)"
check "makes no request, so it needs no GH_TOKEN" "$(is "$(calls)" 0)"
check "prints exactly one ::error:: line" "$(is "$(errors)" 1)"
check "naming the step that failed" \
  "$(contains "$(error_line)" "the step .Download every leg's blob report. failed")"
check "the run attempt it failed on" "$(contains "$(error_line)" 'on run attempt 4')"
check "and that step's own error line as where the reason is" \
  "$(contains "$(error_line)" "that step's own error line in this job's log")"
check "and that this error is a failed read and not a failed row" \
  "$(contains "$(error_line)" "This error is a failed read of the run's artifacts, not a failed browser row\.$")"
check "nor that no row failed, which this job did not read" \
  "$(is "$(contains "$(error_line)" 'no row of the suite failed')" false)"
check "while naming no GET route at all" "$(is "$(contains "$(error_line)" 'GET ')" false)"
check "no retry count this job cannot see" \
  "$(is "$(contains "$(error_line)" 'retr')" false)"
check "and nothing about what a re-run would find on the run" \
  "$(is "$(contains "$(error_line)" 're-run')" false)"

echo "case: an environment variable the step did not set"
fixture 0
set +e
out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
  GITHUB_RUN_ATTEMPT='' "$read_script" jobs "$work/out.json" "$caller" 2>&1)
status=$?
set -e
check "fails the step" "$(is "$status" 1)"
check "names the variable" \
  "$(contains "$out" 'dispatch-browser-run-reads.sh needs GITHUB_RUN_ATTEMPT in its environment')"
check "makes no request" "$(is "$(calls)" 0)"
check "and writes no out-file" "$(is "$(wrote_out_file)" no)"

fixture 0
set +e
out=$(PATH="$work/bin:$PATH" GH_TOKEN='' GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
  GITHUB_RUN_ATTEMPT=$run_attempt "$read_script" jobs "$work/out.json" "$caller" 2>&1)
status=$?
set -e
check "a jobs read without a token is refused by name too" "$(is "$status" 1)"
check "naming it" \
  "$(contains "$out" 'dispatch-browser-run-reads.sh needs GH_TOKEN in its environment')"
check "and makes no request" "$(is "$(calls)" 0)"

echo "case: a mode this script does not have"
fixture 0
drive rows "$work/out.json"
check "fails the step" "$(is "$status" 1)"
check "names what it was given" "$(contains "$out" 'It was given: rows')"
check "and what it takes" \
  "$(contains "$out" 'dispatch-browser-run-reads.sh jobs <out-file> <job>')"
check "makes no request" "$(is "$(calls)" 0)"

fixture 0
drive jobs
check "a jobs call naming no out-file fails too" "$(is "$status" 1)"
check "naming what it was given" "$(contains "$out" 'It was given: jobs$')"
check "and makes no request" "$(is "$(calls)" 0)"

fixture 0
drive jobs "$work/out.json"
check "a jobs call naming no caller fails too" "$(is "$status" 1)"
check "naming what it was given" "$(contains "$out" "It was given: jobs $work/out.json\$")"
check "and makes no request" "$(is "$(calls)" 0)"
check "and writes no out-file" "$(is "$(wrote_out_file)" no)"

summary "dispatch-browser-run-reads.sh reads this run's attempt"
