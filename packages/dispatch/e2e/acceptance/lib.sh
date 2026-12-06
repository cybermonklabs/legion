# shellcheck shell=bash
# The preamble the acceptance drivers share: the bearer each run reads, the directory it works in,
# the lines it prints for a check, the CLI it runs and the steps of the three looks at production.
# Sourced, never run. Each function that refuses prints why on stderr and exits the calling script
# with 2; one that names its usage calls the caller's own `usage`.
#
# The functions below read what the run sets: `token` (read_bearer), `work` (work_dir), and
# `bun_bin`, `saved_path`, `saved_tmpdir` and the `home` and `state` directories under $work
# (cli_env). `cli` needs three more, which each driver sets itself and nothing here sets: the
# `base` URL it talks to, the driver's own `session` and its `cli_entry`. `hold_roles` sends
# through the driver's own `send` function, which nothing here defines either.
#
# The check vocabulary below (body, want_status, expect, query) reads the caller's own `work`,
# `status`, `base` and `database_url`, which every driver sets after sourcing this file and before
# its first check: a function resolves them when it runs, not when it is read. Those four are
# named below so a reader of this file - and shellcheck, which reads one file at a time - sees what
# it reads of its caller. The caller assigns each before its first check, and may make its own
# readonly afterwards.
: "${work:=}" "${status:=}" "${base:=}" "${database_url:=}"

# require_env NAME…: refuses the first named environment variable that is unset or empty.
require_env() {
  local variable
  for variable in "$@"; do
    if [[ -z "${!variable:-}" ]]; then
      printf 'required environment variable %s is unset\n' "$variable" >&2
      usage
      exit 2
    fi
  done
}

