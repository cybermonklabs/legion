# shellcheck shell=bash
: "${work:=}" "${status:=}" "${base:=}" "${database_url:=}"
: "${driver:=}" "${session:=}" "${stamp:=}" "${login:=}" "${key:=}" "${cli_entry:=}"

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

require_commands() {
  local command
  for command in "$@"; do
    command -v "$command" >/dev/null || {
      printf 'required command %s is unavailable\n' "$command" >&2
      exit 2
    }
  done
}

require_server_bin() {
  # shellcheck disable=SC2031 # the TMPDIR `cli` exports is its own; this one is the caller's
  server_bin="${DISPATCH_E2E_SERVER_BIN:-${TMPDIR:-/tmp}/bin/envoy-dispatch}"
  [[ "$server_bin" == /* ]] || server_bin="$PWD/$server_bin"
  readonly server_bin
  [[ -x "$server_bin" ]] || {
    printf 'DISPATCH_E2E_SERVER_BIN names %s, which is not an executable file\n' "$server_bin" >&2
    usage
    exit 2
  }
}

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

work_dir() {
  umask 077
  work="$(mktemp -d)"
  readonly work
}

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

body() { head -c 600 "$work/body"; }

want_status() {
  [[ "$status" == "$1" ]] || fail "$2" "$3" "HTTP $status, want $1: $(body)"
}

expect() {
  local section="$1" what="$2" want="$3" got
  shift 3
  got="$(jq -cS "$@" "$work/body" 2>&1)" || fail "$section" "$what" "jq: $got; body: $(body)"
  [[ "$got" == "$want" ]] || fail "$section" "$what" "got $got, want $want"
  pass "$section" "$what"
}

# shellcheck disable=SC2016 # the jq filter names a jq variable, not a shell one
q() { jq -rn --arg v "$1" '$v|@uri'; }

# shellcheck disable=SC2034 # $answer is this function's answer, read by its caller
query() {
  local section="$1" what="$2" sql="$3"
  answer="$(env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -Atqc "$sql" 2>"$work/psql")" ||
    fail "$section" "$what" "psql: $(<"$work/psql")"
}

psql_run() {
  local section="$1" what="$2"
  shift 2
  env -u PGHOSTADDR psql "$database_url" -X -q -At -v ON_ERROR_STOP=1 "$@" >"$work/psql.out" 2>&1 ||
    fail "$section" "$what" "psql: $(<"$work/psql.out")"
}

# shellcheck disable=SC2034 # $answer is this function's answer, read by its caller
with_vars() {
  local section="$1" what="$2" sql="$3" pair
  shift 3
  local -a vars=()
  for pair in "$@"; do
    vars+=(-v "$pair")
  done
  answer="$(env -u PGHOSTADDR psql "$database_url" -X -q -At -v ON_ERROR_STOP=1 "${vars[@]}" <<<"$sql" 2>"$work/psql")" ||
    fail "$section" "$what" "psql: $(<"$work/psql")"
}

want_value() {
  query "$1" "$2" "$4"
  [[ "$answer" == "$3" ]] || fail "$1" "$2" "read '$answer', want '$3' (from: $4)"
  pass "$1" "$2"
}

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

run() {
  local section="$1" what="$2"
  shift 2
  cli "$@" >"$work/out" 2>&1 || fail "$section" "$what" "dispatch $1 exited $?: $(<"$work/out")"
}


seeded_kinds='["best-practice","boring-solution","botec","conway","first-principles","inversion","pre-mortem","reversibility","second-order","trade-off"]'

declare -A minted=()

# shellcheck disable=SC2034 # $content_type is this function's answer, read by its caller
request() {
  local -a auth data=() run=()
  local host answer
  case "$1" in
    cookie:*)
      host="${base#*://}"
      auth=(-b "$work/jar.${1#cookie:}" -H "Origin: ${base%%://*}://${host%%/*}")
      ;;
    token:*) auth=(-H "@$work/auth.${1#token:}") ;;
    *) auth=(-H "@$work/auth") ;;
  esac
  [[ $# -lt 4 ]] || data=(-H 'Content-Type: application/json' --data-binary "$4")
  [[ $# -lt 5 ]] || run=(-H "Dispatch-Going-Run: $5")
  if answer="$(curl -sS --max-time "${max_time:-60}" -X "$2" -o "$work/body" -w '%{http_code} %{content_type}' \
    "${auth[@]}" "${data[@]}" "${run[@]}" "$base$3" 2>"$work/curl")"; then
    status="${answer%% *}" content_type="${answer#* }"
  else
    status="curl failed: $(<"$work/curl")" content_type=""
  fi
}

send() { request agent "$@"; }
person_send() { request "cookie:$login" "$@"; }

actor() { jq -cn --arg s "$session" '{kind: "session", id: $s}'; }

close_issue() {
  send PATCH "/api/v1/issues/$1" "$(jq -cn --argjson a "$(actor)" '{status: "done", actor: $a}')"
  [[ "$status" == 200 ]] ||
    printf '%s: could not close %s: HTTP %s: %s\n' "$driver" "$1" "$status" "$(body)" >&2
}

sign_in() {
  status="$(curl -sS --max-time 60 -o "$work/body" -w '%{http_code}' -c "$work/jar.$2" \
    "$base/auth/_dev/signin?login=$(q "$2")" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
  want_status 302 "$1" "dev sign-in as $2"
  grep -q $'\tdsession\t' "$work/jar.$2" || fail "$1" "dev sign-in as $2" "the answer set no session cookie"
  pass "$1" "signed in as $2${3-}"
}

mint_token() {
  local plaintext scopes
  request "cookie:$1" POST /api/v1/me/agent-tokens "$(jq -cn --arg n "${driver%.sh} $1 $stamp" '{name: $n}')"
  want_status 201 setup "mint a personal token for $1"
  plaintext="$(jq -er '.token | select(type == "string" and . != "")' "$work/body")" ||
    fail setup "mint a personal token for $1" "the answer holds no token"
  minted[$1]="$(jq -er '.id' "$work/body")" || fail setup "mint a personal token for $1" "the answer holds no id"
  scopes="$(jq -c '.scopes' "$work/body")"
  printf 'Authorization: Bearer %s\n' "$plaintext" >"$work/auth.$1"
  : >"$work/body"
  pass setup "minted a personal token for $1 with no scopes asked for; it holds $scopes"
}

revoke_tokens() {
  local person
  for person in "${!minted[@]}"; do
    request "cookie:$person" DELETE "/api/v1/me/agent-tokens/$(q "${minted[$person]}")"
    [[ "$status" == 2?? ]] ||
      printf '%s: could not revoke the token %s minted: HTTP %s: %s\n' "$driver" "$person" "$status" "$(body)" >&2
  done
}

invoke() {
  request "$3" POST "/api/v1/issues/$key/lenses" "$4"
  want_status 201 "$1" "$2"
  cp "$work/body" "$work/invoked"
  lens="$(jq -er '.address' "$work/invoked")" || fail "$1" "$2" "no address: $(body)"
  lens_id="$(jq -er '.id' "$work/invoked")" || fail "$1" "$2" "no id: $(body)"
  [[ "$lens" == "dispatch://lens/$lens_id" ]] ||
    fail "$1" "$2" "the lens answers the address $lens, want dispatch://lens/$lens_id"
  pass "$1" "$2 ($lens)"
}

seeded_catalogue() {
  local held
  send GET /api/v1/schema/blocks
  want_status 200 "$driver" "read the catalogue"
  cp "$work/body" "$work/catalogue.json"
  held="$(jq -cS --argjson want "$seeded_kinds" '[.lens_kinds[].id] as $ids | [$want[] | select(. as $id | $ids | index($id))]' \
    "$work/catalogue.json")" || fail "$driver" "read the catalogue" "unreadable: $(body)"
  [[ "$held" == "$seeded_kinds" ]] ||
    fail "$driver" "the catalogue holds its ten kinds" "it holds $held of $seeded_kinds"
  pass "$driver" "the catalogue holds its ten kinds"
}

# shellcheck disable=SC2034 # $checked_assignee is this function's answer, read by its caller
checked_issue() {
  send POST /api/v1/issues "$(jq -cn --arg p "$2" --arg t "$3" --argjson a "$(actor)" \
    '{project: $p, title: $t, spec: "An issue whose verification document holds one check.", force: true, actor: $a}')"
  want_status 201 "$1" "create the issue \"$3\" in $2"
  checked_key="$(jq -er '.key' "$work/body")" || fail "$1" "create the issue \"$3\" in $2" "no key: $(body)"
  keys+=("$checked_key")
  checked_assignee="$(jq -r '.assignee // empty' "$work/body")"
  send POST "/api/v1/issues/$checked_key/artifacts" "$(jq -cn --arg k "$checked_key" --argjson a "$(actor)" \
    '{name: "verification.md", content: "How \($k) is proved.\n\n:::check{#c1}\nThe one check of \($k).\n:::\n", actor: $a}')"
  want_status 201 "$1" "write the verification document of $checked_key"
  checked_check="dispatch://$checked_key/artifact/verification-md#b-c1"
  send GET "/api/v1/issues/$checked_key/artifacts/verification-md/blocks"
  want_status 200 "$1" "read the blocks of the verification document of $checked_key"
  expect "$1" "created $checked_key in $2, whose verification document holds the check $checked_check" '["check"]' \
    '[.[] | select(.id == "c1") | .type]'
}

another_project() {
  other_project="X$(printf '%09d' "$((($(date +%s) % 100000) * 10000 + $$ % 10000))" | tr 0-9 A-J)"
  send POST /api/v1/projects "$(jq -cn --arg k "$other_project" --arg d "$2" --arg n "${driver%.sh} $stamp" \
    --argjson a "$(actor)" '{key: $k, name: "Another project of \($n)", default_assignee: $d, actor: $a}')"
  want_status 201 "$1" "create the project $other_project, whose default assignee is $2"
  pass "$1" "created the project $other_project, whose default assignee is $2"
}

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


cannot_measure() {
  printf '%s\n' "$1" >&2
  exit 2
}

# shellcheck disable=SC2016 # the jq filter names a jq variable, not a shell one
stamp() { jq -rn --argjson s "$1" '$s | todateiso8601'; }

# shellcheck disable=SC2016 # the jq filter names a jq variable, not a shell one
# shellcheck disable=SC2034 # $epoch_s is this function's answer, read by its caller
epoch() {
  local pattern='^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$'
  [[ "${!1}" =~ $pattern ]] ||
    cannot_measure "$1 is ${!1}, not a time as this script prints one (YYYY-MM-DDTHH:MM:SSZ)"
  epoch_s="$(jq -rn --arg t "${!1}" '$t | fromdateiso8601 | floor')"
}

p90_rank() { printf '%s' $(((9 * $1 + 9) / 10)); }

p90() {
  local -a sorted
  local rank
  mapfile -t sorted < <(sort -n "$1")
  rank="$(p90_rank "${#sorted[@]}")"
  printf '%s' "${sorted[rank - 1]}"
}

now() {
  local seconds
  seconds="$(date -u +%s)"
  [[ "$seconds" =~ ^[0-9]+$ ]] || cannot_measure "date -u +%s answered $seconds, not a count of seconds"
  printf '%s' "$seconds"
}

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

container_log() {
  local filter
  local -a flags=()
  while [[ "${1:-}" == --* ]]; do
    flags+=("$1")
    shift
  done
  printf -v filter '%s AND ' 'resource.type="k8s_container"' \
    "resource.labels.namespace_name=\"${LOGGING_NAMESPACE:-dispatch}\"" "$@"
  gcloud logging read "${filter% AND }" --project "$LOGGING_PROJECT" "${flags[@]}" \
    >"$work/log" 2>"$work/gcloud" </dev/null ||
    cannot_measure "gcloud logging read failed: $(head -c 600 "$work/gcloud" | tr '\n' ' ')"
}

access_log() {
  container_log --format='value(textPayload)' 'textPayload:"msg=\"dispatch: request\""' "$@"
}

# shellcheck disable=SC2034 # $status and $elapsed are this function's answer, read by its caller
request_fields() {
  [[ "$1" =~ \ status=([0-9]+)\  ]] || cannot_measure "$2 holds no status:$1"
  status=$((10#${BASH_REMATCH[1]}))
  [[ "$1" =~ \ elapsed_ms=([0-9]+)\  ]] || cannot_measure "$2 holds no elapsed_ms:$1"
  elapsed=$((10#${BASH_REMATCH[1]}))
}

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

# shellcheck disable=SC2034 # $since_s, $since and $earlier_s are this function's answer, read by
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

fleet_waits() {
  local at="$1" wait_s="$2"
  ((at < since_s + wait_s)) || return 0
  printf "production's fleet serves %s, and its three hours start at %s: read again at or after %s with FLEET_SINCE=%s FLEET_COMMIT=%s\n" \
    "$fleet" "$since" "$(stamp $((since_s + wait_s)))" "$since" "$fleet"
  exit 3
}


probe_numbers() {
  local rank
  readonly reads_per_form=200 bound_ms=200 slow_read_us=1000000
  rank="$(p90_rank "$reads_per_form")"
  readonly stop_after=$((reads_per_form - rank + 1))
  readonly log_window_s=7200 log_pause_s=30 log_pauses=20
}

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

# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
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
      fetch "$work/body" "$base${probe_path[$form]}" -H "@$work/auth" -A "$agent_prefix/$probe_id/$form"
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

# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
read_probe_log() {
  local line form status elapsed names agent_field
  local -a lines
  printf -v names '%s|' "${forms[@]}"
  agent_field=" user_agent=$agent_prefix/$probe_id/(${names%|}) "
  access_log "$@"
  declare -gA held=() over=() failed_status=() statuses=() values=()
  for form in "${forms[@]}"; do
    held[$form]=0 over[$form]=0 failed_status[$form]=0 statuses[$form]='' values[$form]=''
  done
  mapfile -t lines <"$work/log"
  for line in "${lines[@]}"; do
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
  done
}

probe_complete() {
  local form
  for form in "${forms[@]}"; do
    ((held[$form] >= sent[$form])) || return 1
  done
}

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

# shellcheck disable=SC2034 # $failed is the look's verdict, read by its caller
# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
probe_over() {
  printf '%s: p90 %d ms over %d reads, over %d ms\n' "${title[$1]}" "$2" "${held[$1]}" "$bound_ms"
  failed=1
}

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


navigation_line() {
  [[ -s "$1" ]] || return 0
  printf 'navigation to the first row: p90 %d ms over %d loads\n' "$(p90 "$1")" "$(wc -l <"$1")"
}

# shellcheck disable=SC2154 # most_rows is set by the check that sources this file
first_page_read() {
  local limit offset=0
  [[ "$1" =~ [?\&]limit=([0-9]+)(\&|$) ]] || return 1
  limit="${BASH_REMATCH[1]}"
  [[ "$1" =~ [?\&]offset=([0-9]+)(\&|$) ]] && offset="${BASH_REMATCH[1]}"
  ((10#$limit >= 1 && 10#$limit <= most_rows && 10#$offset == 0))
}

# shellcheck disable=SC2154 # most_rows is set by the check that sources this file
paged_line() {
  if (($1 == 0)); then
    printf 'paged: every load sent a first-page read with a limit of at most %d that answered 200\n' "$most_rows"
  else
    printf 'paged: %d of %d loads sent no first-page read with a limit of at most %d that answered 200\n' \
      "$1" "$2" "$most_rows"
  fi
}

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
