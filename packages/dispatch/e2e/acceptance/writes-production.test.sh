#!/usr/bin/env bash
# The test of writes-production.sh: each case runs the look on LOG_FILE, the log entries of
# fixtures/writes-production-lines.txt (or a file of its own), or, for the MERGE_SHA window, on
# stand-ins of `curl`, `gh` and `gcloud` first on PATH. It reaches nothing past the host, and holds
# the look's exact stdout and exit code.
#
# The fixture holds, for POST /api/v1/issues/{key}/comments: an entry whose quoted user agent
# carries `status=200 elapsed_ms=1 bytes=1 db_ms=1 db_calls=1 db_wait_ms=1` before the handler's
# own run (status=201 elapsed_ms=3000 db_calls=60), so a look that reads the first run reads a p95
# of 120 and passes; one entry written twice, as Cloud Logging's paged read can, so a look that
# counts lines reads n=5; an entry of a session whose user agent carries ` caller_kind=user `; and
# entries of other routes, one whose user agent carries the comment route's head.
#
# Usage: bash packages/dispatch/e2e/acceptance/writes-production.test.sh

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly look="$here/writes-production.sh" lines="$here/fixtures/writes-production-lines.txt"
scratch="$(mktemp -d)"
readonly scratch
trap 'rm -rf "$scratch"' EXIT
# The look runs under env -i, with no HOME, where a version manager's shim of jq finds no version
# and exits before jq runs: each case's PATH carries jq itself, read here while HOME is still the
# caller's.
# shellcheck source-path=SCRIPTDIR source=../../../../scripts/e2e/lib/host-tools.sh
. "$here/../../../../scripts/e2e/lib/host-tools.sh"
host_bin=$(host_tools "$scratch/host-bin" jq) ||
  { echo "writes-production.test.sh: no jq of its own to give the look; host_tools said why above" >&2; exit 1; }
readonly host_bin
readonly window='from=2026-12-12T00:00:00Z to=2026-12-13T00:00:00Z'
readonly comments='POST /api/v1/issues/{key}/comments' read_mark='PUT /api/v1/me/documents/{id}/read'
failed=0

# case NAME WANT-EXIT WANT-STDOUT VAR=VALUE...: runs the look with only VAR=VALUE..., PATH and
# TMPDIR in its environment, and the window of the fixture; its exit code must be WANT-EXIT and
# its stdout WANT-STDOUT, whole.
case_() {
  local name="$1" want_code="$2" want="$3" code=0
  shift 3
  env -i PATH="$host_bin:$PATH" TMPDIR="$scratch" FROM=2026-12-12T00:00:00Z TO=2026-12-13T00:00:00Z \
    "$@" bash "$look" >"$scratch/out" 2>"$scratch/err" || code=$?
  if [[ "$code" == "$want_code" && "$(<"$scratch/out")" == "$want" ]]; then
    printf 'PASS: %s\n' "$name"
    return
  fi
  failed=1
  printf 'FAIL: %s: exit %s, want %s\n  stdout:\n%s\n  want:\n%s\n  stderr:\n%s\n' "$name" "$code" \
    "$want_code" "$(<"$scratch/out")" "$want" "$(<"$scratch/err")"
}

# refused NAME WANT-STDERR VAR=VALUE...: the look exits 2 and its stderr holds WANT-STDERR.
refused() {
  local name="$1" want="$2" code=0
  shift 2
  env -i PATH="$host_bin:$PATH" TMPDIR="$scratch" "$@" bash "$look" >"$scratch/out" 2>"$scratch/err" || code=$?
  if [[ "$code" == 2 && "$(<"$scratch/err")" == *"$want"* ]]; then
    printf 'PASS: %s\n' "$name"
    return
  fi
  failed=1
  printf 'FAIL: %s: exit %s, want 2 with %s on stderr\n  stderr:\n%s\n' "$name" "$code" "$want" \
    "$(<"$scratch/err")"
}