# loopback_database_url URL: succeeds only for a single loopback postgres URL authority.
# Connection overrides and escaped parameter names are refused, and so is any `@` after the
# authority: libpq reads user credentials up to the first `@` or `/`, not stopping at `?`, so a query
# value holding `@` can name the host, and an override can replace even an explicit loopback one.
loopback_database_url() {
  local url="$1" authority host query parameter name
  [[ "$url" == postgres://* || "$url" == postgresql://* ]] || return 1
  [[ "$url" != *\#* ]] || return 1
  authority="${url#*://}"
  authority="${authority%%[/?]*}"
  [[ "${url#*://"$authority"}" != *@* ]] || return 1
  host="${authority#*@}"
  [[ "$host" =~ ^(127\.0\.0\.1|localhost|\[::1\])(:[0-9]+)?$ ]] || return 1
  if [[ "$url" == *\?* ]]; then
    query="${url#*\?}"
    while :; do
      parameter="${query%%&*}"
      name="${parameter%%=*}"
      case "$name" in host | hostaddr | service | *%*) return 1 ;; esac
      [[ "$query" == *'&'* ]] || break
      query="${query#*&}"
    done
  fi
}

# require_commands COMMAND…: refuses the first named command that is not on PATH.
require_commands() {
  local command
  for command in "$@"; do
    command -v "$command" >/dev/null || {
      printf 'required command %s is unavailable\n' "$command" >&2
      exit 2
    }
  done
}

# read_bearer sets the caller's unexported `token` to the agent bearer, DISPATCH_TOKEN or else
# DISPATCH_TOKEN_FILE's contents trimmed of surrounding whitespace, and refuses an unreadable file
# or an empty bearer. It never prints the bearer, and it unsets both variables, so no child process
# the caller starts inherits the bearer from its environment.
read_bearer() {
  if [[ -n "${DISPATCH_TOKEN:-}" ]]; then
    token="$DISPATCH_TOKEN"
  elif [[ -n "${DISPATCH_TOKEN_FILE:-}" ]]; then
    [[ -r "$DISPATCH_TOKEN_FILE" ]] || {
      printf 'DISPATCH_TOKEN_FILE names %s, which cannot be read\n' "$DISPATCH_TOKEN_FILE" >&2
      exit 2
    }
    token="$(<"$DISPATCH_TOKEN_FILE")"
    token="${token#"${token%%[![:space:]]*}"}"
    token="${token%"${token##*[![:space:]]}"}"
  else
    printf 'set DISPATCH_TOKEN or DISPATCH_TOKEN_FILE to an agent bearer\n' >&2
    usage
    exit 2
  fi
  [[ -n "$token" ]] || {
    printf 'the agent bearer is empty\n' >&2
    exit 2
  }
  unset DISPATCH_TOKEN DISPATCH_TOKEN_FILE
}

# work_dir sets the caller's `work` to a directory of its own, which the caller removes. The umask
# is the run's own, so nothing it writes there is readable by another account.
work_dir() {
  umask 077
  work="$(mktemp -d)"
  readonly work
}

# cli_env saves what `cli` needs from the environment it scrubs — the caller's `bun_bin`,
# `saved_path` and `saved_tmpdir` — and makes the `home` and `state` directories under $work that
# `cli` points the CLI at. A driver that runs the CLI calls it after work_dir.
cli_env() {
  bun_bin="$(command -v bun)"
  readonly bun_bin
  readonly saved_path="$PATH"
  readonly saved_tmpdir="${TMPDIR:-}"
  mkdir "$work/home" "$work/state"
}

pass() { printf 'PASS: %s %s\n' "$1" "$2"; }
fail() {
  printf 'FAIL: %s %s: %s\n' "$1" "$2" "$3" >&2
  exit 1
}
skip() { printf 'SKIP: %s %s\n' "$1" "$2"; }

# body: the head of the last answer's body, for a failure message.
body() { head -c 600 "$work/body"; }

# want_status CODE SECTION WHAT: the last answer's status is CODE.
want_status() {
  [[ "$status" == "$1" ]] || fail "$2" "$3" "HTTP $status, want $1: $(body)"
}

# expect SECTION WHAT WANT JQ-ARGS...: jq -cS JQ-ARGS over the last answer's body prints WANT.
expect() {
  local section="$1" what="$2" want="$3" got
  shift 3
  got="$(jq -cS "$@" "$work/body" 2>&1)" || fail "$section" "$what" "jq: $got; body: $(body)"
  [[ "$got" == "$want" ]] || fail "$section" "$what" "got $got, want $want"
  pass "$section" "$what"
}

# q VALUE: VALUE as one path or query component of a URL.
# shellcheck disable=SC2016 # the jq filter names a jq variable, not a shell one
q() { jq -rn --arg v "$1" '$v|@uri'; }

# query SECTION WHAT SQL: one value of one row, read through DATABASE_URL into $answer. psql runs
# without PGHOSTADDR, which libpq would otherwise connect to in place of the DSN's host, and without
# PGSERVICE and PGSERVICEFILE, whose service entry can carry a hostaddr of its own: the DSN alone
# names the server, as the loopback guard read it.
# shellcheck disable=SC2034 # $answer is this function's answer, read by its caller
query() {
  local section="$1" what="$2" sql="$3"
  answer="$(env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -Atqc "$sql" 2>"$work/psql")" ||
    fail "$section" "$what" "psql: $(<"$work/psql")"
}

# The real `dispatch` CLI as an agent session runs it, in an environment holding only what this
# driver names: nothing a calling shell exported (its Dispatch URL, token file or Envoy config)
# reaches it. It reads the caller's $base, $token, $session, $work, $cli_entry and what cli_env
# saved.
cli() {
  (
    set +x
    local name
    local -a exported
    mapfile -t exported < <(compgen -e)
    for name in "${exported[@]}"; do
      unset "$name" 2>/dev/null || true
    done
    export PATH="$saved_path" HOME="$work/home" DISPATCH_STATE_DIR="$work/state"
    if [[ -n "$saved_tmpdir" ]]; then
      export TMPDIR="$saved_tmpdir"
    fi
    # shellcheck disable=SC2154 # session is set by the driver that sources this file
    export DISPATCH_HOST=omp DISPATCH_SESSION_ID="$session" DISPATCH_URL="$base"
    export DISPATCH_TOKEN="$token"
    # shellcheck disable=SC2154 # cli_entry is set by the driver that sources this file
    exec "$bun_bin" "$cli_entry" "$@"
  )
}

# run SECTION WHAT ARGS...: runs the CLI with ARGS, its output in $work/out; a non-zero exit fails.
run() {
  local section="$1" what="$2"
  shift 2
  cli "$@" >"$work/out" 2>&1 || fail "$section" "$what" "dispatch $1 exited $?: $(<"$work/out")"
}

# hold_roles SECTION ISSUE ROLE=SESSION...: publishes the session that holds each named Legion role
# of ISSUE, the issue's whole set, as the Legion daemon of ISSUE's project publishes it: PUT
# /api/v1/issues/ISSUE/role-holders through the caller's own `send` (METHOD PATH JSON, over the
# agent bearer), naming the session legion-daemon:<PROJECT>, <PROJECT> the key up to its first `-`.
# Dispatch stores, as a result's role, the role its recording session holds on the issue it is
# recorded on, so a driver that reads a role back gives its session that role before its first
# result there. A server with DISPATCH_LEGION_STATUS_SCOPE on takes the write from a daemon's own
# broker token alone, and a project with proven_sessions on from a credential that proves that
# session, so the shared bearer publishes only where both are off, as on the local harness.
# shellcheck disable=SC2016 # the jq filter names jq variables, not shell ones
hold_roles() {
  local section="$1" issue="$2"
  shift 2
  send PUT "/api/v1/issues/$issue/role-holders" "$(jq -nc --arg d "legion-daemon:${issue%%-*}" \
    '{actor: {kind: "session", id: $d},
      holders: [$ARGS.positional[] | split("=") | {role: .[0], session: (.[1:] | join("="))}]}' \
    --args "$@")"
  want_status 200 "$section" "give the roles of $issue: $*"
  pass "$section" "gave the roles of $issue: $*"
}

# The looks at production, priorities-production.sh, priority-list-production.sh and
# priority-page-production.sh, share what follows: each reads Dispatch's access log in
# production's container logs, and only once production's fleet serves a commit that carries
# MERGE_SHA. A look that cannot measure prints why on stderr and exits 2, as a refusal above does;
# a look that waits prints its line on stdout and exits 3. `fetch` reads the caller's `max_time_s`
# and `work`, `fleet_commit` its `base` and `work`, `carries` its `merge` (MERGE_SHA, checked) and
# `work`, `container_log`, through which `access_log` reads, its `work` and LOGGING_PROJECT,
# `announcement`, through which `fleet_since` reads, its `fleet` and `work`, and `fleet_waits` its
# `fleet`, `since_s` and `since` as the caller leaves them. The two probes of the issue list send
# reads of their own, whose steps come last and name what they read of the look.

# cannot_measure WHY: the look cannot measure (exit 2).
cannot_measure() {
  printf '%s\n' "$1" >&2
  exit 2
}

# stamp SECONDS: the time SECONDS after the epoch, as a look prints a time.
# shellcheck disable=SC2016 # the jq filter names a jq variable, not a shell one
stamp() { jq -rn --argjson s "$1" '$s | todateiso8601'; }

# epoch NAME: sets `epoch_s` to the time the variable NAME holds, in seconds since the epoch. A
# time a look does not print cannot be measured against.
# shellcheck disable=SC2016 # the jq filter names a jq variable, not a shell one
# shellcheck disable=SC2034 # $epoch_s is this function's answer, read by its caller
epoch() {
  local pattern='^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$'
  [[ "${!1}" =~ $pattern ]] ||
    cannot_measure "$1 is ${!1}, not a time as this script prints one (YYYY-MM-DDTHH:MM:SSZ)"
  epoch_s="$(jq -rn --arg t "${!1}" '$t | fromdateiso8601 | floor')"
}

# p90 FILE: the p90 of the numbers FILE holds, one a line: the value at rank ceil(0.9 n) of them in
# ascending order.
p90() {
  local -a sorted
  mapfile -t sorted < <(sort -n "$1")
  local rank=$(((9 * ${#sorted[@]} + 9) / 10))
  printf '%s' "${sorted[rank - 1]}"
}

# fleet_commit CODE: sets `fleet` to /healthz's `fleet_commit`, the commit every live server
# process serves, from the answer of GET $base/healthz the caller wrote to $work/healthz, CODE its
# status (000 where none came) and curl's stderr in $work/curl. No answer ends the look, which
# cannot measure; an answer that names no one commit ends it too, and the look waits.
fleet_commit() {
  [[ "$1" =~ ^[0-9]{3}$ && "$1" != 000 ]] ||
    cannot_measure "GET $base/healthz got no answer: $(head -c 300 "$work/curl" | tr '\n' ' ')"
  fleet="$(jq -r '.fleet_commit // empty' "$work/healthz" 2>/dev/null)" || fleet=''
  if [[ ! "$fleet" =~ ^[0-9a-f]{40}$ ]]; then
    printf "production's fleet serves no one commit: GET /healthz answered HTTP %s with fleet_commit %s\n" \
      "$1" "${fleet:-null}"
    exit 3
  fi
}

# carries COMMIT: GitHub's compare of MERGE_SHA with COMMIT. Sets `compared`, its status, and
# `carried`, yes where COMMIT carries MERGE_SHA (`identical` or `ahead`) and no where it does not
# (`behind` or `diverged`). A compare GitHub does not answer ends the look, which waits.
# shellcheck disable=SC2034 # $carried is this function's answer, read by its caller
# shellcheck disable=SC2154 # merge is set by the look that sources this file
carries() {
  if ! compared="$(gh api "repos/cybermonklabs/legion/compare/$merge...$1" --jq .status \
    2>"$work/gh" </dev/null)"; then
    printf 'GitHub did not answer whether %s carries %s: %s\n' "$1" "$merge" \
      "$(head -c 300 "$work/gh" | tr '\n' ' ')"
    exit 3
  fi
  case "$compared" in
    identical | ahead) carried=yes ;;
    behind | diverged) carried=no ;;
    *)
      printf "GitHub's compare of %s with %s answered %s, which says neither way whether it carries it\n" \
        "$merge" "$1" "${compared:-nothing}"
      exit 3
      ;;
  esac
}

# container_log [FLAG...] TERM...: the entries of production's container logs in Dispatch's
# namespace that each TERM of a Logging filter matches as well, from `gcloud logging read` with each
# FLAG (each starts with `--`, as `--format=...`) into $work/log. A read that fails ends the look,
# which cannot measure.
container_log() {
  local filter
  local -a flags=()
  while [[ "${1:-}" == --* ]]; do
    flags+=("$1")
    shift
  done
  printf -v filter '%s AND ' 'resource.type="k8s_container"' \
    'resource.labels.namespace_name="dispatch"' "$@"
  gcloud logging read "${filter% AND }" --project "$LOGGING_PROJECT" "${flags[@]}" \
    >"$work/log" 2>"$work/gcloud" </dev/null ||
    cannot_measure "gcloud logging read failed: $(head -c 600 "$work/gcloud" | tr '\n' ' ')"
}

# access_log TERM...: the lines of Dispatch's access log in production's container logs that each
# TERM of a Logging filter matches as well, into $work/log (container_log).
access_log() {
  container_log --format='value(textPayload)' 'textPayload:"msg=\"dispatch: request\""' "$@"
}

# request_fields LINE WHOSE: sets `status` and `elapsed`, the status and the elapsed_ms LINE holds,
# an access log line of a request with a space before and after it. A line that lacks either ends
# the run, which cannot measure, on `WHOSE holds no status:LINE` or `WHOSE holds no
# elapsed_ms:LINE`.
# shellcheck disable=SC2034 # $status and $elapsed are this function's answer, read by its caller
request_fields() {
  [[ "$1" =~ \ status=([0-9]+)\  ]] || cannot_measure "$2 holds no status:$1"
  status=$((10#${BASH_REMATCH[1]}))
  [[ "$1" =~ \ elapsed_ms=([0-9]+)\  ]] || cannot_measure "$2 holds no elapsed_ms:$1"
  elapsed=$((10#${BASH_REMATCH[1]}))
}

# announcement: the server's newest announcement of a build in production's container logs over
# the 7 days before now, the entry's own time and its line. The server writes that line once, when
# every live server process serves one build
# (packages/envoy/internal/dispatch/startup/started.go). Sets `announced`, the commit the line's
# `commit` field names, empty where the log holds no such line or the line names no commit; and
# `announced_s`, the entry's time in seconds since the epoch, a fraction of a second counted as a
# whole one, so that three hours from it are never less than three hours of the build, and 0 where
# the line names another commit than the fleet's, whose time no look reads.
announcement() {
  local time='' line='' whole fraction
  local msg='msg="dispatch: every live server process serves one build; announced it"'
  local commit_field=' commit=([0-9a-f]{40}) '
  local entry_time='^([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(\.[0-9]+)?Z$'
  announced='' announced_s=0
  container_log --freshness=7d --order=desc --limit=1 --format='value(timestamp,textPayload)' \
    "textPayload:\"${msg//\"/\\\"}\""
  IFS=$'\t' read -r time line <"$work/log" || true
  line=" $line "
  [[ "$line" == *" $msg "* && "$line" =~ $commit_field ]] || return 0
  announced="${BASH_REMATCH[1]}"
  [[ "$announced" == "$fleet" ]] || return 0
  [[ "$time" =~ $entry_time ]] ||
    cannot_measure "the log entry of the fleet's announcement of $announced holds the time $time, not one as Logging writes it (YYYY-MM-DDTHH:MM:SS[.fraction]Z)"
  # shellcheck disable=SC2034 # `epoch` reads `whole` through its name
  whole="${BASH_REMATCH[1]}Z" fraction="${BASH_REMATCH[2]}"
  epoch whole
  announced_s="$epoch_s"
  [[ "$fraction" != *[1-9]* ]] || announced_s=$((announced_s + 1))
}

# fleet_since NOW: sets `since_s`, the start of a look's three hours, in seconds since the epoch;
# `since`, that time as a look prints it; and `earlier_s`, the moment FLEET_SINCE names where
# FLEET_COMMIT is the fleet's commit, and 0 otherwise. `since_s` is the time of the server's
# newest announcement (`announcement`) where that names the fleet's commit, the moment the fleet
# began to serve it; else the FLEET_SINCE an earlier look named where FLEET_COMMIT is the fleet's
# commit, so a deploy between two looks starts the three hours over; else NOW.
# shellcheck disable=SC2034 # $since_s, $since and $earlier_s are this function's answer, read by
# its caller
fleet_since() {
  earlier_s=0
  if [[ -n "${FLEET_SINCE:-}" && "${FLEET_COMMIT:-}" == "$fleet" ]]; then
    epoch FLEET_SINCE
    earlier_s="$epoch_s" since_s="$epoch_s" since="$FLEET_SINCE"
  else
    since_s="$1" since="$(stamp "$1")"
  fi
  announcement
  if [[ "$announced" == "$fleet" ]]; then
    since_s="$announced_s" since="$(stamp "$announced_s")"
  fi
}

# fleet_waits NOW WAIT: where WAIT seconds from `since_s` are still to come at NOW, the look ends
# on the line that names what the next look takes, and waits (exit 3). It reads `fleet`, `since_s`
# and `since` as its caller leaves them: the priorities look raises them to `earlier_s` between
# `fleet_since` and this call.
fleet_waits() {
  local at="$1" wait_s="$2"
  ((at < since_s + wait_s)) || return 0
  printf "production's fleet serves %s, and its three hours start at %s: read again at or after %s with FLEET_SINCE=%s FLEET_COMMIT=%s\n" \
    "$fleet" "$since" "$(stamp $((since_s + wait_s)))" "$since" "$fleet"
  exit 3
}

# now: the host's clock, in seconds since the epoch. A clock that answers no count of seconds ends
# the look, which cannot measure.
now() {
  local seconds
  seconds="$(date -u +%s)"
  [[ "$seconds" =~ ^[0-9]+$ ]] || cannot_measure "date -u +%s answered $seconds, not a count of seconds"
  printf '%s' "$seconds"
}

# fetch OUT URL [CURL-ARGS...]: one GET of URL, its body in OUT and curl's stderr in $work/curl.
# Sets `code`, 000 where no answer came, and `elapsed_us`, curl's time_total in microseconds, the
# whole --max-time where curl wrote none.
# shellcheck disable=SC2034 # $elapsed_us is this function's answer, read by its caller
# shellcheck disable=SC2154 # max_time_s is set by the look that sources this file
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

# The probes of the issue list, priority-list-production.sh's reads of its three forms and
# priority-page-production.sh's reads of the page's first-rows request, each named by its
# User-Agent, whose access log lines a look reads back. The probe id is the fleet's commit, a slash
# and 16 random hex digits. A later look takes the probe's PROBE_ID, PROBE_AT and PROBE_STOPPED,
# sends nothing, and reads that probe's lines back. The steps below read what the look sets:
# `forms`, the forms in the order the probe sends them; `reads_per_form` and `stop_after`;
# `wanted`, yes where the look measures a fleet that carries MERGE_SHA and no where BEFORE_DEPLOY=1
# measures one that does not, and `before_deploy`; `log_window_s`, `log_pause_s` and `log_pauses`;
# `base`, `merge` and `work`. `probe_log_wait` calls the look's own `read_log` and `complete`, as
# `hold_roles` calls its `send`.

# fleet_serves_merge WAIT: the steps before a probe is sent. /healthz's `fleet_commit` must carry
# MERGE_SHA by GitHub's compare (`wanted` yes), or with BEFORE_DEPLOY=1 must not (`wanted` no), and
# the look waits otherwise (exit 3); then that commit must have served for WAIT seconds since
# FLEET_SINCE (`fleet_since`, `fleet_waits`), which BEFORE_DEPLOY=1 skips. Sets `fleet`.
# shellcheck disable=SC2154 # what this reads the look sets, as the probes' steps above say
fleet_serves_merge() {
  local now_s
  fetch "$work/healthz" "$base/healthz"
  fleet_commit "$code"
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
  if ((before_deploy)); then
    printf "production's fleet serves %s, which does not carry %s (GitHub's compare: %s): BEFORE_DEPLOY=1 measures it\n" \
      "$fleet" "$merge" "$compared"
  else
    now_s="$(now)"
    fleet_since "$now_s"
    fleet_waits "$now_s" "$1"
  fi
}

# largest_priority: the live priority with the most open issues by GET /api/v1/priorities, which
# counts each priority's open work by status (`work.by_status`). Sets `priority` and `open_issues`,
# and prints them. An answer other than 200, or one that names no live priority with an open
# issue, ends the look, which cannot measure.
# shellcheck disable=SC2034 # $priority and $open_issues are this function's answer
largest_priority() {
  local largest
  fetch "$work/priorities" "$base/api/v1/priorities" -H "@$work/auth"
  [[ "$code" == 200 ]] ||
    cannot_measure "GET /api/v1/priorities answered HTTP $code: $(head -c 300 "$work/priorities" 2>/dev/null)"
  largest="$(jq -r '[.priorities[]? | {id, open: ([.work.by_status[]?] | add // 0)}]
    | sort_by(-.open) | .[0] // empty | "\(.id) \(.open)"' "$work/priorities" 2>/dev/null)" || largest=''
  read -r priority open_issues <<<"$largest" || true
  [[ -n "${priority:-}" && "${open_issues:-0}" =~ ^[1-9][0-9]*$ ]] ||
    cannot_measure "no live priority has an open issue: $(head -c 300 "$work/priorities")"
  printf 'priority %s: %s open issues\n' "$priority" "$open_issues"
}

# probe_starts: the probe a look sends. Sets `probe_id`, the fleet's commit, a slash and 16 random
# hex digits; `probe_at_s`, a minute before now, from which the look reads the probe's lines back;
# and `probe_at`, that time as a look prints it.
# shellcheck disable=SC2034 # what this function sets is its answer, read by its caller
# shellcheck disable=SC2154 # what this reads the look sets, as the probes' steps above say
probe_starts() {
  probe_id="$fleet/$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
  [[ "$probe_id" =~ ^[0-9a-f]{40}/[0-9a-f]{16}$ ]] || cannot_measure "no probe id could be made: $probe_id"
  probe_at_s=$(($(now) - 60))
  probe_at="$(stamp "$probe_at_s")"
}

# probe_inputs: an earlier look's probe, PROBE_ID, PROBE_AT and PROBE_STOPPED as the line that ends
# a look prints them, all three or none. Sets `replay` to 1 where they are given, and then
# `probe_id`, `probe_commit` (the commit inside the probe id), `probe_at`, `probe_at_s` (PROBE_AT
# in seconds since the epoch) and `stopped`; and to 0 where none is. A value no look prints ends
# the look, which cannot measure.
# shellcheck disable=SC2034 # what this function sets is its answer, read by its caller
# shellcheck disable=SC2154 # what this reads the look sets, as the probes' steps above say
probe_inputs() {
  local names
  replay=0
  [[ -n "${PROBE_ID:-}${PROBE_AT:-}${PROBE_STOPPED:-}" ]] || return 0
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
  printf -v names '%s|' "${forms[@]}"
  if [[ "$stopped" =~ ^(${names%|}):([0-9]+)$ ]]; then
    ((10#${BASH_REMATCH[2]} >= stop_after && 10#${BASH_REMATCH[2]} <= reads_per_form)) ||
      cannot_measure "PROBE_STOPPED is $stopped: a probe stops after $stop_after to $reads_per_form reads of a form"
  elif [[ "$stopped" != none ]]; then
    cannot_measure "PROBE_STOPPED is $stopped, not none or a form and the reads sent of it, as ${forms[0]}:$stop_after"
  fi
  replay=1
}

# probe_replays: the step of a look that took an earlier probe (`replay`): the commit inside its
# probe id must carry MERGE_SHA, or with BEFORE_DEPLOY=1 must not, else the probe read another
# build and the look cannot measure.
# shellcheck disable=SC2154 # what this reads the look sets, as the probes' steps above say
probe_replays() {
  local relation
  carries "$probe_commit"
  if [[ "$carried" != "$wanted" ]]; then
    if [[ "$carried" == yes ]]; then relation='carries'; else relation='does not carry'; fi
    cannot_measure "probe $probe_id read $probe_commit, which $relation $merge (GitHub's compare: $compared)${BEFORE_DEPLOY:+ under BEFORE_DEPLOY=1}: it read another build"
  fi
  printf 'PROBE_ID given: this look sends nothing and reads back the lines of probe %s\n' "$probe_id"
}

# probe_log_wait: the probe's lines the log holds (the look's `read_log`), read again every
# `log_pause_s` seconds, at most `log_pauses` times, until the log holds every line the probe sent
# (the look's `complete`).
# shellcheck disable=SC2154 # what this reads the look sets, as the probes' steps above say
probe_log_wait() {
  local pauses=0
  read_log
  until complete || ((pauses >= log_pauses)); do
    sleep "$log_pause_s"
    pauses=$((pauses + 1))
    read_log
  done
}

# probe_ends MISSING RESTART: the line a look that did not fail ends on where it waits (exit 3),
# from the host's clock (`now`). With MISSING 1 the log lacks lines of the probe: within the two
# hours after PROBE_AT the look is read again in ten minutes with the probe's values; after them
# those lines are lost. With RESTART 1 a form stopped where the server was not slow. Each of those
# two owes a new probe an hour from now. With neither, the look goes on.
# shellcheck disable=SC2154 # what this reads the look sets, as the probes' steps above say
probe_ends() {
  local now_s
  (($1 || $2)) || return 0
  now_s="$(now)"
  if (($1)); then
    if ((now_s < probe_at_s + log_window_s)); then
      printf 'read again at or after %s with PROBE_ID=%s PROBE_AT=%s PROBE_STOPPED=%s\n' \
        "$(stamp $((now_s + 600)))" "$probe_id" "$probe_at" "$stopped"
      exit 3
    fi
    printf 'the lines of probe %s the log lacks are lost: two hours have passed since PROBE_AT\n' "$probe_id"
  fi
  printf 'read again at or after %s with no PROBE_ID\n' "$(stamp $((now_s + 3600)))"
  exit 3
}

# The check of the priority page in the lab, priority-page-lab.sh, judges its browser run's loads
# with these, which read the caller's `most_rows`: the most rows a load's first-page read may ask
# for.

# navigation_line FILE: `navigation to the first row: p90 N ms over M loads`, the times FILE holds,
# one a line, from each load's navigation to its first row; nothing where it holds none.
navigation_line() {
  [[ -s "$1" ]] || return 0
  printf 'navigation to the first row: p90 %d ms over %d loads\n' "$(p90 "$1")" "$(wc -l <"$1")"
}

# first_page_read URL: whether URL is a first-page read: a read from offset 0 (or naming no
# offset) whose limit is 1 to `most_rows`.
# shellcheck disable=SC2154 # most_rows is set by the check that sources this file
first_page_read() {
  local limit offset=0
  [[ "$1" =~ [?\&]limit=([0-9]+)(\&|$) ]] || return 1
  limit="${BASH_REMATCH[1]}"
  [[ "$1" =~ [?\&]offset=([0-9]+)(\&|$) ]] && offset="${BASH_REMATCH[1]}"
  ((10#$limit >= 1 && 10#$limit <= most_rows && 10#$offset == 0))
}

# paged_line MISSING LOADS: the `paged:` verdict. It holds where each of the LOADS loads sent a
# first-page read (`first_page_read`) that answered 200 (`load_reads`), and misses where MISSING of
# them sent none that did.
# shellcheck disable=SC2154 # most_rows is set by the check that sources this file
paged_line() {
  if (($1 == 0)); then
    printf 'paged: every load sent a first-page read with a limit of at most %d that answered 200\n' "$most_rows"
  else
    printf 'paged: %d of %d loads sent no first-page read with a limit of at most %d that answered 200\n' \
      "$1" "$2" "$most_rows"
  fi
}

# load_reads LOAD: the reads load LOAD of the browser run sent (`$work/load.json`'s `sent`, in the
# order it sent them), each with its access log line, found by its user agent
# `<agent_prefix>/LOAD/<index>` in `$work/reads` (`<agent> <status> <elapsed_ms>`). Sets load_sent
# (each read's path), load_lines (each read's `<status> <elapsed_ms>`), load_first (1 where a
# first-page read, `first_page_read`, answered 200; else 0) and load_refused (each read answered
# other than 200, as `read <index> <status> <path>`). A first-page read the server refused is no
# first page: the whole read draws the rows then, and the load does not show the page reads in
# pages. A read with no access log line cannot be measured (exit 2).
# shellcheck disable=SC2034,SC2154 # load_lines and load_refused are its answer; agent_prefix is the caller's
load_reads() {
  local n="$1" index line status
  mapfile -t load_sent < <(jq -r '.sent[]' "$work/load.json")
  load_lines=() load_refused=() load_first=0
  for ((index = 0; index < ${#load_sent[@]}; index++)); do
    line="$(awk -v a="$agent_prefix/$n/$index" '$1 == a { print $2 " " $3 }' "$work/reads")"
    [[ "$line" =~ ^[0-9]+\ [0-9]+$ ]] ||
      cannot_measure "load $n sent read $index (${load_sent[index]}), and the access log holds ${line:-no} line of $agent_prefix/$n/$index"
    load_lines+=("$line")
    status="${line%% *}"
    if [[ "$status" != 200 ]]; then
      load_refused+=("read $index $status ${load_sent[index]}")
    elif first_page_read "${load_sent[index]}"; then
      load_first=1
    fi
  done
}

# read_issue_page_rows MODULE [FORM]: the lab check's page-size import (priority-page-lab.sh), into
# page_rows. FORM=whole allows a checkout with no export, but refuses one that exports the count,
# whose app draws a first page beside the whole read. Every failed paged import uses the same
# failure report.
read_issue_page_rows() {
  local module="$1" form="${2:-paged}" valid=0
  require_commands bun
  page_rows="$(bun -e 'import(process.argv.at(-1)).then((m) => console.log(m.ISSUE_PAGE_ROWS))' \
    "$module" 2>"$work/issue-pages")" || page_rows=''
  [[ "$page_rows" =~ ^[1-9][0-9]*$ ]] && valid=1
  if [[ "$form" == whole ]]; then
    ((valid == 0)) ||
      cannot_measure "READS_WHOLE=1, but $module exports ISSUE_PAGE_ROWS = $page_rows: this checkout's web app draws a first page of the in-flight fault list beside its whole read"
    page_rows=''
  elif ((valid == 0)); then
    cannot_measure "$module exports no ISSUE_PAGE_ROWS count of rows (bun printed '${page_rows:0:200}'; $(head -c 600 "$work/issue-pages"))"
  fi
}

# listall_check PATH: whether the issues table actions' `listAll` sent exactly one request, PATH,
# in each run `listall_spans` timed it: the requests it recorded in `$work/listall-sent`
# (`<run> <path>`, a line each). A `listAll` that reads in pages sends every page it needs then.
# Prints the verdict line, naming the requests of the first run that sent others, and sets
# listall_same to 1 or 0.
listall_check() {
  local path="$1" sent run=1
  while :; do
    sent="$(awk -v run="$run" '$1 == run { print $2 }' "$work/listall-sent")"
    [[ -n "$sent" && "$sent" == "$path" ]] || break
    run=$((run + 1))
  done
  # shellcheck disable=SC2034 # $listall_same is this function's answer, read by its caller
  if [[ -z "$sent" ]] && ((run > 1)); then
    listall_same=1
    printf 'listAll: the table actions send only the whole read timed here\n'
  else
    listall_same=0
    printf 'listAll: the table actions send other reads than the whole read timed here (%s)\n' \
      "$(tr '\n' ' ' <<<"$sent" | head -c 600)"
  fi
}

# listall_spans API FORM RUNS ADVANCES: times the issues table actions' `listAll` where the app
# calls it, RUNS times, against the lab server at `base` with the bearer in `$work/auth`. API is
# the checkout's web/src/api. Its own client (`api` of client.ts) sends every read as the page
# sends it, through a fetch that passes each request on to the server, and a read's span runs from
# its first request's start to the end of its last answer's body, on this one process's clock. In
# each run the paged form first sends main's single read of the listing alone
# (`api.listIssues({ advances: [ADVANCES] })`, as main's listAll sends it), then the checkout's
# own listAll (`everyAdvancesIssue` of queries.ts) and its own first page of the listing
# (`advancesIssuePage`) together, as the page sends its first page beside its whole read. The
# whole form (READS_WHOLE=1, whose checkout holds no such listAll) sends main's single read alone,
# and nothing else. Writes the spans in ms, one a line, to $work/listall-span (the checkout's
# listAll, or the whole form's single read), $work/listall-single-span and
# $work/listall-first-span; the requests the paged form's listAll sent to $work/listall-sent as
# `<run> <path>`, which `listall_check` judges; and each answer other than 200 to
# $work/listall-failed as `<read> <status>`. Each request goes under the user agent
# `<agent_prefix>/listall/<run>`, `<agent_prefix>/listall-single/<run>` or
# `<agent_prefix>/listall/<run>/first`, so the access log tells the server's time for it. The
# client runs beside the stand-in `document` of no-document.ts. A checkout whose modules cannot be
# read, or a read that ends in no answer, cannot be measured (exit 2).
# shellcheck disable=SC2154 # base and agent_prefix are set by the check that sources this file
listall_spans() {
  local api="$1" form="$2" runs="$3" advances="$4" stand_in
  stand_in="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/no-document.ts"
  require_commands bun
  : >"$work/listall-span" && : >"$work/listall-single-span" && : >"$work/listall-first-span"
  : >"$work/listall-sent" && : >"$work/listall-failed"
  # shellcheck disable=SC2016 # the script is JavaScript, its ${...} JavaScript's own
  bun -e '
    const [api, form, runs, advances, base, auth, prefix, out, standIn] = process.argv.slice(-9);
    (async () => {
      const fs = await import("node:fs");
      const { AsyncLocalStorage } = await import("node:async_hooks");
      const { withNoDocument } = await import(standIn);
      const header = fs.readFileSync(auth, "utf8").trim();
      const colon = header.indexOf(": ");
      const reading = new AsyncLocalStorage();
      const send = globalThis.fetch;
      globalThis.fetch = async (input, init = {}) => {
        const read = reading.getStore();
        if (read === undefined) throw new Error("a request outside a timed read");
        const url = new URL(String(input), "http://lab.invalid");
        read.paths.push(url.pathname + url.search);
        const headers = new Headers(init.headers);
        headers.set(header.slice(0, colon), header.slice(colon + 2));
        headers.set("User-Agent", read.agent);
        read.start = Math.min(read.start, performance.now());
        const answer = await send(base + url.pathname + url.search, {
          method: init.method ?? "GET",
          headers,
          signal: init.signal,
        });
        const body = await answer.arrayBuffer();
        read.end = Math.max(read.end, performance.now());
        if (answer.status !== 200) read.failed.push(answer.status);
        const kept = new Headers(answer.headers);
        kept.delete("content-encoding");
        kept.delete("content-length");
        return new Response(body, { status: answer.status, statusText: answer.statusText, headers: kept });
      };
      const spans = { whole: [], single: [], first: [] };
      const failed = [];
      const sent = [];
      const timed = async (spansOf, kind, agent, body) => {
        const read = { agent, start: Number.POSITIVE_INFINITY, end: Number.NEGATIVE_INFINITY, failed: [], paths: [] };
        await reading.run(read, async () => {
          try {
            await body();
          } catch (error) {
            if (read.failed.length === 0) throw error;
          }
        });
        if (!(read.end >= read.start)) throw new Error(`${agent} sent no request`);
        spans[spansOf].push(Math.ceil(read.end - read.start));
        for (const status of read.failed) failed.push(`${kind} ${status}`);
        return read.paths;
      };
      await withNoDocument(async () => {
        const { api: client } = await import(`${api}/client.ts`);
        if (typeof client?.listIssues !== "function") throw new Error(`${api}/client.ts exports no api.listIssues`);
        const queries = form === "paged" ? await import(`${api}/queries.ts`) : undefined;
        for (const name of form === "paged" ? ["everyAdvancesIssue", "advancesIssuePage"] : [])
          if (typeof queries[name] !== "function") throw new Error(`${api}/queries.ts exports no ${name}`);
        const single = () => client.listIssues({ advances: [advances] });
        for (let run = 1; run <= Number(runs); run++) {
          if (form !== "paged") {
            await timed("whole", "listall", `${prefix}/listall/${run}`, single);
            continue;
          }
          await timed("single", "listall-single", `${prefix}/listall-single/${run}`, single);
          const [paths] = await Promise.all([
            timed("whole", "listall", `${prefix}/listall/${run}`, () => queries.everyAdvancesIssue({ advances })),
            timed("first", "listall", `${prefix}/listall/${run}/first`, () =>
              queries.advancesIssuePage({ advances }, false)
            ),
          ]);
          for (const path of paths) sent.push(`${run} ${path}`);
        }
      });
      const lines = (values) => values.map((value) => `${value}\n`).join("");
      fs.writeFileSync(`${out}/listall-span`, lines(spans.whole));
      fs.writeFileSync(`${out}/listall-single-span`, lines(spans.single));
      fs.writeFileSync(`${out}/listall-first-span`, lines(spans.first));
      fs.writeFileSync(`${out}/listall-sent`, lines(sent));
      fs.writeFileSync(`${out}/listall-failed`, lines(failed));
    })().catch((error) => {
      console.error(String(error));
      process.exit(1);
    });
  ' "$api" "$form" "$runs" "$advances" "$base" "$work/auth" "$agent_prefix" "$work" "$stand_in" \
    2>"$work/listall-timer" ||
    cannot_measure "the table actions' listAll could not be timed ($(head -c 600 "$work/listall-timer"))"
}

# listall_line SPAN SINGLE FIRST SERVER SINGLE_SERVER NODE: the listAll timing, printed as
# information and never a verdict: `listall_check` is the verdict on listAll. SPAN is the p90 of
# the timed listAll and SERVER the p90 of the server's time for its reads, in whole ms; NODE names
# the node the run is on. In the paged form SINGLE and SINGLE_SERVER are main's single read's in
# the same run, the line gives SPAN's ratio to SINGLE, and FIRST is the first page's p90. With
# SINGLE empty (the whole form, READS_WHOLE=1, which times main's single read alone) the line gives
# SPAN and SERVER alone.
listall_line() {
  local span="$1" single="$2" first="$3" server="$4" single_server="$5" node="$6" runs
  runs="$(wc -l <"$work/listall-span")"
  if [[ -n "$single" ]]; then
    printf "listAll timing (information): p90 %d ms over %d runs, %s times main's single read p90 of %d ms; server p90 %d ms against %d ms; first page p90 %d ms; node %s\n" \
      "$span" "$runs" "$(awk -v a="$span" -v b="$single" 'BEGIN { printf "%.2f", a / b }')" \
      "$single" "$server" "$single_server" "$first" "$node"
  else
    printf "listAll timing (information): p90 %d ms over %d runs of main's single read alone; server p90 %d ms; node %s\n" \
      "$span" "$runs" "$server" "$node"
  fi
}

# held_whole_read_line FILE WHOLE HIGHEST ASSIGNED FAILED: validate what the lab browser saw of the
# table while it held each load's whole read, print its verdict, and update failed. Kept here so
# the real driver step can be exercised in a bounded subprocess without starting its database or
# server.
held_whole_read_line() {
  local file="$1" whole_form="$2" highest="$3" assigned="$4" held_ok whole_ok
  failed="$5"
  jq -e '.waiting.sorted.held and .waiting.filtered.held' "$file" >/dev/null ||
    cannot_measure "the browser run recorded no load while the whole read was held"
  printf 'held requests: the key sort %s; the assignee filter %s\n' \
    "$(jq -r '.waiting.sorted.heldRequests // 0' "$file")" \
    "$(jq -r '.waiting.filtered.heldRequests // 0' "$file")"
  if ((!whole_form)) && ! jq -e '.waiting | [.sorted, .filtered]
    | all((.heldRequests | type) == "number" and .heldRequests > 0)' "$file" >/dev/null; then
    if ((failed)); then
      printf 'while the whole read is held: not measured; held no whole read and an earlier check failed\n'
      return 0
    fi
    cannot_measure "cannot measure: a paged load held no whole read"
  fi
  # shellcheck disable=SC2016 # jq variables, not shell variables
  held_ok="$(jq -r --arg waits 'Filters and sorts apply once every issue is in.' '.waiting
    | [.sorted, .filtered] | all((.held == [] and .says == $waits) or .held == .after)' "$file")"
  # shellcheck disable=SC2016
  whole_ok="$(jq -r --arg highest "$highest" --arg assigned "$assigned" '.waiting
    | .sorted.after[0] == $highest and .filtered.after == [$assigned]' "$file")"
  if [[ "$held_ok" != true ]]; then
    printf 'while the whole read is held: a filter or a sort shows a partial result (%s)\n' \
      "$(jq -r '.waiting | "the key sort drew \(.sorted.held | length) rows, first \(.sorted.held[0] // "none"), saying \(.sorted.says // "nothing"); the assignee filter with it drew \(.filtered.held | length), saying \(.filtered.says // "nothing")"' "$file")"
    failed=1
  elif [[ "$whole_ok" != true ]]; then
    printf 'while the whole read is held: a filter or a sort does not show the whole result once the whole read is in (%s)\n' \
      "$(jq -r --arg highest "$highest" '.waiting | "the key sort first \(.sorted.after[0] // "no row"), not \($highest); the assignee filter \(.filtered.after | if . == [] then "no row" else join(", ") end)"' "$file")"
    failed=1
  else
    printf 'while the whole read is held: the filter and the sort show no partial result, then the whole result\n'
  fi
}
