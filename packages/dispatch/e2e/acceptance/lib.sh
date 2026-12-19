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
# its first check: a function resolves them when it runs, not when it is read. The HTTP vocabulary
# at the end reads `driver`, the script's name its first PASS line names, `session`, the session
# its bearer writes act for, `stamp`, the run's own suffix, `login`, the person person_send sends
# as, and `key`, the issue invoke writes a lens on; checked_issue adds to `keys`, the issues the
# caller closes when it exits. Those are named below so a reader of this file - and shellcheck,
# which reads one file at a time - sees what it reads of its caller. The caller assigns each it
# uses before its first check, and may make its own readonly afterwards.
: "${work:=}" "${status:=}" "${base:=}" "${database_url:=}"
: "${driver:=}" "${session:=}" "${stamp:=}" "${login:=}" "${key:=}" "${cli_entry:=}"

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

# require_server_bin sets the caller's readonly `server_bin` to the envoy-dispatch binary the run
# serves or runs, DISPATCH_E2E_SERVER_BIN made absolute or else $TMPDIR/bin/envoy-dispatch, this
# head's build, and refuses a path that is not an executable file.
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

# psql_run SECTION WHAT ARGS…: psql against DATABASE_URL with ARGS, stopping at the first error, its
# output in $work/psql.out; it runs without PGHOSTADDR, as query does. Its stdin is the caller's, so
# SQL a heredoc gives it may name a psql variable ARGS binds (-v NAME=VALUE, read as :'NAME'),
# which psql substitutes there and not in a -c command.
psql_run() {
  local section="$1" what="$2"
  shift 2
  env -u PGHOSTADDR psql "$database_url" -X -q -At -v ON_ERROR_STOP=1 "$@" >"$work/psql.out" 2>&1 ||
    fail "$section" "$what" "psql: $(<"$work/psql.out")"
}

# with_vars SECTION WHAT SQL NAME=VALUE…: runs SQL with each NAME bound as a psql variable (read as
# :'NAME'), its one value in $answer. The SQL is read from stdin, where psql substitutes a variable.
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