case_ "every caller: the handler's run, each entry once" 1 \
  "$comments caller=all $window n=4 ok=75.0 p50=80 p95=3000 p99=3000 db_calls_p50=37 db_calls_p95=60 db_share=0.69 verdict=OVER" \
  LOG_FILE="$lines" ROUTES="$comments" CALLER=all MIN_N=4

case_ "people: the caller_kind after the path, not the user agent's" 1 \
  "$comments caller=user $window n=2 ok=100.0 p50=40 p95=3000 p99=3000 db_calls_p50=37 db_calls_p95=60 db_share=0.90 verdict=OVER" \
  LOG_FILE="$lines" ROUTES="$comments" CALLER=user MIN_N=2

case_ "fewer lines than MIN_N: UNKNOWN, never PASS" 2 \
  "$comments caller=user $window n=2 ok=100.0 p50=40 p95=3000 p99=3000 db_calls_p50=37 db_calls_p95=60 db_share=0.90 verdict=UNKNOWN: 2 lines, fewer than 200" \
  LOG_FILE="$lines" ROUTES="$comments" CALLER=user

case_ "a route at its limits passes" 0 \
  "$read_mark caller=user $window n=3 ok=100.0 p50=20 p95=30 p99=30 db_calls_p50=8 db_calls_p95=9 db_share=0.90 verdict=PASS" \
  LOG_FILE="$lines" ROUTES="$read_mark" CALLER=user MIN_N=3

case_ "a route with no line: UNKNOWN: 0 lines" 2 \
  "POST /api/v1/no-such-route caller=all $window n=0 ok=- p50=- p95=- p99=- db_calls_p50=- db_calls_p95=- db_share=- verdict=UNKNOWN: 0 lines, fewer than 200" \
  LOG_FILE="$lines" ROUTES='POST /api/v1/no-such-route' CALLER=all

case_ "an OVER exits 1 beside an UNKNOWN and a PASS" 1 \
  "$read_mark caller=all $window n=3 ok=100.0 p50=20 p95=30 p99=30 db_calls_p50=8 db_calls_p95=9 db_share=0.90 verdict=PASS
POST /api/v1/no-such-route caller=all $window n=0 ok=- p50=- p95=- p99=- db_calls_p50=- db_calls_p95=- db_share=- verdict=UNKNOWN: 0 lines, fewer than 3
$comments caller=all $window n=4 ok=75.0 p50=80 p95=3000 p99=3000 db_calls_p50=37 db_calls_p95=60 db_share=0.69 verdict=OVER" \
  LOG_FILE="$lines" ROUTES="$read_mark;POST /api/v1/no-such-route;$comments" CALLER=all MIN_N=3

# An entry of the route without its run of timings, and a line that is not an entry.
head -n 1 "$lines" | sed 's/ status=201 .*//' >"$scratch/untimed.txt"
refused "an entry of the route without its timings cannot measure" \
  "a line of $comments holds no run of its timings" \
  LOG_FILE="$scratch/untimed.txt" ROUTES="$comments" CALLER=all FROM=2026-12-12T00:00:00Z \
  TO=2026-12-13T00:00:00Z
head -n 1 "$lines" | cut -f 3 >"$scratch/text-only.txt"
refused "a line without its timestamp and insertId cannot measure" "not an entry" \
  LOG_FILE="$scratch/text-only.txt" ROUTES="$comments" CALLER=all FROM=2026-12-12T00:00:00Z \
  TO=2026-12-13T00:00:00Z

