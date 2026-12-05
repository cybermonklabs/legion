# shellcheck shell=bash
# The shell drivers' one Dispatch request function, dispatch_request, and the two production
# looks' common steps: input checks, the bearer and scratch directory, and the fleet and log reads.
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
# --compressed, --user-agent AGENT, --no-proxy, --stderr FILE.
dispatch_request() {
  if [ "$#" -lt 2 ]; then
    printf 'dispatch_request: OUT and URL are required\n' >&2
    return 2
  fi
  local out="$1" url="$2" credential='' origin='' origin_given='' write_out='%{http_code}' stderr=''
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
      --bearer-file | --cookie-file | --origin | --method | --json-file | --max-time | --write-out | --user-agent | --stderr)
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

# The two looks at production, priorities-production.sh and priority-list-production.sh, share
# what follows: each reads Dispatch's access log in production's container logs, and only once
# production's fleet serves a commit that carries MERGE_SHA. A look that cannot measure prints why
# on stderr and exits 2, as a refusal above does; a look that waits prints its line on stdout and
# exits 3. `fleet_commit` reads the caller's `base` and `work`, `carries` its `merge` (MERGE_SHA,
# checked) and `work`, `container_log`, through which `access_log` reads, its `work` and
# LOGGING_PROJECT, `announcement`, through which `fleet_since` reads, its `fleet` and `work`, and
# `fleet_waits` its `fleet`, `since_s` and `since` as the caller leaves them.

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
  local -a sorted=()
  local line
  while IFS= read -r line; do
    sorted+=("$line")
  done < <(sort -n "$1")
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
