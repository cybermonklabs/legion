#!/usr/bin/env bash
# Keeps the devbox Dispatch on the newest main commit whose image is `latest`.
set -euo pipefail

POLL="${POLL:-300}"
REPO="${REPO:-/home/ubuntu/.worktrees/legion/dn-an}"
COMPOSE_PROJECT="${COMPOSE_PROJECT:-envoy-dispatch}"
COMPOSE_DIR="${COMPOSE_DIR:-$REPO/packages/envoy/deploy/compose}"
BACKUPS="${BACKUPS:-/home/ubuntu/tmp/dispatch-backups}"
IMAGE="${IMAGE:-ghcr.io/cybermonklabs/legion/envoy}"
COMPOSE_FILE="$COMPOSE_DIR/dispatch.compose.yml"
# pg_dump N dumps servers <= N; the production database is Aurora PostgreSQL 16.
PG_DUMP_IMAGE="${PG_DUMP_IMAGE:-postgres:16.11-alpine}"
# SCHEMA_READ_DEADLINE is how long schema_applied polls the migration advisory key before it
# gives up on reading the applied set. It bounds the whole read and not merely the start of its
# last try: each try's own timeout is the time this deadline leaves, capped at a minute.
SCHEMA_READ_DEADLINE="${SCHEMA_READ_DEADLINE:-60}"

case "$#" in
  0)
    once=false
    ;;
  1)
    if [[ "$1" != "--once" ]]; then
      printf 'usage: %s [--once]\n' "$0" >&2
      exit 2
    fi
    once=true
    ;;
  *)
    printf 'usage: %s [--once]\n' "$0" >&2
    exit 2
    ;;
esac

mkdir -p "$BACKUPS"

# The env file owns the deployed reference: the deployer writes it there (env_file set) and reads
# it back through Compose. A value in the deployer's environment would win over the file's and
# never change, so an inherited ENVOY_IMAGE_TAG is ignored.
unset ENVOY_IMAGE_TAG

# env_stage is the staging file a write of the env file holds while it runs (env_file set): it
# holds the file's settings, secrets among them, so the EXIT trap removes it when the deployer
# exits. A SIGKILL, which no trap sees, can leave it: its name is git-ignored
# (packages/envoy/.gitignore), and a later start removes it (env_file sweep, below).
env_stage=
trap 'rm -f -- "${env_stage:-}"' EXIT

# File descriptor 3 is the deployer's own standard output. A reader that runs inside a command
# substitution logs its failure there, so the line reaches the log beside every other line rather
# than the value its caller reads.
exec 3>&1

# compose_refusal, the one formatter of a Compose refusal both deploy scripts share.
# shellcheck source=SCRIPTDIR/compose-refusal.sh
. "$(dirname "${BASH_SOURCE[0]}")/compose-refusal.sh"

log() {
  printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"
}

compose() {
  local duration="$1"
  shift
  timeout "$duration" docker compose -p "$COMPOSE_PROJECT" -f "$COMPOSE_FILE" "$@"
}

compose_with_tag() {
  local tag="$1"
  local duration="$2"
  shift 2
  env ENVOY_IMAGE_TAG="$tag" timeout "$duration" docker compose -p "$COMPOSE_PROJECT" -f "$COMPOSE_FILE" "$@"
}

# The deployer reads the compose env file only through Compose's own resolution, and only through
# `docker compose config --format json`, which Compose has had since before 2.12.2, the oldest
# release it was measured on (`config --environment` needs Compose 2.28): compose_values
# below for the variables Compose interpolates with (ENVOY_IMAGE_TAG, and ENVOY_IMAGE_SCHEMA, the
# deployer's own record), resolved_settings for the dispatch service's environment. It writes the
# file only through env_file, the one function that names its path. autodeploy_test.sh holds the
# script to that (its static check, and a behavioural row).

# config_failed STATUS ERRFILE COMMAND WHAT logs why a `docker compose config` ended with STATUS: a
# timeout by name; any other failure as Compose that cannot run, by name, when `docker compose
# version` fails too, else by compose_refusal's reason from ERRFILE, with COMMAND, the one an
# operator runs to read Compose's own message; WHAT ends the line ("not deploying <sha>"). Compose
# is probed here, after a read failed, and not before every read: each `docker compose` starts the
# docker CLI and the Compose plugin twice, and a pass that deploys reads the configuration twice.
# Its line goes to file descriptor 3, as the readers that call it run inside a command substitution.
config_failed() {
  if (($1 == 124)); then
    log "docker compose config did not answer within 60 s; run \`$3\` to see why; $4" >&3
  elif ! docker compose version >/dev/null 2>&1; then
    log "docker compose cannot run (docker compose version failed); the deployer reads Dispatch's settings through Compose's own configuration; $4" >&3
  else
    log "Compose refused $COMPOSE_FILE with the env file in $COMPOSE_DIR: $(compose_refusal "$2" "$1" "$3"); $4" >&3
  fi
}

