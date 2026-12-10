# shellcheck shell=bash
# The shell drivers' one Dispatch request function, dispatch_request, and the three production
# looks' common steps: input checks, the bearer and scratch directory, the fleet and log reads, and
# the probe of its own reads that each look sends.
# Sourced, never run. A missing input or command stops a look with exit 2.
# `require_env` and `read_bearer` call the caller's own `usage` when they refuse a missing input.
# A file that sources this only for `dispatch_request`, like `outside-agent-lib.sh`, defines no
# `usage` and calls neither function.

# dispatch_request OUT URL [options]: write the answer's body to OUT, pass through the write-out
# bytes on stdout, and return curl's status. The default format is %{http_code}; on failure with
# that format, print 000 if curl printed nothing, as where it never ran because the --stderr file
# or the write-out's scratch file could not be opened; then the status is that failure's, never 0.
# Choose exactly one credential: --bearer-file FILE, --cookie-file FILE with --origin URL, or
# --no-credential. A header file holds the whole Authorization or Cookie header and is passed
# by reference, never by value.
# Other options: --method METHOD, --json-file FILE, --max-time SECONDS, --write-out FORMAT,
# --compressed, --user-agent AGENT, --no-proxy, --stderr FILE, and --header 'Name: value', one
# header more, which curl gets as one -H argument. A --header value with no colon, or whose name
# is Authorization or Cookie in any case, is refused with 2 before curl runs: a credential goes
# only through its header file.
dispatch_request() {
  if [ "$#" -lt 2 ]; then
    printf 'dispatch_request: OUT and URL are required\n' >&2
    return 2
  fi
  local out="$1" url="$2" credential='' origin='' origin_given='' write_out='%{http_code}' stderr=''
  local header_name
  local -a args=(-q -sS -g -o "$out")
  shift 2
  while [ "$#" -gt 0 ]; do
    case $1 in
      --bearer-file | --cookie-file | --no-credential)
        if [ -n "$credential" ]; then
          printf 'dispatch_request: choose exactly one credential option (got %s and %s)\n' "$credential" "$1" >&2
          return 2
        fi
        credential=$1
        ;;
    esac
    case $1 in
      --no-credential) shift; continue ;;
      --compressed) args+=(--compressed); shift; continue ;;
      --no-proxy) args+=(--noproxy '*'); shift; continue ;;
      --bearer-file | --cookie-file | --origin | --method | --json-file | --max-time | --write-out | --user-agent | --stderr | --header)
        if [ "$#" -lt 2 ]; then
          printf 'dispatch_request: %s requires a value\n' "$1" >&2
          return 2
        fi
        ;;
      *) printf 'dispatch_request: unknown option %s\n' "$1" >&2; return 2 ;;
    esac
    case $1 in
      --bearer-file | --cookie-file) args+=(-H "@$2") ;;
      --origin) origin=$2; origin_given=1 ;;
      --method) args+=(-X "$2") ;;
      --json-file) args+=(-H 'Content-Type: application/json' --data-binary "@$2") ;;
      --max-time) args+=(--max-time "$2") ;;
      --write-out) write_out=$2 ;;
      --user-agent) args+=(-A "$2") ;;
      --stderr) stderr=$2 ;;
      --header)
        case $2 in
          *:*) ;;
          *)
            printf 'dispatch_request: --header takes Name: value, and its value holds no colon\n' >&2
            return 2
            ;;
        esac
        header_name=${2%%:*}
        header_name=${header_name#"${header_name%%[![:space:]]*}"}
        header_name=${header_name%"${header_name##*[![:space:]]}"}
        case ${header_name,,} in
          authorization | cookie)
            printf 'dispatch_request: --header takes no %s header: a credential goes only through its header file\n' "$header_name" >&2
            return 2
            ;;
        esac
        args+=(-H "$2")
        ;;
    esac
    shift 2
  done
  case $credential in
    '')
      printf 'dispatch_request: choose a credential: --bearer-file, --cookie-file or --no-credential\n' >&2
      return 2
      ;;
    --cookie-file)
      if [ -z "$origin" ]; then
        printf 'dispatch_request: --cookie-file requires --origin\n' >&2
        return 2
      fi
      args+=(-H "Origin: $origin")
      ;;
    *)
      if [ -n "$origin_given" ]; then
        printf 'dispatch_request: --origin goes with --cookie-file\n' >&2
        return 2
      fi
      ;;
  esac
  {
    local written='' status=0
    if [ -n "$stderr" ]; then
      exec 3>"$stderr" || {
        status=$?
        [ "$write_out" != '%{http_code}' ] || printf '%s' 000 || :
        return "$status"
      }
    fi

    if [ "$write_out" = '%{http_code}' ]; then
      # Capture bytes without stripping trailing newlines or calling curl in a subshell.
      written=$(mktemp "${TMPDIR:-/tmp}/dispatch-request.XXXXXX") || {
        status=$?
        printf '%s' 000 || :
        return "$status"
      }
      if ! exec 4>"$written"; then
        rm -f -- "$written" || :
        printf '%s' 000 || :
        return 1
      fi
    fi
    curl "${args[@]}" -w "$write_out" -- "$url" >&4 2>&3 4>&- 3>&- </dev/null || status=$?
    if [ -n "$written" ]; then
      if [ -s "$written" ]; then
        cat -- "$written" || :
      elif [ "$status" -ne 0 ]; then
        printf '%s' 000 || :
      fi
      rm -f -- "$written" || :
    fi
    return "$status"
  } 3>&2 4>&1
}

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