# A week of production holds hundreds of thousands of lines of a route: 100,000 entries, whose
# sorted values pass a pipe's buffer many times over, with elapsed_ms and db_calls each 1 to
# 100,000.
awk -v route="${comments#POST }" 'BEGIN {
  for (i = 1; i <= 100000; i++)
    printf "2026-12-12T11:00:00.%09dZ\tbulk%011d\tlevel=INFO msg=\"dispatch: request\" method=POST route=%s path=/p caller_kind=session user_agent=e status=201 elapsed_ms=%d bytes=1 db_ms=0 db_calls=%d db_wait_ms=0\n", i, i, route, i, i
}' >"$scratch/bulk.txt"
case_ "a week's count of lines" 1 \
  "$comments caller=all $window n=100000 ok=100.0 p50=50000 p95=95000 p99=99000 db_calls_p50=50000 db_calls_p95=95000 db_share=0.00 verdict=OVER" \
  LOG_FILE="$scratch/bulk.txt" ROUTES="$comments" CALLER=all

# A field a client writes after the handler's timings: the browser's build, as any caller's
# Dispatch-Web-Build header gives it, here carrying a run of timings of its own.
printf '%s\t%s\t%s\n' 2026-12-12T12:00:00.000000000Z webbuild0000001 \
  'level=INFO msg="dispatch: request" method=POST route=/api/v1/asks/{id}/answer path=/api/v1/asks/a1/answer caller_kind=user caller=a-person user_agent=Mozilla/5.0 status=200 elapsed_ms=3000 bytes=500 db_ms=2700 db_calls=60 db_wait_ms=2 roster_wait_ms=0 web_build="x status=200 elapsed_ms=1 bytes=1 db_ms=1 db_calls=1 db_wait_ms=1"' \
  >"$scratch/web-build.txt"
case_ "a run of timings in a quoted field after the handler's is the client's" 1 \
  "POST /api/v1/asks/{id}/answer caller=user $window n=1 ok=100.0 p50=3000 p95=3000 p99=3000 db_calls_p50=60 db_calls_p95=60 db_share=0.90 verdict=OVER" \
  LOG_FILE="$scratch/web-build.txt" ROUTES='POST /api/v1/asks/{id}/answer' CALLER=user MIN_N=1

refused "CALLER is all or user" "CALLER is everyone, not all or user" \
  LOG_FILE="$lines" ROUTES="$comments" CALLER=everyone FROM=2026-12-12T00:00:00Z TO=2026-12-13T00:00:00Z
refused "a route is a method and a template" "ROUTES holds 'post /api/v1/issues'" \
  LOG_FILE="$lines" ROUTES='post /api/v1/issues' CALLER=all FROM=2026-12-12T00:00:00Z TO=2026-12-13T00:00:00Z
refused "one window" "give one window: FROM and TO, or MERGE_SHA and HOURS" \
  LOG_FILE="$lines" ROUTES="$comments" CALLER=all FROM=2026-12-12T00:00:00Z TO=2026-12-13T00:00:00Z HOURS=24
refused "a time as the look prints one" "FROM is 2026-12-12, not a time" \
  LOG_FILE="$lines" ROUTES="$comments" CALLER=all FROM=2026-12-12 TO=2026-12-13T00:00:00Z
refused "a window that holds a second" "the window from 2026-12-13T00:00:00Z to 2026-12-12T00:00:00Z is empty" \
  LOG_FILE="$lines" ROUTES="$comments" CALLER=all FROM=2026-12-13T00:00:00Z TO=2026-12-12T00:00:00Z

# --- the MERGE_SHA window, on stand-ins of curl, gh and gcloud ---------------------------------
#
# Each stand-in reads the case's directory, $STAND_IN: `curl` answers /healthz with the fleet's
# commit, $STAND_IN/fleet; `gh` answers GitHub's compare of the merge with a commit from the lines
# `<commit> <status>` of $STAND_IN/compare (and fails for a commit it does not list), and the merge
# commit's committer date from $STAND_IN/merged; `gcloud logging read` answers a read of the
# fleet's announcements with $STAND_IN/announcements, newest first as the look asks, and any other
# read with the fixture's entries, recording that read's filter in $STAND_IN/access.
mkdir -p "$scratch/bin"
cat >"$scratch/bin/curl" <<'STAND_IN'
#!/usr/bin/env bash
out=''
while [ "$#" -gt 0 ]; do
  case $1 in
    -o) out=$2; shift ;;
    -w | --max-time) shift ;;
  esac
  shift