# environment_values SERVICE WHAT NAME... reads Compose's JSON (`config --format json`) on its
# standard input and prints the environment value of each NAME in SERVICE, one a line, each after
# a `=` so that no line is empty (the caller strips it): a `$` Compose prints doubled is halved
# back, and a name the service does not set is empty. It names what it could not read, never a
# value - one of its own three causes, or python3's exit status - and fails; WHAT ends that line.
environment_values() {
  local service=$1 what=$2 err status why values
  shift 2
  err=$(mktemp)
  values=$(python3 -c '
import json, sys
service = sys.argv[1]
try:
    environment = json.load(sys.stdin)["services"][service].get("environment") or {}
except ValueError:
    sys.exit("its answer is not JSON")
except (KeyError, TypeError, AttributeError):
    sys.exit("its answer holds no " + service + " service")
for name in sys.argv[2:]:
    value = (environment.get(name) or "").replace("$$", "$")
    if "\n" in value:
        sys.exit("the value of " + name + " holds a line break")
    print("=" + value)
' "$service" "$@" 2>"$err") || {
    status=$?
    why=$(tail -n 1 "$err")
    case $why in
      "its answer is not JSON" | "its answer holds no $service service" | "the value of "[A-Z_]*" holds a line break") ;;
      *) why="python3 exited $status" ;;
    esac
    rm -f "$err"
    log "could not read the $service service's environment from docker compose config: $why; $what" >&3
    return 1
  }
  rm -f "$err"
  printf '%s\n' "$values"
}

# compose_values WHAT NAME... prints, one a line after a `=`, each NAME as Compose interpolates it
# from the env file and the deployer's own environment (which holds no ENVOY_IMAGE_TAG: unset at
# start): `docker compose config --format json` over a document of the deployer's own on its
# standard input, a service that is never started whose environment names each as `${NAME:-}`,
# with COMPOSE_DIR as the project directory, so Compose reads the env file it reads for
# dispatch.compose.yml. On a failure it logs why, by name and with no text of Compose's or of the
# file, ending the line with WHAT, and fails, printing nothing.
compose_values() {
  local what=$1 err status answer document name command
  shift
  command="docker compose -p $COMPOSE_PROJECT -f $COMPOSE_FILE config"
  document=$'services:\n  read:\n    image: scratch\n    environment:'
  for name in "$@"; do
    document+=$'\n'"      $name: \${$name:-}"
  done
  err=$(mktemp)
  answer=$(printf '%s\n' "$document" |
    timeout 60 docker compose --project-directory "$COMPOSE_DIR" -p "$COMPOSE_PROJECT-read" -f - config --format json 2>"$err") || {
    status=$?
    config_failed "$status" "$err" "$command" "$what"
    rm -f "$err"
    return 1
  }
  rm -f "$err"
  environment_values read "$what" "$@" <<<"$answer"
}

# deployed_tag prints ENVOY_IMAGE_TAG as Compose interpolates it: the tag or pinned reference
# serving now. WHAT ends the line it logs when it cannot read it, and it then fails.
deployed_tag() {
  local value
  value=$(compose_values "$1" ENVOY_IMAGE_TAG) || return 1
  printf '%s' "${value#=}"
}

# env_file is the one function that names the compose env file's path.
#
# `env_file sweep` removes every regular file the deployer's user owns in COMPOSE_DIR whose name
# begins `.env.stage.` and is older than one minute: a staging file a deployer killed by a signal
# no trap sees left, but never a staging file a concurrent writer just opened. Nothing else in the
# directory is touched.
#
# `env_file set NAME VALUE` makes VALUE the value Compose reads for NAME from the env file: every
# `NAME=` line, with blanks before it or around `=` or an `export` prefix, is removed and
# `NAME=VALUE` appended (a `NAME: value` line, which Compose also reads, is kept, and loses to the
# appended line, which Compose reads last). VALUE is one of the deployer's own, an image selector
# or a schema record, which needs no quoting. The new file is written beside the env file to
# `.env.stage.XXXXXX`, mode 0600 (mktemp's), which env_stage names so the EXIT trap above removes
# it, and renamed over the env file, which on one filesystem cannot fail for a reason the write did
# not already meet; the env file then gets back the target's mode, following an env-file symlink
# before the rename replaces that link.
env_file() {
  local env_path="$COMPOSE_DIR/.env" stage_prefix=".env.stage." mode status=0
  case $1 in
    sweep)
      find "$COMPOSE_DIR" -maxdepth 1 -type f -user "$(id -u)" -name "$stage_prefix*" -mmin +1 -delete
      ;;
    set)
      # Follow a symlink so the replacement receives the target's private mode, not the link's 777.
      mode=$(stat -L -c %a "$env_path") || return 1
      if env_stage=$(mktemp "$COMPOSE_DIR/${stage_prefix}XXXXXX"); then
        grep -vE "^[[:space:]]*(export[[:space:]]+)?$2[[:space:]]*=" "$env_path" >"$env_stage" || status=$?
        if ((status > 1)) || ! printf '%s=%s\n' "$2" "$3" >>"$env_stage" || ! mv -f "$env_stage" "$env_path"; then
          rm -f -- "$env_stage"
          status=2
        fi
      else
        status=2
      fi
      env_stage=
      ((status < 2)) || return 1
      chmod "$mode" "$env_path" || log "wrote $2 to the env file in $COMPOSE_DIR, and could not give it back its mode $mode; it is 0600"
      ;;
    *)
      log "env_file: no action '$1'"
      return 2
      ;;
  esac
}