# q VALUE: VALUE as one path or query component of a URL.
# shellcheck disable=SC2016 # the jq filter names a jq variable, not a shell one
q() { jq -rn --arg v "$1" '$v|@uri'; }

# The looks at production, priorities-production.sh, priority-list-production.sh and
# priority-page-production.sh, share what follows: each reads Dispatch's access log in
# production's container logs, and only once production's fleet serves a commit that carries
# MERGE_SHA. A look that cannot measure prints why on stderr and exits 2, as a refusal above does;
# a look that waits prints its line on stdout and exits 3. `fetch` reads the caller's `max_time_s`
# and `work`, `fleet_commit` its `base` and `work`, `carries` its `merge` (MERGE_SHA, checked) and
# `work`, `container_log`, through which `access_log` reads, its `work` and LOGGING_PROJECT,
# `announcement`, through which `fleet_since` reads, its `fleet` and `work`, and `fleet_waits` its
# `fleet`, `since_s` and `since` as the caller leaves them. Each look sends a probe of its own
# reads, whose steps come last and name what they read of the look.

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

# p90_rank N: the rank of the p90 among N values in ascending order, ceil(0.9 N).
p90_rank() { printf '%s' $(((9 * $1 + 9) / 10)); }

# p90 FILE: the p90 of the numbers FILE holds, one a line: the value at rank `p90_rank` of them in
# ascending order.
p90() {
  local -a sorted=()
  local line rank
  while IFS= read -r line; do
    sorted+=("$line")
  done < <(sort -n "$1")
  rank="$(p90_rank "${#sorted[@]}")"
  printf '%s' "${sorted[rank - 1]}"
}

# now: the host's clock, in seconds since the epoch. A clock that answers no count of seconds ends
# the look, which cannot measure.
now() {
  local seconds
  seconds="$(date -u +%s)"
  [[ "$seconds" =~ ^[0-9]+$ ]] || cannot_measure "date -u +%s answered $seconds, not a count of seconds"
  printf '%s' "$seconds"
}

# fetch OUT URL [REQUEST-OPTIONS...]: one GET of URL through dispatch_request, with its
# REQUEST-OPTIONS (the credential among them), its body in OUT and curl's stderr in $work/curl.
# Sets `code`, 000 where no answer came, and `elapsed_us`, curl's time_total in microseconds, the
# whole --max-time where curl wrote none.
# shellcheck disable=SC2034 # $elapsed_us is this function's answer, read by its caller
# shellcheck disable=SC2154 # max_time_s is set by the look that sources this file
fetch() {
  local out="$1" url="$2" total=''
  shift 2
  dispatch_request "$out" "$url" --compressed --max-time "$max_time_s" \
    --write-out '%{http_code} %{time_total}\n' --stderr "$work/curl" "$@" >"$work/written" || true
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

# The probe of each look: reads the look sends itself, one at a time, each with the User-Agent
# `<agent_prefix>/<probe id>/<form>`, whose access log lines it then reads back. The page's probe,
# priority-page-production.sh's reads of the page's first-rows request, sends one request with the
# User-Agent `<agent_prefix>/<probe id>` and reads its lines back through steps of its own. The
# probe id is the fleet's commit, a slash and 16 random hex digits: it holds no space, quote or
# `=`, so the access log writes it bare in `user_agent`. A later look takes the probe's PROBE_ID,
# PROBE_AT and PROBE_STOPPED, sends nothing, and reads that probe's lines back.
#
# The steps below read what the look sets: `forms`, the forms in the order the probe sends them,
# and `title`, each form's name as a line prints it; `probe_path`, the path and query of each
# form's read; `agent_prefix`; `probe_route`, the route of the probe's lines; `base`, `fleet` and
# `work`; and the bearer's header in $work/auth. The looks of the issue list also set `merge`, and
# `wanted`, yes where the look measures a fleet that carries MERGE_SHA and no where
# BEFORE_DEPLOY=1 measures one that does not, and `before_deploy`, which `probe_replays` and
# `fleet_serves_merge` read. `send_probe` refuses a first answer of a form that is not 200, which
# ends the look as one that cannot measure, and checks the rest of that answer through the look's
# own `probe_first_answer FORM`, which nothing here defines. `probe_log_wait` calls the read and
# the test of completeness it is given, as `hold_roles` calls the look's `send`.

# probe_numbers: sets the probe's numbers, which each look takes from here. Each look calls it
# before `probe_inputs`, its first step of the probe, so no other script that sources this file
# holds these names. The probe sends `reads_per_form` reads of each form, and a form passes where
# the p90 of its lines by the server's clock is at most `bound_ms`. The p90 of n values is the one
# at rank `p90_rank n` in ascending order (p90), so any n - `p90_rank n` + 1 of them over a bound,
# `stop_after` for `reads_per_form`, put the p90 over that bound whatever the others are: the probe
# stops once `stop_after` reads of one form took more than `slow_read_us` by curl's own clock
# (`time_total`), and `stop_after` of that form's lines over `bound_ms` fail it. The probe's lines
# count from PROBE_AT for `log_window_s`, and a look reads them again every `log_pause_s` for at
# most `log_pauses` pauses.
probe_numbers() {
  local rank
  readonly reads_per_form=200 bound_ms=200 slow_read_us=1000000
  rank="$(p90_rank "$reads_per_form")"
  readonly stop_after=$((reads_per_form - rank + 1))
  readonly log_window_s=7200 log_pause_s=30 log_pauses=20
}

# probe_inputs: an earlier look's probe, PROBE_ID, PROBE_AT and PROBE_STOPPED as the line that ends
# a look prints them, all three or none. Sets `replay` to 1 where they are given, and then
# `probe_id`, `probe_commit` (the commit inside the probe id), `probe_at`, `probe_at_s` (PROBE_AT
# in seconds since the epoch) and `stopped`; and to 0 where none is. A value no look prints ends
# the look, which cannot measure.
# shellcheck disable=SC2034 # what this function sets is its answer, read by its caller
# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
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
# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
probe_replays() {
  local relation
  carries "$probe_commit"
  if [[ "$carried" != "$wanted" ]]; then
    if [[ "$carried" == yes ]]; then relation='carries'; else relation='does not carry'; fi
    cannot_measure "probe $probe_id read $probe_commit, which $relation $merge (GitHub's compare: $compared)${BEFORE_DEPLOY:+ under BEFORE_DEPLOY=1}: it read another build"
  fi
  printf 'PROBE_ID given: this look sends nothing and reads back the lines of probe %s\n' "$probe_id"
}

# fleet_serves_merge WAIT: the steps before a probe is sent. /healthz's `fleet_commit` must carry
# MERGE_SHA by GitHub's compare (`wanted` yes), or with BEFORE_DEPLOY=1 must not (`wanted` no), and
# the look waits otherwise (exit 3); then that commit must have served for WAIT seconds since
# FLEET_SINCE (`fleet_since`, `fleet_waits`), which BEFORE_DEPLOY=1 skips. Sets `fleet`.
# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
fleet_serves_merge() {
  local now_s
  fetch "$work/healthz" "$base/healthz" --no-credential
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
  fetch "$work/priorities" "$base/api/v1/priorities" --bearer-file "$work/auth"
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
# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
probe_starts() {
  local now_s
  probe_id="$fleet/$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
  [[ "$probe_id" =~ ^[0-9a-f]{40}/[0-9a-f]{16}$ ]] || cannot_measure "no probe id could be made: $probe_id"
  now_s="$(now)"
  probe_at_s=$((now_s - 60))
  probe_at="$(stamp "$probe_at_s")"
}

# send_probe: the probe, sent now. Sets `probe_id`, `probe_at` and `probe_at_s` (`probe_starts`);
# and `stopped`, `none` or the form it stopped at and the reads sent of it, as `<form>:<reads>`. It
# then prints, for each form, the p90 of curl's clock over the reads it sent, and the line
# `PROBE_ID=<id> PROBE_AT=<time> PROBE_STOPPED=<value>`.
# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
send_probe() {
  local form i slow
  local -A client_reads=()
  probe_starts
  stopped=none
  for form in "${forms[@]}"; do
    [[ "$stopped" == none ]] || break
    slow=0
    : >"$work/client-$form"
    for ((i = 1; i <= reads_per_form; i++)); do
      fetch "$work/body" "$base${probe_path[$form]}" --bearer-file "$work/auth" \
        --user-agent "$agent_prefix/$probe_id/$form"
      client_reads[$form]=$i
      if ((i == 1)); then
        [[ "$code" == 200 ]] ||
          cannot_measure "${title[$form]}: the first answer of GET ${probe_path[$form]} is HTTP $code, not 200: $(head -c 300 "$work/body" 2>/dev/null)"
        probe_first_answer "$form"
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
}

# probe_sent: what the probe sent of each form, into `sent`: all its reads of each form before the
# one it stopped at, the reads sent of that one, and none after it. Sets `stopped_form`, the form it
# stopped at, empty where it stopped at none.
# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
probe_sent() {
  local form after_stop=0
  declare -gA sent=()
  stopped_form=''
  [[ "$stopped" == none ]] || stopped_form="${stopped%%:*}"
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
}

# read_probe_log TERM...: the probe's lines the log holds now, from `access_log` with each TERM:
# those of GET of `probe_route` whose User-Agent names the probe and one of its forms. For each
# form it sets `held` (its lines), `over` (those over `bound_ms`), `failed_status` (those whose
# status is not 200), `statuses` (those statuses) and `values` (each line's elapsed_ms, one a
# line).
# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
read_probe_log() {
  local line form status elapsed names agent_field
  printf -v names '%s|' "${forms[@]}"
  agent_field=" user_agent=$agent_prefix/$probe_id/(${names%|}) "
  access_log "$@"
  declare -gA held=() over=() failed_status=() statuses=() values=()
  for form in "${forms[@]}"; do
    held[$form]=0 over[$form]=0 failed_status[$form]=0 statuses[$form]='' values[$form]=''
  done
  while IFS= read -r line || [[ -n "$line" ]]; do
    line=" $line "
    [[ "$line" == *' msg="dispatch: request" '* && "$line" == *' method=GET '* &&
      "$line" == *" route=$probe_route "* && "$line" =~ $agent_field ]] || continue
    form="${BASH_REMATCH[1]}"
    request_fields "$line" "a line of probe $probe_id"
    values[$form]+="$elapsed"$'\n'
    held[$form]=$((held[$form] + 1))
    ((elapsed <= bound_ms)) || over[$form]=$((over[$form] + 1))
    if ((status != 200)); then
      failed_status[$form]=$((failed_status[$form] + 1))
      statuses[$form]="${statuses[$form]:+${statuses[$form]} }$status"
    fi
  done <"$work/log"
}

# probe_complete: whether the log holds as many lines of each form as the probe sent.
probe_complete() {
  local form
  for form in "${forms[@]}"; do
    ((held[$form] >= sent[$form])) || return 1
  done
}

# probe_log_wait COMPLETE READ [ARG...]: the probe's lines the log holds (READ, run with each ARG),
# read again every `log_pause_s` seconds, at most `log_pauses` times, until the log holds every
# line the probe sent (COMPLETE): `probe_complete` and `read_probe_log` for a probe of forms
# (probe_lines), the page's own `complete` and `read_log` for the page's probe.
# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
probe_log_wait() {
  local complete_check="$1" pauses=0
  shift
  "$@"
  until "$complete_check" || ((pauses >= log_pauses)); do
    sleep "$log_pause_s"
    pauses=$((pauses + 1))
    "$@"
  done
}

# probe_lines: the probe's lines in the container logs, from PROBE_AT to `log_window_s` after it
# (read_probe_log), read again every `log_pause_s` for at most `log_pauses` pauses until the log
# holds every line the probe sent (probe_complete), through `probe_log_wait`. Each form's
# elapsed_ms go to $work/elapsed-<form>. A log that then holds no line of the probe ends the look,
# which cannot measure: the probe's User-Agent header did not reach it.
# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
probe_lines() {
  local form total=0 counts='' log_until
  local -a terms
  printf -v log_until 'timestamp<="%s"' "$(stamp $((probe_at_s + log_window_s)))"
  terms=("textPayload:\"user_agent=$agent_prefix/$probe_id/\"" "timestamp>=\"$probe_at\"" "$log_until")
  probe_log_wait probe_complete read_probe_log "${terms[@]}"
  for form in "${forms[@]}"; do
    printf '%s' "${values[$form]}" >"$work/elapsed-$form"
    total=$((total + held[$form]))
    counts+="${held[$form]} of ${title[$form]}, "
  done
  ((total > 0)) ||
    cannot_measure "no line of probe $probe_id reached the log in $((log_pause_s * log_pauses / 60)) minutes: its User-Agent header did not reach it"
  printf 'the log holds lines of probe %s: %s\n' "$probe_id" "${counts%, }"
}

# probe_verdicts: each form's p90 by the server's clock over the probe's lines, whatever their
# status, the value at rank ceil(0.9 n). A form over `bound_ms`, or one with a line whose status
# is not 200, sets `failed` to 1, which nothing here sets back to 0. It sets `missing` to 1 where
# the log lacks lines the probe sent, and `restart` where a new probe is owed.
# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
probe_verdicts() {
  local form name value
  missing=0 restart=0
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
      # `stop_after` lines over `bound_ms` put the p90 of `reads_per_form` reads over it; fewer say
      # the network was slow and the server was not, and a new probe is owed.
      if ((over[$form] >= stop_after)); then
        probe_over "$form" "$(p90 "$work/elapsed-$form")"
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
        probe_over "$form" "$value"
      else
        printf '%s: p90 %d ms over %d reads, at most %d ms\n' \
          "$name" "$value" "${held[$form]}" "$bound_ms"
      fi
    elif ((over[$form] >= stop_after)); then
      # The lines still missing cannot bring the p90 of `reads_per_form` reads back to `bound_ms`.
      probe_over "$form" "$(p90 "$work/elapsed-$form")"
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
}

# probe_over FORM VALUE: the p90 of FORM's lines, VALUE, is over `bound_ms`, which fails the look.
# shellcheck disable=SC2034 # $failed is the look's verdict, read by its caller
# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
probe_over() {
  printf '%s: p90 %d ms over %d reads, over %d ms\n' "${title[$1]}" "$2" "${held[$1]}" "$bound_ms"
  failed=1
}

# probe_waits [SPAN]: when the next look comes where the probe's lines decided nothing yet
# (`missing` or `restart`, as probe_verdicts or the page's look sets them). Sets `again_s`, the
# earliest time of that look in seconds since the epoch, 0 where the lines decided; and
# `again_with`, what that look takes: the probe's three values, 10 minutes on, to read its lines
# again while less than `log_window_s` has passed since PROBE_AT; else `no PROBE_ID`, an hour on,
# to send a new probe, where a new one is owed or the lines the log lacks are lost, which it
# prints, naming `log_window_s` as SPAN, or as its count of minutes where no SPAN is given.
# shellcheck disable=SC2034 # $again_s and $again_with are this function's answer, read by its caller
# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
probe_waits() {
  local now_s span="${1:-$((log_window_s / 60)) minutes}"
  again_s=0 again_with=''
  ((missing || restart)) || return 0
  now_s="$(now)"
  if ((missing && now_s < probe_at_s + log_window_s)); then
    again_s=$((now_s + 600))
    again_with="PROBE_ID=$probe_id PROBE_AT=$probe_at PROBE_STOPPED=$stopped"
    return 0
  fi
  ((missing == 0)) ||
    printf 'the lines of probe %s the log lacks are lost: %s have passed since PROBE_AT\n' \
      "$probe_id" "$span"
  again_s=$((now_s + 3600)) again_with='no PROBE_ID'
}