# want_value SECTION WHAT WANT SQL: the one value SQL reads is WANT.
want_value() {
  query "$1" "$2" "$4"
  [[ "$answer" == "$3" ]] || fail "$1" "$2" "read '$answer', want '$3' (from: $4)"
  pass "$1" "$2"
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

# --- the HTTP vocabulary of a driver that talks to a Dispatch server ----------------------------
#
# Each request goes to the caller's $base and leaves the answer's body in $work/body, its HTTP
# status in $status and its Content-Type in $content_type. The agent bearer is the header line the
# caller writes to $work/auth once read_bearer has read it, and a person's token the line
# mint_token writes, so no bearer reaches an argument list. A driver that defines one of these
# names itself keeps its own.

# The ten lens kinds the catalogue's migration seeds, those of the lens research the catalogue is
# seeded from (a record outside this repository).
seeded_kinds='["best-practice","boring-solution","botec","conway","first-principles","inversion","pre-mortem","reversibility","second-order","trade-off"]'

# The id of the personal token mint_token minted for each person, by login, which revoke_tokens
# revokes.
declare -A minted=()

# request AS METHOD PATH [JSON [RUN]]: sends METHOD PATH as AS: `agent`, the bearer in $work/auth;
# `cookie:<login>`, the session cookie sign_in left in $work/jar.<login>, with the server's origin,
# which the server requires of every write a cookie authenticates (enforceCookieOrigin); or
# `token:<login>`, the personal token mint_token left in $work/auth.<login>. RUN names a run of the
# command bar in the Dispatch-Going-Run header (contracts.GoingRunHeader). A request is given up
# after $max_time seconds, 60 unless the caller sets fewer.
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

# send METHOD PATH [JSON]: request as the agent bearer.
send() { request agent "$@"; }
# person_send METHOD PATH [JSON]: request as the person $login names, whom sign_in signed in.
person_send() { request "cookie:$login" "$@"; }

# actor: the session the caller's writes act for.
actor() { jq -cn --arg s "$session" '{kind: "session", id: $s}'; }

# close_issue KEY: the agent bearer closes the issue KEY, from a cleanup trap: a refusal is printed
# on stderr and stops nothing.
close_issue() {
  send PATCH "/api/v1/issues/$1" "$(jq -cn --argjson a "$(actor)" '{status: "done", actor: $a}')"
  [[ "$status" == 200 ]] ||
    printf '%s: could not close %s: HTTP %s: %s\n' "$driver" "$1" "$status" "$(body)" >&2
}

# sign_in SECTION LOGIN [MORE]: signs LOGIN in through the server's dev sign-in route,
# /auth/_dev/signin, keeping the session cookie in $work/jar.LOGIN. Its line is `PASS: SECTION
# signed in as LOGIN`, with MORE after it where given.
sign_in() {
  status="$(curl -sS --max-time 60 -o "$work/body" -w '%{http_code}' -c "$work/jar.$2" \
    "$base/auth/_dev/signin?login=$(q "$2")" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
  want_status 302 "$1" "dev sign-in as $2"
  grep -q $'\tdsession\t' "$work/jar.$2" || fail "$1" "dev sign-in as $2" "the answer set no session cookie"
  pass "$1" "signed in as $2${3-}"
}

# mint_token LOGIN: LOGIN's cookie mints a personal token with a name and no scopes, so it holds
# that person's own scopes (POST /api/v1/me/agent-tokens, as e2e/api.ts's mintAgentToken does). Its
# plaintext, the answer's `token`, goes to $work/auth.LOGIN as the header request sends, and its id
# to minted[LOGIN]. The answer, which holds the plaintext, is cleared once read, so no failure
# message prints it.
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

# revoke_tokens: each person's cookie revokes the token mint_token minted for them, from a cleanup
# trap: a refusal is printed on stderr and stops nothing.
revoke_tokens() {
  local person
  for person in "${!minted[@]}"; do
    request "cookie:$person" DELETE "/api/v1/me/agent-tokens/$(q "${minted[$person]}")"
    [[ "$status" == 2?? ]] ||
      printf '%s: could not revoke the token %s minted: HTTP %s: %s\n' "$driver" "$person" "$status" "$(body)" >&2
  done
}

# invoke SECTION WHAT AS BODY: AS invokes the lens BODY names on the caller's issue $key (POST
# /api/v1/issues/{key}/lenses), and the answer is 201. It sets $lens to the lens's address and
# $lens_id to its uuid, and keeps the answer in $work/invoked.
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

# seeded_catalogue: the agent bearer reads the lens catalogue (GET /api/v1/schema/blocks), kept in
# $work/catalogue.json, and it holds the ten kinds of $seeded_kinds. Its line, read before any lens
# is written, is `PASS: <driver> the catalogue holds its ten kinds`.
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

# checked_issue SECTION PROJECT TITLE: the agent bearer creates an issue in PROJECT titled TITLE,
# adds it to the caller's `keys`, the issues it closes when it exits, and writes the issue's
# verification document holding one check, c1, which it reads back among that document's blocks as
# a check. It sets $checked_key to the issue, $checked_check to the check's address and
# $checked_assignee to the person the issue went to: the project's default assignee, since the
# bearer acts for no person, and so a person who has signed in.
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

# another_project SECTION ASSIGNEE: the agent bearer creates a project of the run's own, whose
# default assignee is ASSIGNEE, a person who has signed in: the bearer acts for no person, so the
# create names one (createProject in packages/envoy/internal/dispatch/api/projects.go). It sets
# $other_project to the project's key, an X and nine letters spelling the run's second, modulo
# 100 000, and the last four digits of its process id. No route removes a project, so it stays on
# the server.
another_project() {
  other_project="X$(printf '%09d' "$((($(date +%s) % 100000) * 10000 + $$ % 10000))" | tr 0-9 A-J)"
  send POST /api/v1/projects "$(jq -cn --arg k "$other_project" --arg d "$2" --arg n "${driver%.sh} $stamp" \
    --argjson a "$(actor)" '{key: $k, name: "Another project of \($n)", default_assignee: $d, actor: $a}')"
  want_status 201 "$1" "create the project $other_project, whose default assignee is $2"
  pass "$1" "created the project $other_project, whose default assignee is $2"
}

# hold_roles SECTION ISSUE ROLE=SESSION...: publishes the session that holds each named Legion role
# of ISSUE, the issue's whole set, as the Legion daemon of ISSUE's project publishes it: PUT
# /api/v1/issues/ISSUE/role-holders through the caller's own `send` (METHOD PATH JSON, over the
# agent bearer), naming the session legion-daemon:<PROJECT>, <PROJECT> the key up to its first `-`.
# Dispatch stores, as a result's role, the role its recording session holds on the issue it is
# recorded on, so a driver that reads a role back gives its session that role before its first
# result there. A project with proven_sessions on takes the write only from a credential that
# proves that session, so the shared bearer publishes only where it is off, as on the local
# harness.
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
  local -a sorted
  local rank
  mapfile -t sorted < <(sort -n "$1")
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

# The jq definitions every read of Dispatch's lines takes, which a read of `gcloud logging read
# --format=json`, or of a server's own stderr, prefixes to its program. `fields` is an entry's
# line as its fields, and `line_fields` a line of a server's stderr as its fields, each in either
# form a build of the server writes it. This tree's server writes each line as one JSON object
# (packages/envoy/internal/logging's NewCloudHandler), which Logging stores as the entry's
# jsonPayload; an earlier build writes slog's text line, the entry's textPayload, whose
# `key=value` fields `text_fields` reads, a quoted value unquoted, with `msg` as `message`.
# Production holds both forms through a rollout and after a rollback, and a driver boots base
# builds beside this tree's (lib-baseline.sh), so a read of a log an earlier build can write takes
# `fields` or `line_fields`. A read of a log only this tree's own server writes takes
# `json_line_fields`, `line_fields` of the JSON form alone, which gives a text line no fields, so
# a line of the wrong form is not read as the line it waits for. A JSON line still being written
# does not parse, so neither gives it fields. `record` is a list of values as one line of a shell's
# read, split by the unit separator (0x1f), each value empty where it is null and with no control
# character, each made a space, so no separator or newline stands inside one: a read split at tabs
# would lose an empty value, since bash's read takes a tab for a space.
# A script that is no acceptance driver takes `entry_fields` alone, from a subshell that sources
# this file (`entry_fields="$(. …/lib.sh && printf '%s' "$entry_fields")"`), since the functions
# below are named as such a script names its own (fail, pass, run).
# Not readonly: a driver that sources lib-baseline.sh sources this file twice.
# shellcheck disable=SC2016 # the jq program names jq variables, not shell ones
entry_fields='
def text_fields:
  [scan("(?:^| )([A-Za-z0-9_.-]+)=(\"(?:[^\"\\\\]|\\\\.)*\"|[^ ]*)")
   | {key: .[0], value: (.[1] | if startswith("\"") then (fromjson? // .) else . end)}]
  | from_entries | .message = .msg;
def fields:
  if (.jsonPayload | type) == "object" then .jsonPayload
  elif (.textPayload | type) == "string" then .textPayload | text_fields
  else {} end;
def line_fields: if startswith("{") then fromjson? | objects else text_fields end;
def json_line_fields: if startswith("{") then fromjson? | objects else empty end;
def record: map(if . == null then "" else tostring | gsub("[[:cntrl:]]"; " ") end) | join("\u001f");
'

# access_log TERM...: the entries of Dispatch's access log in production's container logs that each
# TERM of a Logging filter matches as well (container_log), one a line in $work/requests
# (entry_fields' `record`): the entry's time, method, route, path, user_agent, status, elapsed_ms
# and bytes. An answer that is no list of entries ends the look, which cannot measure.
access_log() {
  container_log --format=json \
    '(textPayload:"msg=\"dispatch: request\"" OR jsonPayload.message="dispatch: request")' "$@"
  jq -r "$entry_fields"'.[] | fields as $f | select($f.message == "dispatch: request")
    | [.timestamp, $f.method, $f.route, $f.path, $f.user_agent, $f.status, $f.elapsed_ms, $f.bytes]
    | record' "$work/log" >"$work/requests" 2>"$work/jq" ||
    cannot_measure "gcloud logging read answered no list of entries: $(head -c 300 "$work/log" | tr '\n' ' ')"
}

# request_numbers STATUS ELAPSED WHOSE: sets `status` and `elapsed` from STATUS and ELAPSED, the
# status and the elapsed_ms of an access log entry (access_log). An entry that lacks either ends
# the run, which cannot measure, on `WHOSE holds no status:` or `WHOSE holds no elapsed_ms:`.
# shellcheck disable=SC2034 # $status and $elapsed are this function's answer, read by its caller
request_numbers() {
  [[ "$1" =~ ^[0-9]+$ ]] || cannot_measure "$3 holds no status: status '$1', elapsed_ms '$2'"
  status=$((10#$1))
  [[ "$2" =~ ^[0-9]+$ ]] || cannot_measure "$3 holds no elapsed_ms: status '$1', elapsed_ms '$2'"
  elapsed=$((10#$2))
}

# announcement: the server's newest announcement of a build in production's container logs over
# the 7 days before now, in either form (entry_fields): the line whose message is
# `dispatch: every live server process serves one build; announced it`, which the server writes
# once, when every live server process serves one build
# (packages/envoy/internal/dispatch/startup/started.go). Sets `announced`, the commit the line's
# `commit` field names, empty where the log holds no such line or the line names no commit; and
# `announced_s`, the entry's time in seconds since the epoch, a fraction of a second counted as a
# whole one, so that three hours from it are never less than three hours of the build, and 0 where
# the line names another commit than the fleet's, whose time no look reads. An answer that is no
# list of entries ends the look, which cannot measure.
announcement() {
  local entry time='' commit='' whole fraction
  local message='dispatch: every live server process serves one build; announced it'
  local entry_time='^([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(\.[0-9]+)?Z$'
  announced='' announced_s=0
  container_log --freshness=7d --order=desc --limit=1 --format=json \
    "(textPayload:\"msg=\\\"$message\\\"\" OR jsonPayload.message=\"$message\")"
  entry="$(jq -r --arg message "$message" "$entry_fields"'.[0] // empty | fields as $f
    | select($f.message == $message) | [.timestamp, $f.commit] | record' "$work/log" 2>"$work/jq")" ||
    cannot_measure "gcloud logging read answered no list of entries: $(head -c 300 "$work/log" | tr '\n' ' ')"
  IFS=$'\x1f' read -r time commit <<<"$entry" || true
  [[ "$commit" =~ ^[0-9a-f]{40}$ ]] || return 0
  announced="$commit"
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
# those of GET of `probe_route` whose User-Agent is the probe's and one of its forms. For each
# form it sets `held` (its lines), `over` (those over `bound_ms`), `failed_status` (those whose
# status is not 200), `statuses` (those statuses) and `values` (each line's elapsed_ms, one a
# line). Its locals take names no look gives a variable of its own, which a look may hold readonly.
# shellcheck disable=SC2154 # what this reads the look sets, as the probe's steps above say
read_probe_log() {
  local entry_at entry_method entry_route entry_path entry_agent entry_status entry_elapsed entry_bytes
  local form names probe_agent status elapsed
  printf -v names '%s|' "${forms[@]}"
  probe_agent="^$agent_prefix/$probe_id/(${names%|})$"
  access_log "$@"
  declare -gA held=() over=() failed_status=() statuses=() values=()
  for form in "${forms[@]}"; do
    held[$form]=0 over[$form]=0 failed_status[$form]=0 statuses[$form]='' values[$form]=''
  done
  # shellcheck disable=SC2034 # the read names each value of a record, read or not
  while IFS=$'\x1f' read -r entry_at entry_method entry_route entry_path entry_agent entry_status \
    entry_elapsed entry_bytes; do
    [[ "$entry_method" == GET && "$entry_route" == "$probe_route" && "$entry_agent" =~ $probe_agent ]] ||
      continue
    form="${BASH_REMATCH[1]}"
    request_numbers "$entry_status" "$entry_elapsed" "the line of probe $probe_id at $entry_at"
    values[$form]+="$elapsed"$'\n'
    held[$form]=$((held[$form] + 1))
    ((elapsed <= bound_ms)) || over[$form]=$((over[$form] + 1))
    if ((status != 200)); then
      failed_status[$form]=$((failed_status[$form] + 1))
      statuses[$form]="${statuses[$form]:+${statuses[$form]} }$status"
    fi
  done <"$work/requests"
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
  terms=("(textPayload:\"user_agent=$agent_prefix/$probe_id/\" OR jsonPayload.user_agent:\"$agent_prefix/$probe_id/\")"
    "timestamp>=\"$probe_at\"" "$log_until")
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

# lab_reads LOG: each access log line of LOG, the lab server's own log (priority-page-lab.sh), of a
# GET of /api/v1/issues whose user agent begins `<agent_prefix>/`, into `$work/reads` as `<user
# agent> <status> <elapsed_ms>`, in the order the server wrote them, which load_reads reads. A line
# is read in either form a build of the server writes, the JSON object or the text line
# (entry_fields' `line_fields`): the check's control runs on the merge base's checkout, whose
# server can write text. A line that holds no status or no elapsed_ms ends the run, which cannot
# measure (request_numbers).
# shellcheck disable=SC2154 # agent_prefix is the caller's; status and elapsed request_numbers sets
lab_reads() {
  local agent read_status read_elapsed
  : >"$work/reads"
  while IFS=$'\x1f' read -r agent read_status read_elapsed; do
    request_numbers "$read_status" "$read_elapsed" "the access log line of $agent"
    printf '%s %s %s\n' "$agent" "$status" "$elapsed" >>"$work/reads"
  done < <(jq -Rr --arg prefix "$agent_prefix/" "$entry_fields"'line_fields
    | select(.message == "dispatch: request" and .method == "GET" and .route == "/api/v1/issues"
        and (.user_agent | type) == "string" and (.user_agent | startswith($prefix)))
    | [.user_agent, .status, .elapsed_ms] | record' "$1")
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