# resolved_settings SHA IMAGE_REF reads the five settings deploy() checks, as Compose resolves
# them with the promoted image reference (`docker compose config --format json` over the
# checked-out compose file and the env file, the dispatch service's environment), into `resolved`.
# The JSON, which holds DATABASE_URL with its password, goes from Compose into a shell variable and to
# python3 on its standard input, never into a process argument or the log. It refuses, logging why
# and no text of Compose's or of the file: when `docker compose` cannot run or python3 is not on
# PATH, by name; when Compose does not answer within 60 s; when Compose refuses the configuration
# (compose_refusal); and when python3 cannot read the dispatch service's environment from the
# answer (environment_values).
declare -A resolved=()
resolved_settings() {
  local sha=$1 image_ref=$2 err answer values value i=0 status command
  local -a names=(DISPATCH_SERVER_URL ENVOY_ACCOUNT_GOOGLE_AUDIENCE ENVOY_ACCOUNT_TOKEN_FILE DATABASE_URL DISPATCH_PORT)
  command="ENVOY_IMAGE_TAG=$image_ref docker compose -p $COMPOSE_PROJECT -f $COMPOSE_FILE config"
  err=$(mktemp)
  answer=$(compose_with_tag "$image_ref" 60 config --format json 2>"$err") || {
    status=$?
    config_failed "$status" "$err" "$command" "not deploying $sha"
    rm -f "$err"
    return 1
  }
  rm -f "$err"
  values=$(environment_values dispatch "not deploying $sha" "${names[@]}" <<<"$answer") || return 1
  resolved=()
  while IFS= read -r value; do
    resolved[${names[i]}]=${value#=}
    i=$((i + 1))
  done <<<"$values"
  ((i == ${#names[@]})) || {
    log "read $i of the dispatch service's ${#names[@]} settings from docker compose config; not deploying $sha"
    return 1
  }
  return 0
}

# python3_ready WHAT says whether the deployer can read Compose's configuration with python3,
# refused by name with WHAT ending the line. That `docker compose` runs at all is asked only once a
# read of the configuration fails (config_failed).
python3_ready() {
  if ! command -v python3 >/dev/null; then
    log "python3 is not on PATH; the deployer reads Dispatch's settings from docker compose config with it; $1"
    return 1
  fi
}

# database_url_split reads DATABASE_URL into db_url, the URL without its password, and db_password,
# that password percent-decoded. The database clients below get db_url as their argument and the
# password as PGPASSWORD, an environment variable, so no process's arguments carry a credential:
# a container's processes are the host's, and /proc/<pid>/cmdline is world-readable on a shared
# host. It accepts exactly one shape and fails on every other, printing nothing:
#
#   postgres[ql]://<user>[:<password>]@<host>[:<port>]/<database>[?<key>=<value>[&<key>=<value>]…]
#
#   - <user>, <database> and each <value>: ASCII letters, digits, `.`, `_` and `-`.
#   - <password>: ASCII letters, digits, `.`, `_`, `~` and `-`, and %XX escapes other than %00,
#     whose decoded bytes are valid UTF-8. Any other character (@ : / ? # [ ], %, a space,
#     non-ASCII) has to be percent-encoded.
#   - <host>: dot-separated labels of ASCII letters, digits and hyphens, none empty and none
#     starting or ending with a hyphen. That is a host name or an IPv4 address; no brackets, no
#     second host, no socket path.
#   - <port>: 1 to 65535.
#   - <key>: sslmode, connect_timeout or application_name.
#
# In that shape every reading of the URL, the deployer's, libpq's and pgx's, puts the password in
# the same place, and nowhere else. LC_ALL=C makes the ranges ASCII whatever the caller's locale:
# under en_US.UTF-8, [a-z] and [0-9] also match letters and digits outside ASCII, and under a
# double-byte locale such as GBK one character can hide an @.
database_url_split() {
  local LC_ALL=C
  local value='[A-Za-z0-9._-]+'
  local key='(sslmode|connect_timeout|application_name)'
  local escape='%(0[1-9A-Fa-f]|[1-9A-Fa-f][0-9A-Fa-f])'
  local label='[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?'
  local port='([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5])'
  local grammar="^(postgres|postgresql)://$value(:([A-Za-z0-9._~-]|$escape)+)?@$label(\\.$label)*(:$port)?/$value(\\?$key=$value(&$key=$value)*)?\$"
  local userinfo
  local password=""
  if [[ ! "$1" =~ $grammar ]]; then
    return 1
  fi
  # An accepted URL holds exactly one @, so the user and password are before it, and the rest of
  # the URL, the clients' part, is after it.
  userinfo="${1#*://}"
  userinfo="${userinfo%%@*}"
  if [[ "$userinfo" == *:* ]]; then
    password="${userinfo#*:}"
  fi
  printf -v db_password '%b' "${password//%/\\x}"
  # Docker rewrites an environment value that is not valid UTF-8, so such a password would reach
  # the clients as different bytes than libpq or pgx read from the URL. The check reads it from a
  # pipe, never an argument.
  if ! printf '%s' "$db_password" | iconv -f UTF-8 -t UTF-8 >/dev/null 2>&1; then
    return 1
  fi
  db_url="${1%%://*}://${userinfo%%:*}@${1#*@}"
}

# pg_client runs shell command $2 in the pg_dump image, bounded at $1 seconds (0: unbounded), with
# the connection in its environment: DATABASE_URL (db_url) and PGPASSWORD (db_password), each passed
# to docker by name, so docker reads the value from this process's environment. --init runs the
# command under an init that passes on the signal docker forwards when `timeout` fires; as PID 1
# the shell would ignore it, and the container would outlive the bound.
pg_client() {
  PGPASSWORD="$db_password" DATABASE_URL="$db_url" timeout "$1" \
    docker run --init --rm --network host -e PGPASSWORD -e DATABASE_URL "$PG_DUMP_IMAGE" sh -c "$2"
}

# schema_applied prints a value standing for the set of migrations the database has applied:
#
#   <max>-<count>-<sha256 of the versions, ascending, one per line>
#
# Not max(version) alone, the `schema_version` Dispatch's /healthz reports: a migration whose
# version is below one already applied, a numbered migration merged after a timestamped one
# deployed, leaves max where it was, and a guard reading max alone would start the previous image
# on a schema it never ran against. The max and the count are there for a reader of a log line;
# the digest is what changes whenever the set changes.
#
# It reads under the advisory lock Dispatch's migration runner holds for each migration
# (internal/dispatch/store/store.go, migrationLockKey): one psql session runs a script that tries
# for the key and then, only once the try was granted, reads the versions. A migration
# transaction still in flight, one a stopped image sent its commit for included, is waited out
# only as far as the deadline below reaches: one that ends inside it ends before the read takes
# its snapshot, and one still holding the key when the deadline passes is not waited out at all:
# that read fails, and the caller refuses to deploy rather than read behind a held key. The
# versions a granted try reads come back ordered by the database, and the key is still held as
# they do (measured on PostgreSQL 18.6: while the read runs, the reading backend is the one
# session holding the key in that database). The session's end releases it. One statement
# could not take the key and read behind it: a statement's snapshot is taken when it starts,
# before its own one-time filter calls pg_try_advisory_lock, so its read would still be of the
# schema as it stood before the migration committed (measured too).
#
# It polls the key rather than waiting for it, because any blocking wait on this key deadlocks
# against the runner that holds it. A backend blocked on a lock keeps the snapshot its statement
# took, and CREATE INDEX CONCURRENTLY waits for every snapshot older than its own, so a holder
# building an index concurrently and a waiter on the key wait for each other (PostgreSQL 18.6,
# SQLSTATE 40P01). The runner polls for the same reason (store.go, lockMigrations). So each try is
# a psql session of its own, with no statement open between two tries: a try refused the key
# answers f, takes nothing and reads nothing at all, and the next try follows a second later as a
# fresh session holding nothing. The \if is what keeps the read out of a refused try, and it is
# no nicety. A read that ran behind a held key can fail (a first boot holds the key before
# schema_migrations is committed, and the runner's one-time ALTER TABLE, which widens the version
# and adds the name and checksum columns, makes the read wait out its lock_timeout), and under
# ON_ERROR_STOP=1 that failure ends psql non-zero, which would end this read in its caller rather
# than try the key again. Once the deadline passes with the key still held the read fails, and the
# caller refuses to deploy rather than wait for ever.
# The deadline bounds the whole read, not merely the start of its last try: each try's timeout is
# the time the deadline leaves, capped at the minute a try is given where the deadline leaves
# more, so a try that starts a second before the deadline ends at it rather than a minute past
# it. With SCHEMA_READ_DEADLINE where it stands, a first try against a free key still gets the
# whole minute.
#
# psql's stderr is dropped, since its diagnostics can quote the connection; a failure prints
# nothing and returns psql's status, or 1 for an answer that is no list of versions.
schema_applied() {
  local sql answer versions line count max digest deadline try now left
  # The script reaches psql on its standard input, since \gset and \if are psql's own and -c
  # takes SQL alone. The here-document is the container shell's, so the script travels as part of
  # sh -c's argument (pg_client) and nothing of it reaches psql's own arguments; it carries no
  # credential, only the connection's name in the environment.
  sql="psql -X -q -At -v ON_ERROR_STOP=1 -f - \"\$DATABASE_URL\" <<'PSQL'
set lock_timeout = 30000;
select pg_try_advisory_lock(8150001) as got \\gset
\\echo :got
\\if :got
select version from schema_migrations order by version;
\\endif
PSQL
"
  deadline=$((SECONDS + SCHEMA_READ_DEADLINE))
  try=0
  while true; do
    # Two bounds on the poll, whichever comes first, both read before a try is sent rather than
    # after one is refused: the deadline, and the count of tries a deadline of seconds can hold
    # with a second between two of them. The count is what bounds the poll where a sleep returns
    # early (the test suite's own sleep returns at once, but for the cases that ask it for a real
    # one); without it such a run would reach for the key as fast as it can until the deadline
    # passes. The deadline is tested here and nowhere else, so a poll that lost this test would
    # run its 60 tries out past it, which is what the suite's three-second case reads.
    # The clock is read once for each try. The test and the bound below both use that one reading.
    # A clock read twice can reach the deadline between the two reads. Then the try passes the test
    # and gets a bound of 0. The suite's case of a clock that moves at each read checks this.
    now=$SECONDS
    ((now < deadline && try++ < 60)) || return 1
    # What this try is given: the time the deadline leaves, capped at a minute. That is how the
    # read ends inside the deadline rather than a timeout past it, where a try starting a second
    # before the deadline would otherwise get a minute of its own. The test above read the same
    # clock reading, so the deadline leaves at least a second. pg_client is never given 0, which it
    # reads as unbounded.
    left=$((deadline - now))
    ((left > 60)) && left=60
    answer=$(pg_client "$left" "$sql" 2>/dev/null) ||
      return
    [[ "$answer" == t || "$answer" == t$'\n'* ]] && break
    # f: another session holds the key. Any other answer is none of this read's.
    [[ "$answer" == f || "$answer" == f$'\n'* ]] || return 1
    sleep 1
  done
  versions="${answer#t}"
  versions="${versions#$'\n'}"
  count=0
  max=0
  digest=""
  if [[ -n "$versions" ]]; then
    while IFS= read -r line; do
      [[ "$line" =~ ^[0-9]+$ ]] || return 1
      digest+="$line"$'\n'
      count=$((count + 1))
      max="$line"
    done <<<"$versions"
  fi
  digest=$(printf '%s' "$digest" | sha256sum) || return 1
  printf '%s-%s-%s\n' "$max" "$count" "${digest%% *}"
}

# schema_changed answers whether the applied set moved from a recorded baseline to the set the
# database holds now: 0 when it moved, 1 when it did not. A baseline in the form above holds the
# whole set, so any difference is a move; a bare max(version), which the deployer before this one
# recorded, holds only the highest version, so all it can show is a version applied above it.
schema_changed() {
  local baseline="$1"
  local now="$2"
  if [[ "$baseline" == *-* ]]; then
    [[ "$now" != "$baseline" ]]
    return
  fi
  ((${now%%-*} > baseline))
}

# schema_label describes a value for a log line: the highest version applied, and, for a value
# that holds the set, how many versions that set holds.
schema_label() {
  local rest
  if [[ "$1" == *-* ]]; then
    rest="${1#*-}"
    printf '%s (%s applied)\n' "${1%%-*}" "${rest%%-*}"
  else
    printf '%s\n' "$1"
  fi
}

# newest_published_main prints `<commit>@<digest>` for the image `latest` names, when that commit
# is one of origin main's last 30. Its caller reads it in a command substitution, so it logs why it
# prints none on file descriptor 3.
newest_published_main() {
  local tip sha fetched latest latest_digest latest_sha
  local LC_ALL=C
  # jj's fetch writes to standard error even when nothing changed, so what it wrote is logged
  # only when it failed, on the stop line itself.
  if ! fetched=$(jj -R "$REPO" git fetch 2>&1 >/dev/null); then
    log "could not fetch origin: ${fetched//$'\n'/ }; not deploying" >&3
    return 1
  fi
  # A bookmark in conflict with a deletion can report just one added commit.
  if ! tip=$(jj --ignore-working-copy -R "$REPO" bookmark list --all-remotes 'exact:main' \
    -T 'if(remote == "origin" && present && !conflict, added_targets.map(|c| c.commit_id()).join("\n") ++ "\n")'); then
    log "could not read origin's main bookmark; not deploying" >&3
    return 1
  fi
  if [[ ! "$tip" =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]]; then
    log "origin's main bookmark has no single unconflicted tip; not deploying" >&3
    return 1
  fi
  # Follow `latest`: release-envoy-listener.yaml annotates it with the commit SHA it promotes,
  # and moves it only for commits whose tree was tested by a passing CI run.
  # Read the digest and revision of the same index in one response. The revision is not a
  # pull reference: an off-main build can overwrite that commit's tag.
  # Put the annotation first: older Buildx treats templates starting with `{{.Manifest` as
  # requests for its human-readable report.
  if ! latest=$(timeout 60 docker buildx imagetools inspect \
    --format '{{index .Manifest.Annotations "org.opencontainers.image.revision"}}@{{.Manifest.Digest}}' "$IMAGE:latest" 2>/dev/null); then
    log "could not read latest image" >&3
    return 1
  fi
  latest_sha=${latest%@*}
  latest_digest=${latest##*@}
  if [[ -z "$latest_sha" ]]; then
    log "latest image has no readable revision annotation" >&3
    return 1
  fi
  if [[ "$latest" != *@* || ! "$latest_digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
    log "latest image has no valid sha256 manifest digest" >&3
    return 1
  fi
  # Verify the revision is on main's history.
  while IFS= read -r sha; do
    if [[ "$sha" == "$latest_sha" ]]; then
      printf '%s\n' "$latest"
      return 0
    fi
  done < <(jj --ignore-working-copy -R "$REPO" log -r "ancestors(commit_id(\"$tip\"), 30)" --no-graph -T 'commit_id ++ "\n"')
  log "latest image revision does not match any of the last 30 main commits" >&3
  return 1
}

prune_backups() {
  local -a dumps=()
  local dump
  local i
  while IFS= read -r -d '' dump; do
    dumps+=("$dump")
  done < <(find "$BACKUPS" -maxdepth 1 -type f -name 'pre-*.dump' -printf '%T@:%p\0' | sort -znr)
  for ((i = 10; i < ${#dumps[@]}; i++)); do
    rm -f -- "${dumps[i]#*:}"
  done
}

oauth_redirect_uri() {
  local origin="$1"
  local port="$2"
  local host="${origin#http://}"
  host="${host#https://}"
  curl -s -o /dev/null -w '%{redirect_url}' -H "Host: $host" "http://127.0.0.1:$port/auth/start" |
    python3 -c 'import sys, urllib.parse as u; query = u.parse_qs(u.urlparse(sys.stdin.read()).query); print(query.get("redirect_uri", [""])[0])'
}

# wait_for_health waits up to 90 s for /healthz on port $1 to answer 200 with NATS connected, or
# turned off (`nats` null). Dispatch serves while NATS is down or refuses its credential, so a 200
# alone would keep an image whose NATS connection fails; reading `nats` rolls such an image back, as
# when Dispatch exited at boot without NATS. A NATS outage fails the previous image's check too.
wait_for_health() {
  local port="$1"
  local attempt
  for ((attempt = 0; attempt < 30; attempt++)); do
    sleep 3
    if curl -sf --max-time 3 "http://127.0.0.1:$port/healthz" |
      python3 -c 'import json, sys; sys.exit(json.load(sys.stdin).get("nats") is False)' 2>/dev/null; then
      return 0
    fi
  done
  return 1
}

rollback() {
  local previous="$1"
  local dispatchPort="$2"
  env_file set ENVOY_IMAGE_TAG "$previous" ||
    log "could not write ENVOY_IMAGE_TAG=$previous to the env file in $COMPOSE_DIR; restarting the previous image without updating the env file"
  if ! compose_with_tag "$previous" 300 up -d --no-deps dispatch; then
    log "rollback compose failed for $previous"
    return 1
  fi
  if ! wait_for_health "$dispatchPort"; then
    log "rollback to $previous did not become healthy within 90s"
    return 1
  fi
}

# roll_back_or_stop answers a deploy of $sha that failed. It restores $previous only while the
# schema is still the one $previous runs against. A failed image may have migrated before it failed,
# and an image older than its database's schema can write what the newer release fails to read
# (packages/envoy/internal/dispatch/store/README.md). So it stops $sha first and
# confirms the stop, then reads the schema, so nothing $sha runs can move it after the read. Once the
# set of applied migrations has changed, or the stop or the read fails, it starts nothing and fails,
# for an operator to recover forward. It compares the whole set, not max(version): a migration
# applied below one already applied leaves the max where it was.
#
# A $baseline the deployer before this one recorded is a bare max(version), with no set behind it.
# While the tag that wrote it is still deployed, it is compared the old way, so a retry in flight
# across the upgrade keeps the safety it started with; the first deploy under a new tag records the
# set.
roll_back_or_stop() {
  local sha="$1"
  local previous="$2"
  local baseline="$3"
  local dispatchPort="$4"
  local running
  local now
  local status
  local refusing
  refusing="so refusing to roll back to $previous, which runs against schema $(schema_label "$baseline"), and forward recovery is required"
  if ! compose 120 stop dispatch; then
    log "could not stop $sha, $refusing"
    return 1
  fi
  if ! running=$(compose 60 ps --status running -q dispatch) || [[ -n "$running" ]]; then
    log "could not confirm $sha stopped, $refusing"
    return 1
  fi
  now=$(schema_applied) || {
    status=$?
    log "could not read the schema version after stopping $sha (status $status), $refusing"
    return 1
  }
  if schema_changed "$baseline" "$now"; then
    log "refusing to roll back to $previous: it runs against schema $(schema_label "$baseline"), and $sha changed the applied migrations to $(schema_label "$now") before it failed. $sha is stopped, and forward recovery is required: deploy an image that fixes it, or start $sha by hand once its failure is understood. Never start $previous against schema $(schema_label "$now")"
    return 1
  fi
  log "rolling back to $previous (schema $(schema_label "$now"))"
  rollback "$previous" "$dispatchPort"
}

deploy() {
  local image_ref="$1"
  local sha="${image_ref%@*}"
  local previous
  local databaseUrl
  local db_url
  local db_password
  local dispatchPort
  local status
  local before
  local recorded
  local baseline
  local dump
  local origin
  local redirect
  local expected

  # The reference that serves now, as Compose resolves it, which a failed deploy rolls back to.
  # run_once refuses a read that fails, so an empty value here is a file naming none.
  previous=$2
  # The settings below are read from Compose's own resolution of the checked-out compose file and
  # .env with the pinned reference (resolved_settings), the configuration `up` then starts, never from
  # the .env's text: Compose expands `${...}`, unquotes, takes an `export` prefix and the shell's
  # value over the file's, and only its reading is what the container gets.
  resolved_settings "$sha" "$image_ref" || return 1
  origin=${resolved[DISPATCH_SERVER_URL]}
  if [[ -z "$origin" ]]; then
    log "Compose resolves DISPATCH_SERVER_URL empty from the env file in $COMPOSE_DIR; not deploying $sha"
    return 1
  fi
  # Dispatch starts only with its identity at the Envoy listener (dispatch.compose.yml's entrypoint),
  # and a container that refuses restart-loops under `restart: unless-stopped`, as the previous
  # image's rollback under the same file would: a .env Compose reads neither setting from is refused
  # here, before the backup, and the image that serves keeps serving.
  if [[ -z "${resolved[ENVOY_ACCOUNT_GOOGLE_AUDIENCE]}${resolved[ENVOY_ACCOUNT_TOKEN_FILE]}" ]]; then
    log "Compose resolves neither ENVOY_ACCOUNT_GOOGLE_AUDIENCE nor ENVOY_ACCOUNT_TOKEN_FILE from the env file in $COMPOSE_DIR, and Dispatch refuses to start without its identity at the Envoy listener (see packages/envoy/deploy/README.md, \"Dispatch's identity at the Envoy listener\"); not deploying $sha"
    return 1
  fi
  databaseUrl=${resolved[DATABASE_URL]}
  if [[ -z "$databaseUrl" ]]; then
    log "Compose resolves DATABASE_URL empty from the env file in $COMPOSE_DIR; not deploying $sha"
    return 1
  fi
  if ! database_url_split "$databaseUrl"; then
    log "DATABASE_URL in the env file in $COMPOSE_DIR is not in the one form the deployer accepts, the only one in which it can keep the password off its database clients' process arguments; see packages/envoy/deploy/README.md, \"Auto-deployer\", for the form; not deploying $sha"
    return 1
  fi
  # The port the health and login checks dial, as Compose resolves it for the container (its default
  # 8766 included), so `DISPATCH_PORT="8766"` or `DISPATCH_PORT=${PORT}` dials the port Dispatch
  # listens on and a good deploy is not rolled back.
  dispatchPort=${resolved[DISPATCH_PORT]}
  if [[ ! "$dispatchPort" =~ ^[0-9]{1,5}$ ]]; then
    log "Compose resolves DISPATCH_PORT to '$dispatchPort' from the env file in $COMPOSE_DIR, which is no port; not deploying $sha"
    return 1
  fi
  if [[ -z "$previous" ]]; then
    log "Compose resolves no ENVOY_IMAGE_TAG from the env file in $COMPOSE_DIR, the image that serves now and the one a failed deploy rolls back to; not deploying $sha"
    return 1
  fi
  before=$(schema_applied) || {
    status=$?
    log "could not read the schema version (status $status); not deploying $sha"
    return 1
  }
  # ENVOY_IMAGE_SCHEMA is <ENVOY_IMAGE_TAG>:<value>, where <value> stands for the set of migrations
  # the previous image ran against when the deployer first tried to replace it. Split at the
  # last colon: a digest-qualified reference itself contains a colon. Keep the baseline while
  # that reference is deployed, so retries don't mistake a schema the failed image changed for
  # the previous image's schema. A legacy value is a bare max(version). run_once read the record
  # in the same call as the deployed reference.
  recorded=$3
  if [[ -n "$recorded" && "${recorded%:*}" == "$previous" ]]; then
    baseline="${recorded##*:}"
    if [[ ! "$baseline" =~ ^[0-9]+-[0-9]+-[0-9a-f]{64}$ && ! "$baseline" =~ ^[0-9]+$ ]]; then
      log "ENVOY_IMAGE_SCHEMA in the env file in $COMPOSE_DIR is '$recorded', not <ENVOY_IMAGE_TAG>:<max>-<count>-<digest>; not deploying $sha"
      return 1
    fi
  else
    baseline="$before"
    if ! env_file set ENVOY_IMAGE_SCHEMA "$previous:$baseline"; then
      log "could not record the schema version $previous runs against; not deploying $sha"
      return 1
    fi
  fi
  dump="$BACKUPS/pre-${sha:0:12}-$(date -u +%Y%m%dT%H%M%SZ).dump"
  # shellcheck disable=SC2016 # $DATABASE_URL expands in the container's shell, from its environment
  if ! pg_client 0 'pg_dump -Fc "$DATABASE_URL"' >"$dump"; then
    log "backup failed; not deploying $sha"
    rm -f "$dump"
    return 1
  fi
  prune_backups
  if ! compose_with_tag "$image_ref" 900 pull -q dispatch; then
    log "could not pull $sha; $previous still serves"
    return 1
  fi
  if ! compose_with_tag "$image_ref" 300 up -d --no-deps dispatch; then
    log "compose up failed for $sha"
    roll_back_or_stop "$sha" "$previous" "$baseline" "$dispatchPort"
    return 1
  fi
  if ! wait_for_health "$dispatchPort"; then
    log "deployed $sha but /healthz did not answer 200 with NATS connected within 90s"
    roll_back_or_stop "$sha" "$previous" "$baseline" "$dispatchPort"
    return 1
  fi
  redirect=$(oauth_redirect_uri "$origin" "$dispatchPort")
  expected="$origin/auth/callback"
  if [[ "$redirect" != "$expected" ]]; then
    log "deployed $sha but the OAuth redirect_uri is '$redirect', expected '$expected' - login would break"
    roll_back_or_stop "$sha" "$previous" "$baseline" "$dispatchPort"
    return 1
  fi
  if ! env_file set ENVOY_IMAGE_TAG "$image_ref"; then
    log "could not persist deployed reference $image_ref"
    roll_back_or_stop "$sha" "$previous" "$baseline" "$dispatchPort"
    return 1
  fi
  log "deployed $sha ($(jj -R "$REPO" log -r "$sha" --no-graph -T 'description.first_line()' | cut -c1-90)); login origin $origin verified; backup $dump"
}

run_once() {
  local image_ref sha deployed recorded values
  if image_ref=$(newest_published_main); then
    sha=${image_ref%@*}
    python3_ready "not deploying $sha" || return 1
    # A tag that cannot be read is refused by name, never taken for "no tag". The schema record
    # deploy compares comes from the same read of the env file, which no step before it writes.
    values=$(compose_values "could not read the deployed ENVOY_IMAGE_TAG; not deploying $sha" ENVOY_IMAGE_TAG ENVOY_IMAGE_SCHEMA) || return 1
    { IFS= read -r deployed && IFS= read -r recorded; } <<<"$values"
    deployed=${deployed#=}
    # An existing tag-only install of this revision stays a no-op. Once pinned, compare both
    # the revision and digest; only the exact same reference is a no-op.
    if [[ "$deployed" != "$image_ref" && "$deployed" != "$sha" ]]; then
      log "main has a newer published image: $image_ref (deployed $deployed)"
      deploy "$image_ref" "$deployed" "${recorded#=}"
    fi
  fi
}

# A staging file a killed deployer left holds the env file's secrets: remove it before anything else.
env_file sweep || log "could not remove a staging file a stopped deployer left in $COMPOSE_DIR"

if [[ "$once" == true ]]; then
  run_once
  exit 0
fi

if python3_ready "the deployer starts all the same"; then
  log "autodeploy started; deployed=$(deployed_tag "the deployer starts all the same" || printf 'unread')"
else
  log "autodeploy started"
fi
while true; do
  run_once
  sleep "$POLL"
done