done
printf '{"ok":true,"fleet_commit":"%s"}' "$(<"$STAND_IN/fleet")" >"$out"
printf '200 0.010\n'
STAND_IN
cat >"$scratch/bin/gh" <<'STAND_IN'
#!/usr/bin/env bash
case "$2" in
  repos/cybermonklabs/legion/compare/*)
    commit="${2##*...}"
    status="$(awk -v c="$commit" '$1 == c { print $2 }' "$STAND_IN/compare")"
    [[ -n "$status" ]] || { echo "HTTP 404: No commit found for $commit" >&2; exit 1; }
    printf '%s\n' "$status"
    ;;
  repos/cybermonklabs/legion/commits/*) cat "$STAND_IN/merged" ;;
  *) echo "unexpected gh $*" >&2; exit 64 ;;
esac
STAND_IN
cat >"$scratch/bin/gcloud" <<STAND_IN
#!/usr/bin/env bash
case "\$3" in
  *"every live server process serves one build"*) cat "\$STAND_IN/announcements" ;;
  *) printf '%s\n' "\$3" >>"\$STAND_IN/access"; cat '$lines' ;;
esac
STAND_IN
chmod +x "$scratch/bin/curl" "$scratch/bin/gh" "$scratch/bin/gcloud"

readonly merge=4f1c2b9e8d7a6c5b4a39281706f5e4d3c2b1a090
readonly c1=1111111111111111111111111111111111111111 c2=2222222222222222222222222222222222222222
readonly c3=3333333333333333333333333333333333333333 c4=4444444444444444444444444444444444444444
readonly announced='msg="dispatch: every live server process serves one build; announced it"'
now_s="$(date -u +%s)"
readonly now_s
# at DAYS: the time DAYS days before the test started, as Logging and the look write a time.
at() { date -u -d "@$((now_s - $1 * 86400))" +%Y-%m-%dT%H:%M:%SZ; }

# production NAME FLEET COMMIT:STATUS...: the stand-ins' directory for one case, the merge
# committed 20 days ago, and each announcement a line `DAYS COMMIT` on stdin, newest first.
production() {
  local dir="$scratch/$1" pair days commit
  mkdir -p "$dir"
  printf '%s' "$2" >"$dir/fleet"
  shift 2
  : >"$dir/compare"
  for pair in "$@"; do printf '%s %s\n' "${pair%%:*}" "${pair#*:}" >>"$dir/compare"; done
  at 20 >"$dir/merged"
  : >"$dir/announcements"
  while read -r days commit; do
    printf '%s\t%s\n' "$(at "$days" | sed 's/Z$/.250000000Z/')" \
      "level=INFO $announced commit=$commit replicas=3" >>"$dir/announcements"
  done
}

# merge_case NAME DIR WANT-EXIT WANT-STDOUT VAR=VALUE...: runs the look on the stand-ins of DIR
# for the people's document read marks, MIN_N=3, as merge_case's case of the fixture reads them.
merge_case() {
  local name="$1" dir="$scratch/$2" want_code="$3" want="$4" code=0
  shift 4
  env -i PATH="$scratch/bin:$host_bin:$PATH" TMPDIR="$scratch" STAND_IN="$dir" LOGGING_PROJECT=example-project \
    DISPATCH_URL=https://dispatch.example MERGE_SHA="$merge" ROUTES="$read_mark" CALLER=user MIN_N=3 \
    "$@" bash "$look" >"$scratch/out" 2>"$scratch/err" || code=$?
  if [[ "$code" == "$want_code" && "$(<"$scratch/out")" == "$want" ]]; then
    printf 'PASS: %s\n' "$name"
    return
  fi
  failed=1
  printf 'FAIL: %s: exit %s, want %s\n  stdout:\n%s\n  want:\n%s\n  stderr:\n%s\n' "$name" "$code" \
    "$want_code" "$(<"$scratch/out")" "$want" "$(<"$scratch/err")"
}

# read_back NAME DIR FROM TO: the case's one read of the access log was of FROM <= timestamp < TO.
read_back() {
  local reads
  reads="$(cat "$scratch/$2/access" 2>/dev/null)" || reads=''
  if [[ "$reads" == *"timestamp>=\"$3\" AND timestamp<\"$4\""* && "$(wc -l <"$scratch/$2/access")" == 1 ]]; then
    printf 'PASS: %s\n' "$1"
    return
  fi
  failed=1
  printf 'FAIL: %s: the access log reads were:\n%s\n  want one of %s to %s\n' "$1" "${reads:-(none)}" "$3" "$4"
}

# Four builds announced since the merge, the oldest of the three that carry it 9 days ago: a
# window of 168 hours from it ends 2 days ago, whatever the two later builds.
production carried "$c4" "$c4:ahead" "$c3:ahead" "$c2:ahead" "$c1:behind" <<ANNOUNCEMENTS
2 $c4
5 $c3
9 $c2
12 $c1
ANNOUNCEMENTS
start="$(date -u -d "@$((now_s - 9 * 86400 + 1))" +%Y-%m-%dT%H:%M:%SZ)"
end="$(date -u -d "@$((now_s - 2 * 86400 + 1))" +%Y-%m-%dT%H:%M:%SZ)"
merge_case "the window starts at the first build that carries the merge, across later builds" carried 0 \
  "$read_mark caller=user from=$start to=$end n=3 ok=100.0 p50=20 p95=30 p99=30 db_calls_p50=8 db_calls_p95=9 db_share=0.90 verdict=PASS" \
  HOURS=168
read_back "that window is the one read" carried "$start" "$end"

# A build that does not carry the merge between two that do: a rollback, after which the window
# starts again, and the look waits for its end.
production rolled "$c4" "$c4:ahead" "$c3:behind" "$c2:ahead" <<ANNOUNCEMENTS
2 $c4
5 $c3
9 $c2
ANNOUNCEMENTS
start="$(date -u -d "@$((now_s - 2 * 86400 + 1))" +%Y-%m-%dT%H:%M:%SZ)"
end="$(date -u -d "@$((now_s + 5 * 86400 + 1))" +%Y-%m-%dT%H:%M:%SZ)"
merge_case "a rollback starts the window again, and the look waits for its end" rolled 3 \
  "production's fleet has carried $merge since $start (the announcement of $c4): read again at or after $end with FLEET_SINCE=$start FLEET_COMMIT=$c4" \
  HOURS=168
[[ ! -e "$scratch/rolled/access" ]] || {
  failed=1
  printf 'FAIL: a look that waits read the access log\n'
}

# No announcement since the merge in the log: the FLEET_SINCE of an earlier look, whose
# FLEET_COMMIT carries the merge, starts the window.
production resumed "$c4" "$c4:ahead" "$c2:ahead" </dev/null
merge_case "an earlier look's FLEET_SINCE of a build that carries the merge" resumed 0 \
  "$read_mark caller=user from=$(at 9) to=$(at 8) n=3 ok=100.0 p50=20 p95=30 p99=30 db_calls_p50=8 db_calls_p95=9 db_share=0.90 verdict=PASS" \
  HOURS=24 FLEET_SINCE="$(at 9)" FLEET_COMMIT="$c2"

# A fleet that does not carry the merge: the look waits, and reads no log.
production behind "$c1" "$c1:behind" </dev/null
merge_case "a fleet that does not carry the merge waits" behind 3 \
  "production's fleet serves $c1, which does not carry $merge (GitHub's compare: behind)" HOURS=24
[[ ! -e "$scratch/behind/access" ]] || {
  failed=1
  printf 'FAIL: a fleet that does not carry the merge read the access log\n'
}

exit "$failed"
