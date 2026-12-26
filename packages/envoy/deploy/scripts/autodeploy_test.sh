#!/usr/bin/env bash
set -euo pipefail
group_names=(env-spellings-1 env-spellings-2 env-reads env-writer-1 env-writer-2 rollback-1 rollback-2
  schema-key url-refused-1 url-refused-2 url-accepted latest-selector
  migrate-success migrate-failure migrate-deadline migrate-rollback migrate-safety)
if (($# == 1)) && [[ "$1" == --groups ]]; then
  printf '%s\n' "${group_names[@]}"
  exit 0
fi
group=
if (($# == 1)); then
  for listed in "${group_names[@]}"; do
    [[ "$1" != "$listed" ]] || group=$1
  done
fi
if [[ -z "$group" ]]; then
  {
    if (($# == 1)); then
      printf 'autodeploy_test: %s is no group of this test\n' "$1"
    else
      printf 'autodeploy_test: given %s arguments, where it takes one group\n' "$#"
    fi
    printf 'Run one group as autodeploy_test.sh <group>, <group> one of these (--groups prints them):\n'
    printf '  %s\n' "${group_names[@]}"
    printf 'and every group, from packages/envoy, as:\n'
    printf '  %s\n' "bash -c 'gs=\$(bash deploy/scripts/autodeploy_test.sh --groups) || exit 1; for g in \$gs; do bash deploy/scripts/autodeploy_test.sh \"\$g\" || exit 1; done'"
  } >&2
  exit 2
fi

root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
repo="$root/repo"
compose="$repo/packages/envoy/deploy/compose"
backups="$root/backups"
bin="$root/bin"
tools="$root/tools"
log="$root/compose.log"
argv="$root/argv.log"
schema="$root/schema"
mkdir -p "$compose" "$backups" "$bin" "$tools"
# shellcheck source=SCRIPTDIR/compose-2.12.2_test.sh
. "$(dirname "$0")/compose-2.12.2_test.sh"
docker_direct="$root/docker-direct"
make_test_compose "${DOCKER_COMPOSE_2_40_3:-}" 2.40.3 "$docker_direct"
locale_ctype="${AUTODEPLOY_TEST_LOCALE_CTYPE:?Bazel provides the test locale runfiles path}"
if [[ "$locale_ctype" != */C.utf8/LC_CTYPE || ! -r "${TEST_SRCDIR:?}/$locale_ctype" ]]; then
  printf 'autodeploy_test: %s does not name the declared locale input\n' "$locale_ctype" >&2
  exit 1
fi
export LOCPATH="$TEST_SRCDIR/${locale_ctype%/C.utf8/LC_CTYPE}"
cp "$(dirname "$0")/../compose/dispatch.compose.yml" "$compose/dispatch.compose.yml"
unset ENVOY_ACCOUNT_GOOGLE_AUDIENCE ENVOY_ACCOUNT_TOKEN_FILE DISPATCH_NATS_TOKEN_DIR DISPATCH_SERVER_URL DATABASE_URL \
  DISPATCH_AGENT_TOKEN NATS_URLS ENVOY_IMAGE_TAG AUTODEPLOY_TEST_UNSET MIGRATE_DEADLINE
password='s@cret-canary'
url_without_password='postgres://dispatch@db.test:5432/dispatch?sslmode=require'
psql_run="^psql .*$url_without_password\$"
schema_try='psql-sql select pg_try_advisory_lock(8150001)'
schema_read='psql-sql select version from schema_migrations order by version'
fresh_env() {
  clients_bounded
  cat >"$compose/.env" <<EOF
ENVOY_IMAGE_TAG=old-image
DATABASE_URL=${1:-postgres://dispatch:s%40cret-canary@db.test:5432/dispatch?sslmode=require}
DISPATCH_SERVER_URL=http://browser.test:8766
ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener
DISPATCH_AGENT_TOKEN=agent-token
NATS_URLS=nats://nats.test:4222
EOF
  seq 1 112 >"$schema"
  rm -f "$schema.up" "$schema.running" "$schema.candidate" "$schema.held" "$schema.key"
  touch "$schema.running"
  rm -f "$schema.serving" "$schema.migrate.name" "$schema.migrate.exists" "$schema.migrate.running" "$schema.migrate.deadline" "$schema.migrate.completed" "$schema.migrate.watchdog" "$schema.migrate.stdin"
  printf 'old-image\n' >"$schema.serving"
  : >"$schema.events"
  : >"$log"
  : >"$argv"
}

cat >"$bin/jj" <<'EOF'
#!/usr/bin/env bash
case "$*" in
  # Like jj's, this fetch writes to standard error when nothing changed, and names a failure there.
  *" git fetch"*)
    if [[ "${AUTODEPLOY_TEST_ORIGIN:-}" == fetch-failed ]]; then
      printf 'Error: fake fetch refused\n' >&2
      exit 1
    fi
    printf 'Nothing changed.\n' >&2
    ;;
  *" bookmark list "*) printf '%s' "${AUTODEPLOY_TEST_ORIGIN_TIP-1111111111111111111111111111111111111111}" ;;
  *'ancestors(commit_id("1111111111111111111111111111111111111111"), 30)'*) printf '%s\n' ${AUTODEPLOY_TEST_COMMITS:-new-image} ;;
  *'ancestors('*) printf 'unpinned-image\n' ;;
  *"description.first_line()"*) printf 'test deployment\n' ;;
esac
EOF
cat >"$bin/docker" <<'EOF'
#!/usr/bin/env bash
held_migration_commits() {
  # A migration the candidate held open commits once Compose stops or replaces the candidate, and
  # commits once however often Compose runs.
  if [[ -n "${AUTODEPLOY_TEST_MIGRATE_ON_STOP:-}" && -e "$AUTODEPLOY_TEST_SCHEMA.up" && ! -e "$AUTODEPLOY_TEST_SCHEMA.held" ]]; then
    printf '%s\n' "$AUTODEPLOY_TEST_MIGRATE_ON_STOP" >>"$AUTODEPLOY_TEST_SCHEMA"
    touch "$AUTODEPLOY_TEST_SCHEMA.held"
  fi
}
serving_image() {
  if [[ -e "$AUTODEPLOY_TEST_SCHEMA.serving" ]]; then
    cat "$AUTODEPLOY_TEST_SCHEMA.serving"
  else
    printf 'stopped\n'
  fi
}
# Both ways of reading an image are recorded, so a case can show the deployer read none.
if [[ -n "${AUTODEPLOY_TEST_MANIFEST_MARKER:-}" && ("$1" == buildx || "$1" == manifest) ]]; then
  printf '%s\n' "$*" >>"$AUTODEPLOY_TEST_MANIFEST_MARKER"
fi
case "$1" in
  buildx)
    if [[ $# != 6 || "$2 $3 $4" != 'imagetools inspect --format' ]]; then
      exit 1
    fi
    if [[ -n "${AUTODEPLOY_TEST_REGISTRY_LOG:-}" ]]; then
      printf 'inspect %s\n' "$6" >>"$AUTODEPLOY_TEST_REGISTRY_LOG"
    fi
    mf="${AUTODEPLOY_TEST_MANIFESTS:-}/${6##*:}"
    if [[ -z "${AUTODEPLOY_TEST_MANIFESTS:-}" || ! -f "$mf" ]]; then
      exit 1
    fi
    # Buildx's template can print the annotation alone (the regression control) or both fields.
    revision=$(jq -j '(.annotations // {})["org.opencontainers.image.revision"] |
      if . == null then "" elif type == "string" then . else error("invalid revision annotation") end' "$mf") || exit 1
    case "$5" in
      '{{index .Manifest.Annotations "org.opencontainers.image.revision"}}')
        printf '%s' "$revision"
        ;;
      '{{index .Manifest.Annotations "org.opencontainers.image.revision"}}@{{.Manifest.Digest}}')
        digest=$(jq -r '.digest // ""' "$mf") || exit 1
        printf '%s@%s' "$revision" "$digest"
        ;;
      '{{.Manifest'*)
        # Older Buildx emits its text report, not template values, for this prefix.
        digest=$(jq -r '.digest // ""' "$mf") || exit 1
        printf 'Name: %s\nMediaType: application/vnd.oci.image.index.v1+json\nDigest: %s\n\nManifests:\n' "$6" "$digest"
        ;;
      *) exit 1 ;;
    esac
    ;;
  manifest)
    # Serve manifests from $AUTODEPLOY_TEST_MANIFESTS/<tag> when that directory is set;
    # otherwise exit 0 with no output, as the old stub did.
    if [[ -n "${AUTODEPLOY_TEST_MANIFESTS:-}" ]]; then
      shift  # manifest
      shift  # inspect
      tag="${1##*:}"
      mf="$AUTODEPLOY_TEST_MANIFESTS/$tag"
      if [[ -f "$mf" ]]; then cat "$mf"; exit 0; fi
      exit 1
    fi
    exit 0
    ;;
  run)
    printf 'docker %s\n' "$*" >>"$AUTODEPLOY_TEST_ARGV"
    shift
    names=()
    while [[ "$1" == -* ]]; do
      case "$1" in
        --rm | --init) shift ;;
        --network) shift 2 ;;
        -e) names+=("$2"); shift 2 ;;
        *) printf 'unexpected docker run option: %s\n' "$1" >&2; exit 1 ;;
      esac
    done
    shift
    printf 'container %s\n' "$*" >>"$AUTODEPLOY_TEST_ARGV"
    container_env=(PATH="$AUTODEPLOY_TEST_TOOLS:/usr/bin:/bin")
    for name in "${names[@]}" ${!AUTODEPLOY_TEST_@}; do
      if [[ -n "${!name+set}" ]]; then
        container_env+=("$name=${!name}")
      fi
    done
    exec env -i "${container_env[@]}" "$@"
    ;;
  stop | rm)
    printf 'docker %s\n' "$*" >>"$AUTODEPLOY_TEST_ARGV"
    if [[ ! -e "$AUTODEPLOY_TEST_SCHEMA.migrate.name" ||
      "${!#}" != "$(<"$AUTODEPLOY_TEST_SCHEMA.migrate.name")" ]]; then
      printf 'unexpected one-off container: %s\n' "${!#}" >&2
      exit 1
    fi
    if [[ "${AUTODEPLOY_TEST_MIGRATE_CLEANUP_FAIL:-}" == 1 ||
      ! -e "$AUTODEPLOY_TEST_SCHEMA.migrate.exists" ]]; then
      exit 1
    fi
    printf 'migrate-%s %s\n' "$1" "${!#}" >>"$AUTODEPLOY_TEST_SCHEMA.events"
    rm -f "$AUTODEPLOY_TEST_SCHEMA.migrate.running"
    [[ "$1" != rm ]] || rm -f "$AUTODEPLOY_TEST_SCHEMA.migrate.exists"
    ;;
  ps)
    printf 'docker %s\n' "$*" >>"$AUTODEPLOY_TEST_ARGV"
    if [[ $# != 4 || "$2 $3" != '-q --filter' ||
      "$4" != "name=^/$(<"$AUTODEPLOY_TEST_SCHEMA.migrate.name")$" ]]; then
      printf 'unexpected migration container query: %s\n' "$*" >&2
      exit 1
    fi
    if [[ "${AUTODEPLOY_TEST_MIGRATE_PS_FAIL:-}" == 1 ]]; then
      printf 'Docker transport unavailable\n' >&2
      exit 1
    fi
    if [[ -e "$AUTODEPLOY_TEST_SCHEMA.migrate.running" ]]; then
      printf 'migration-container\n'
    fi
    ;;
  compose)
    # Compose's own reading of the file: the real binary, and no line of the compose log.
    # With AUTODEPLOY_TEST_ENV_READ_FAIL=1, a read of the env file's variables alone fails: the
    # deployer's reader document on standard input (`-f -`), or `config --environment`.
    if [[ "${AUTODEPLOY_TEST_ENV_READ_FAIL:-}" == 1 && (" $* " == *" -f - "* || " $* " == *" --environment "*) ]]; then
      printf 'the env read failed\n' >&2
      exit 1
    fi
    case "$*" in
      "compose version"* | *" config "*) exec "$AUTODEPLOY_TEST_REAL_DOCKER" "$@" ;;
    esac
    printf '%s\n' "$*" >>"$AUTODEPLOY_TEST_LOG"
    if [[ -n "${AUTODEPLOY_TEST_REGISTRY_LOG:-}" && (" $* " == *" pull "* || " $* " == *" run "* || " $* " == *" up "*) ]]; then
      if ! { [[ $# == 8 && "$6" == pull && "$7" == -q && "$8" == dispatch ]] ||
             [[ $# == 13 && "$6 $7 $8 $9 ${10}" == 'run --rm --no-deps -T --name' && "${12} ${13}" == 'dispatch migrate' ]] ||
             [[ $# == 9 && "$6" == up && "$7" == -d && "$8" == --no-deps && "$9" == dispatch ]]; }; then
        printf 'unexpected Dispatch pull, migrate or start: %s\n' "$*" >&2
        exit 1
      fi
      # Ask real Compose which image this command selects, then resolve that reference in the
      # fake registry: the mutable SHA tag and the promoted digest select different manifests.
      image_config=$("$AUTODEPLOY_TEST_REAL_DOCKER" "${@:1:5}" config --format json) || exit 1
      image=$(jq -er '.services.dispatch.image' <<<"$image_config") || exit 1
      case "$image" in
        *@*) selector=${image##*@} ;;
        *) selector=${image##*:} ;;
      esac
      resolved_digest=$(jq -er .digest "$AUTODEPLOY_TEST_MANIFESTS/$selector") || exit 1
      printf '%s %s -> %s\n' "$6" "$image" "$resolved_digest" >>"$AUTODEPLOY_TEST_REGISTRY_LOG"
    fi
    case "$*" in
      *" run "*)
        printf 'docker %s\n' "$*" >>"$AUTODEPLOY_TEST_ARGV"
        compose_args=("${@:1:5}")
        shift 6
        name=dispatch-test-dispatch-run-migrate
        remove=false
        while [[ "${1:-}" == -* ]]; do
          case "$1" in
            --rm) remove=true; shift ;;
            --no-deps | -T) shift ;;
            --name) name=$2; shift 2 ;;
            --name=*) name=${1#*=}; shift ;;
            *) printf 'unexpected Compose run option: %s\n' "$1" >&2; exit 1 ;;
          esac
        done
        if [[ "$*" != 'dispatch migrate' ]]; then
          printf 'unexpected Compose one-off command: %s\n' "$*" >&2
          exit 1
        fi
        image_config=$("$AUTODEPLOY_TEST_REAL_DOCKER" "${compose_args[@]}" config --format json) || exit 1
        image=$(jq -er '.services.dispatch.image' <<<"$image_config") || exit 1
        printf '%s\n' "$name" >"$AUTODEPLOY_TEST_SCHEMA.migrate.name"
        printf '%s\n' "${AUTODEPLOY_TEST_MIGRATE_DEADLINE_SECONDS:-none}" >"$AUTODEPLOY_TEST_SCHEMA.migrate.deadline"
        touch "$AUTODEPLOY_TEST_SCHEMA.migrate.exists" "$AUTODEPLOY_TEST_SCHEMA.migrate.running"
        printf 'migrate-start %s serving=%s\n' "$image" "$(serving_image)" >>"$AUTODEPLOY_TEST_SCHEMA.events"
        if IFS= read -r -t 1 _; then touch "$AUTODEPLOY_TEST_SCHEMA.migrate.stdin"; fi
        status=${AUTODEPLOY_TEST_MIGRATE_STATUS:-0}
        applied=${AUTODEPLOY_TEST_MIGRATE_TO:-}
        if [[ "${AUTODEPLOY_TEST_MIGRATE_TIMED_OUT:-}" == 1 ]] || ((status != 0)); then
          applied=${AUTODEPLOY_TEST_MIGRATE_PARTIAL_TO:-}
        fi
        if [[ -n "$applied" ]]; then
          printf '%s\n' "$applied" >>"$AUTODEPLOY_TEST_SCHEMA"
        fi
        if [[ "${AUTODEPLOY_TEST_MIGRATE_TIMED_OUT:-}" == 1 ]]; then
          printf 'migrate-timeout serving=%s\n' "$(serving_image)" >>"$AUTODEPLOY_TEST_SCHEMA.events"
          exit 0
        fi
        printf 'migrate-finish %s serving=%s\n' "$status" "$(serving_image)" >>"$AUTODEPLOY_TEST_SCHEMA.events"
        touch "$AUTODEPLOY_TEST_SCHEMA.migrate.completed"
        rm -f "$AUTODEPLOY_TEST_SCHEMA.migrate.running"
        if "$remove"; then
          rm -f "$AUTODEPLOY_TEST_SCHEMA.migrate.exists"
        fi
        exit "$status"
        ;;
      *" pull "*)
        if [[ "${AUTODEPLOY_TEST_PULL_FAIL:-}" == 1 ]]; then
          exit 1
        fi
        printf 'pull %s\n' "${ENVOY_IMAGE_TAG:-}" >>"$AUTODEPLOY_TEST_SCHEMA.events"
        ;;
      *" up "*)
        tag=${ENVOY_IMAGE_TAG:-}
        printf 'serving-up %s\n' "$tag" >>"$AUTODEPLOY_TEST_SCHEMA.events"
        printf '%s\n' "$tag" >"$AUTODEPLOY_TEST_SCHEMA.serving"
        if [[ "${tag%@*}" == new-image ]]; then
          touch "$AUTODEPLOY_TEST_SCHEMA.up" "$AUTODEPLOY_TEST_SCHEMA.candidate"
          if [[ -n "${AUTODEPLOY_TEST_CANDIDATE_MIGRATE_TO:-}" ]]; then
            printf '%s\n' "$AUTODEPLOY_TEST_CANDIDATE_MIGRATE_TO" >>"$AUTODEPLOY_TEST_SCHEMA"
          fi
        else
          held_migration_commits
          rm -f "$AUTODEPLOY_TEST_SCHEMA.candidate"
        fi
        touch "$AUTODEPLOY_TEST_SCHEMA.running"
        ;;
      *" stop "*)
        if [[ "${!#}" != dispatch ]]; then
          printf 'unexpected compose stop target: %s\n' "${!#}" >&2
          exit 1
        fi
        if [[ "${AUTODEPLOY_TEST_STOP_FAIL:-}" == 1 ]]; then
          exit 1
        fi
        held_migration_commits
        if [[ "${AUTODEPLOY_TEST_STOP_LEAVES_RUNNING:-}" != 1 ]]; then
          printf 'serving-stop %s\n' "$(serving_image)" >>"$AUTODEPLOY_TEST_SCHEMA.events"
          rm -f "$AUTODEPLOY_TEST_SCHEMA.serving"
          rm -f "$AUTODEPLOY_TEST_SCHEMA.running"
        fi
        ;;
      *" ps "*)
        if [[ -e "$AUTODEPLOY_TEST_SCHEMA.running" ]]; then
          printf 'candidate-container\n'
        fi
        ;;
    esac
    ;;
  *)
    printf 'unexpected docker invocation: %s\n' "$*" >&2
    exit 1
    ;;
esac
EOF
default_manifests="$root/default-manifests"
mkdir -p "$default_manifests"
default_digest=sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd
default_ref="new-image@$default_digest"
jq -n --arg d "$default_digest" '{digest:$d, mediaType:"application/vnd.oci.image.index.v1+json",
  annotations:{"org.opencontainers.image.revision":"new-image"}}' >"$default_manifests/latest"
export AUTODEPLOY_TEST_MANIFESTS="$default_manifests"

cat >"$bin/curl" <<'EOF'
#!/usr/bin/env bash
case "$*" in
  *"http://127.0.0.1:${AUTODEPLOY_TEST_PORT:-8766}/"*) ;;
  *) exit 7 ;;
esac
case "$*" in
  *"/healthz"*)
    printf 'health %s\n' "$(<"$AUTODEPLOY_TEST_SCHEMA.serving")" >>"$AUTODEPLOY_TEST_SCHEMA.events"
    nats=true
    if [[ -e "$AUTODEPLOY_TEST_SCHEMA.candidate" ]]; then
      nats="${AUTODEPLOY_TEST_CANDIDATE_NATS:-true}"
    fi
    printf '{"ok":true,"db":true,"nats":%s}' "$nats"
    ;;
  *"/auth/start"*)
    printf 'login %s\n' "$(<"$AUTODEPLOY_TEST_SCHEMA.serving")" >>"$AUTODEPLOY_TEST_SCHEMA.events"
    if [[ -n "${AUTODEPLOY_TEST_REDIRECT:-}" ]]; then
      printf 'https://github.com/login/oauth/authorize?redirect_uri=%s' \
        "$(python3 -c 'import sys, urllib.parse as u; print(u.quote(sys.argv[1], safe=""))' "$AUTODEPLOY_TEST_REDIRECT")"
    else
      printf 'https://github.com/login/oauth/authorize?redirect_uri=http%%3A%%2F%%2Fwrong.test%%3A8766%%2Fauth%%2Fcallback'
    fi
    ;;
esac
EOF
cat >"$bin/sleep" <<'EOF'
#!/usr/bin/env bash
if [[ "${AUTODEPLOY_TEST_SLEEP_REAL:-}" == 1 ]]; then
  exec /bin/sleep "$@"
fi
EOF
export AUTODEPLOY_TEST_REAL_TIMEOUT
AUTODEPLOY_TEST_REAL_TIMEOUT=$(command -v timeout)
cat >"$bin/timeout" <<'EOF'
#!/usr/bin/env bash
kill_after=()
if [[ "$1" == -k ]]; then kill_after=("$1" "$2"); shift 2; fi
duration=$1
shift
if [[ "$1 $2" == "docker run" ]]; then
  printf 'timeout %s %s\n' "$duration" "$*" >>"$AUTODEPLOY_TEST_ARGV"
fi
if [[ "${AUTODEPLOY_TEST_CONFIG_TIMEOUT:-}" == 1 && "$1 $2" == "docker compose" && " $* " == *" config "* ]]; then
  exit 124
fi
if [[ "$1 $2" == "docker compose" && " $* " == *" run "*" dispatch migrate "* ]]; then
  seconds=${duration%s}
  [[ "$seconds" =~ ^[0-9]+$ ]] || { printf 'unexpected migrate deadline: %s\n' "$duration" >&2; exit 2; }
  printf 'timeout-migrate %s %s\n' "$duration" "$*" >>"$AUTODEPLOY_TEST_ARGV"
  export AUTODEPLOY_TEST_MIGRATE_DEADLINE_SECONDS="$seconds"
  if [[ "${AUTODEPLOY_TEST_MIGRATE_IGNORE_TERM:-}" == 1 ]]; then
    AUTODEPLOY_TEST_MIGRATE_TIMED_OUT=1 "$@" || exit "$?"
    exec python3 - "$AUTODEPLOY_TEST_REAL_TIMEOUT" "${kill_after[@]}" "$duration" <<'PY'
import os
import signal
import subprocess
import sys
from pathlib import Path

command = [*sys.argv[1:], "bash", "-c", "trap '' TERM; while :; do /bin/sleep 1; done"]
process = subprocess.Popen(command, start_new_session=True)
try:
    status = process.wait(timeout=10)
except subprocess.TimeoutExpired:
    Path(os.environ["AUTODEPLOY_TEST_SCHEMA"] + ".migrate.watchdog").touch()
    status = 125
finally:
    try:
        os.killpg(process.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    process.wait()
sys.exit(128 - status if status < 0 else status)
PY
  fi
  if ((seconds > 0 && ${AUTODEPLOY_TEST_MIGRATE_SECONDS:-0} > seconds)); then
    AUTODEPLOY_TEST_MIGRATE_TIMED_OUT=1 "$@" || exit "$?"
    exit 124
  fi
fi
exec "$@"
EOF
real_python3=$(python3 -c 'import sys; print(sys.executable)')
cat >"$bin/python3" <<EOF
#!/usr/bin/env bash
if [[ "\${AUTODEPLOY_TEST_PYTHON_FAIL:-}" == 1 ]]; then
  cat >/dev/null
  exit 3
fi
exec "$real_python3" "\$@"
EOF
cat >"$bin/mv" <<'EOF'
#!/usr/bin/env bash
if [[ "${*: -1}" == */.env ]]; then
  source=${*: -2:1}
  printf 'mv-source %s %s\n' "$source" "$(stat -c %a "$source")" >>"$AUTODEPLOY_TEST_ARGV"
  if [[ "${AUTODEPLOY_TEST_ENV_MV_FAIL:-}" == 1 ]]; then
    exit 1
  fi
  if [[ "${AUTODEPLOY_TEST_KILL_AT_ENV_MV:-}" == 1 ]]; then
    kill -9 "$PPID"
    exit 137
  fi
  if [[ "${AUTODEPLOY_TEST_TERM_AT_ENV_MV:-}" == 1 ]]; then
    kill -TERM "$PPID"
    exit 1
  fi
fi
exec /bin/mv "$@"
EOF
cat >"$tools/libpq.sh" <<'EOF'
percent_decode() {
  local valid='^([^%]|%[0-9A-Fa-f]{2})*$'
  [[ "$2" =~ $valid ]] || return 1
  printf -v "$1" '%b' "${2//%/\\x}"
}
connection_password() {
  local url="${!#}"
  local rest="${url#*://}"
  local before_path="${rest%%/*}"
  local after_credentials="$rest"
  local userinfo query param key value
  libpq_password="${PGPASSWORD-}"
  if [[ "$before_path" == *@* ]]; then
    userinfo="${before_path%%@*}"
    after_credentials="${rest#*@}"
    if [[ "$userinfo" == *:* ]] && ! percent_decode libpq_password "${userinfo#*:}"; then
      printf '%s: error: invalid percent-encoded token: "%s"\n' "$1" "${userinfo#*:}" >&2
      return 2
    fi
  fi
  if [[ "$after_credentials" == *\?* ]]; then
    query="${after_credentials#*\?}"
    while [[ -n "$query" ]]; do
      param="${query%%&*}"
      if [[ "$query" == *\&* ]]; then query="${query#*&}"; else query=""; fi
      percent_decode key "${param%%=*}" && percent_decode value "${param#*=}" || return 2
      if [[ "$key" == password ]]; then
        libpq_password="$value"
      fi
    done
  fi
  if [[ "$libpq_password" != "$AUTODEPLOY_TEST_PASSWORD" ]]; then
    printf '%s: error: password authentication failed for user "dispatch"\n' "$1" >&2
    return 2
  fi
}
EOF
cat >"$tools/psql" <<'EOF'
#!/usr/bin/env bash
printf 'psql %s\n' "$*" >>"$AUTODEPLOY_TEST_ARGV"
# What a psql diagnostic quoting its own arguments would print. The deployer must not pass it on.
printf 'psql: PSQL-STDERR-CANARY %s\n' "$*" >&2
source "$AUTODEPLOY_TEST_TOOLS/libpq.sh"
connection_password psql "$@" || exit 2
if [[ "${AUTODEPLOY_TEST_SCHEMA_UNREADABLE:-}" == 1 ||
  ("${AUTODEPLOY_TEST_SCHEMA_UNREADABLE_AFTER_MIGRATE:-}" == 1 && -e "$AUTODEPLOY_TEST_SCHEMA.migrate.completed") ||
  ("${AUTODEPLOY_TEST_SCHEMA_UNREADABLE_AFTER_UP:-}" == 1 && -e "$AUTODEPLOY_TEST_SCHEMA.up") ]]; then
  exit 2
fi
# The migration advisory key, as the server holds it. $schema.key, holding a number above zero,
# stands for another session holding the key; every statement that reaches for it takes one off
# that number, so the key comes free after that many tries. The word `always` stands for a holder
# that never lets go of it inside the read's deadline, as a backend left building an index
# concurrently by a killed pod does. A try (pg_try_advisory_lock) refused the key answers f, and
# one that took it answers t. No fake can model the snapshot the read takes, so what this pins is
# which statements run, in which order, in the one run.
key_held() {
  local remaining
  [[ -s "$AUTODEPLOY_TEST_SCHEMA.key" ]] || return 1
  remaining=$(<"$AUTODEPLOY_TEST_SCHEMA.key")
  [[ "$remaining" == always ]] && return 0
  ((remaining > 0)) || return 1
  printf '%s\n' "$((remaining - 1))" >"$AUTODEPLOY_TEST_SCHEMA.key"
}
got=
sql_out=
# run_statement runs one statement of this session and leaves what it returns in sql_out, as psql
# does under ON_ERROR_STOP=1: a statement that errors ends the run, whatever was to follow it.
run_statement() {
  local stmt="${1%;}"
  stmt="${stmt% as got}"
  sql_out=
  printf 'psql-sql %s\n' "$stmt" >>"$AUTODEPLOY_TEST_ARGV"
  case "$stmt" in
    'set lock_timeout = 30000') ;;
    'select pg_try_advisory_lock(8150001)')
      if key_held; then got=f; else got=t; fi
      sql_out="$got"
      ;;
    'select version from schema_migrations order by version')
      if [[ -z "$got" ]]; then
        printf 'psql: read of schema_migrations outside the session that tried for the key: %s\n' "$stmt" >&2
        exit 3
      fi
      if [[ "$got" == f ]]; then
        # The read the deployer must never reach. Behind a key another session holds, a read can
        # fail: a first boot holds the key before schema_migrations is committed, and the
        # runner's widening ALTER TABLE makes the read wait out its lock_timeout. Under
        # ON_ERROR_STOP=1 that ends psql non-zero, and a deployer that ran the read whatever the
        # try answered would take that for a failed read rather than try the key again.
        printf 'psql: ERROR: canceling statement due to lock timeout\n' >&2
        exit 1
      fi
      # The versions as `order by version` returns them.
      sql_out=$(sort -n "$AUTODEPLOY_TEST_SCHEMA")
      ;;
    *)
      printf 'psql: unexpected statement: %s\n' "$stmt" >&2
      exit 3
      ;;
  esac
}
# The run's script: the deployer sends it on standard input with -f -, and a run without -f -
# fails here rather than passing unnoticed.
script=0
args=("$@")
i=0
while ((i < ${#args[@]})); do
  case "${args[i]}" in
    -f)
      [[ "${args[i + 1]}" == - ]] && script=1
      i=$((i + 2))
      ;;
    -v) i=$((i + 2)) ;;
    *) i=$((i + 1)) ;;
  esac
done
if ((script == 0)); then
  printf 'psql: this run sends no script on standard input (-f -): %s\n' "$*" >&2
  exit 3
fi
# psql reading a script: \gset keeps a statement's one value in a variable instead of printing
# it, \echo prints a variable, and what stands between \if and \endif runs only where the
# variable is true.
skip=0
while IFS= read -r line; do
  case "$line" in
    '') ;;
    '\echo :got') ((skip)) || printf '%s\n' "$got" ;;
    '\if :got') [[ "$got" == t ]] || skip=1 ;;
    '\endif') skip=0 ;;
    *'\gset')
      ((skip)) || run_statement "${line% \\gset}"
      ;;
    \\*)
      printf 'psql: unexpected backslash command: %s\n' "$line" >&2
      exit 3
      ;;
    *)
      if ((skip)); then continue; fi
      run_statement "$line"
      [[ -z "$sql_out" ]] || printf '%s\n' "$sql_out"
      ;;
  esac
done
exit 0
EOF
cat >"$tools/pg_dump" <<'EOF'
#!/usr/bin/env bash
printf 'pg_dump %s\n' "$*" >>"$AUTODEPLOY_TEST_ARGV"
source "$AUTODEPLOY_TEST_TOOLS/libpq.sh"
connection_password pg_dump "$@" || exit 1
printf 'backup'
EOF
chmod +x "$bin/jj" "$bin/docker" "$bin/curl" "$bin/sleep" "$bin/timeout" "$bin/python3" "$bin/mv" "$tools/psql" "$tools/pg_dump"
PATH="$bin:$PATH" python3 -c 'import sys' ||
  { printf 'autodeploy_test: the python3 stand-in cannot run the real python3 (%s)\n' "$real_python3" >&2; exit 1; }

run_deployer() {
  PATH="$bin:$PATH" AUTODEPLOY_TEST_LOG="$log" AUTODEPLOY_TEST_ARGV="$argv" AUTODEPLOY_TEST_SCHEMA="$schema" \
    AUTODEPLOY_TEST_TOOLS="$tools" AUTODEPLOY_TEST_PASSWORD="${test_password-$password}" REPO="$repo" COMPOSE_DIR="$compose" \
    AUTODEPLOY_TEST_REAL_DOCKER="${test_real_docker-$docker_direct}" \
    BACKUPS="${test_backups-$backups}" COMPOSE_PROJECT=dispatch-test IMAGE=example.test/dispatch \
    "$(dirname "$0")/autodeploy.sh" "$@" 2>&"${test_stderr_fd:-1}"
}
deploy_once() {
  run_deployer --once
}
output=
fail() {
  printf '%s\n' "$1" >&2
  printf -- '--- deployer output:\n%s\n--- compose:\n%s\n--- argv:\n%s\n' "$output" "$(<"$log")" "$(<"$argv")" >&2
  exit 1
}
no_secret() {
  if [[ "$output" == *cret-canary* || "$output" == *review-secret* || "$output" == *PSQL-STDERR-CANARY* ]] ||
    grep -q -e 'cret-canary' -e 'review-secret' "$argv"; then
    fail "$1: a password or psql's stderr reached the output or a process's arguments"
  fi
}
shown() ( LC_ALL=C; if [[ "$1" == *[![:print:]]* ]]; then printf %q "$1"; else printf %s "$1"; fi )
clients_bounded() {
  local bound
  [[ -e "$argv" ]] || return 0
  if [[ $(grep -c '^timeout [^ ]* docker run ' "$argv") -ne $(grep -c '^docker run ' "$argv") ]]; then
    fail 'deployer ran a database client container with no bound recorded'
  fi
  while IFS= read -r bound; do
    if ! [[ "$bound" =~ ^[0-9]+$ ]] || ((bound < 1)); then
      fail "deployer gave a try of the schema read a bound of $bound seconds: pg_client reads 0 as unbounded"
    fi
  done < <(grep '^timeout [^ ]* docker run .* sh -c psql ' "$argv" | awk '{print $2}')
}
schema_value() {
  local versions
  versions=$(sort -n "$schema")
  printf '%s-%s-%s\n' "$(printf '%s\n' "$versions" | tail -n1)" "$(printf '%s\n' "$versions" | wc -l)" \
    "$(printf '%s\n' "$versions" | sha256sum | cut -d' ' -f1)"
}

# shellcheck source=SCRIPTDIR/autodeploy_test_env.sh
. "$(dirname "$0")/autodeploy_test_env.sh"

url_locale_control() {
if ! LC_ALL=en_US.UTF-8 bash -c '[[ "ä" =~ ^[a-z]$ ]]' 2>/dev/null; then
  fail "the declared locale at $LOCPATH holds no en_US.UTF-8 data, so the URL loops would not test the locale"
fi
}

url_refused_rows() {
local first=$1 last=$2 row=67
for case in \
  'review-secret|postgres://dispatch:review-secret%oops@db.test:5432/dispatch' \
  's|postgres://dispatch:s%00cret-canary@db.test:5432/dispatch' \
  'x|postgres://dispatch:s%FFcret-canary@db.test:5432/dispatch' \
  's?cret-canary|postgres://dispatch:s?cret-canary@db.test:5432/dispatch?sslmode=require' \
  's/cret-canary|postgres://dispatch:s/cret-canary@db.test:5432/dispatch' \
  's|postgres://dispatch:s@cret-canary@db.test:5432/dispatch' \
  's cret-canary|postgres://dispatch:s cret-canary@db.test:5432/dispatch' \
  'pässwörd-cret-canary|postgres://dispatch:pässwörd-cret-canary@db.test:5432/dispatch' \
  $'x|postgres://dispatch:pw\xa9@cret-canary@db.test:5432/dispatch' \
  'review-secret|postgres://dispatch@db.test:5432/dispatch?sslmode=require&password=review-secret' \
  'review-secret|postgres://dispatch@db.test:5432/dispatch?sslpassword=review-secret' \
  'review-secret|postgres://dispatch@db.test:5432/dispatch?pass%77ord=review-secret' \
  'review-secret|postgres://dispatch@db.test:5432/dispatch?sslmode=require& password=review-secret' \
  'review-secret|postgres://dispatch@db.test:5432/dispatch?password =review-secret' \
  'review-secret|postgres://dispatch@db.test:5432/dispatch?sslmode=require&sslpassword =review-secret' \
  's@cret-canary|postgres://dispatch:s%40cret-canary@db.test:5432/dispatch?target_session_attrs=any' \
  'review-secret|postgres://dispatch@db.test:5432/dispatch?application_name=a@b&password=review-secret' \
  's@cret-canary|postgres://dispatch:s%40cret-canary@db.test:5432/dispatch?application_name=ｄｅｐｌｏｙ' \
  's@cret-canary|postgres://dispätch:s%40cret-canary@db.test:5432/dispatch' \
  'review-secret|postgres://dispatch@[::1?x]:5432,db.test:5432/dispatch?password=review-secret&sslmode=require' \
  's@cret-canary|postgres://dispatch:s%40cret-canary@[::1]:5432/dispatch' \
  's@cret-canary|postgres://dispatch:s%40cret-canary@db1.test:5432,db2.test:5432/dispatch' \
  's@cret-canary|postgres://dispatch:s%40cret-canary@%2Fvar%2Frun%2Fpostgresql/dispatch' \
  's@cret-canary|postgres://dispatch:s%40cret-canary@db..test:5432/dispatch' \
  's@cret-canary|postgres://dispatch:s%40cret-canary@-db.test:5432/dispatch' \
  's@cret-canary|postgres://dispatch:s%40cret-canary@db.test:0/dispatch' \
  's@cret-canary|postgres://dispatch:s%40cret-canary@db.test:65536/dispatch' \
  's@cret-canary|postgres://dispatch:s%40cret-canary@db.test:5²/dispatch' \
  's@cret-canary|postgres://dispatch:s%40cret-canary@db.test:5432/dis@patch' \
  'review-secret|host=db.test user=dispatch password=review-secret dbname=dispatch'; do
  row=$((row + 1))
  ((row >= first && row <= last)) || continue
  fresh_env "${case#*|}"
  if output=$(LC_ALL=en_US.UTF-8 test_password="${case%%|*}" deploy_once); then
    fail "deployer deployed with ${case#*|}"
  fi
  no_secret "${case#*|}"
  if [[ "$output" != *"DATABASE_URL"*"not deploying new-image"* ]] || [[ "$output" == *"${case#*|}"* ]] ||
    [[ -s "$log" || -s "$argv" ]]; then
    fail "deployer did not refuse ${case#*|} before running anything, without printing it"
  fi
  printf 'PASS: %s\n' "DATABASE_URL $(shown "${case#*|}") is refused before anything runs, and the refusal does not print it"
done
((row == 97)) || fail "url_refused_rows: the loop's cases are rows 68 to $row, and the url-refused groups run 68 to 97, so a case would run in no group"
}

group_rollback_1() {
for fault in fetch-failed no-unconflicted-bookmark; do
  fresh_env
  marker="$root/manifest-$fault"
  if [[ "$fault" == fetch-failed ]]; then
    tip=1111111111111111111111111111111111111111
    reason="could not fetch origin: Error: fake fetch refused"
  else
    tip=
    reason="origin's main bookmark has no single unconflicted tip"
  fi
  output=$(AUTODEPLOY_TEST_ORIGIN="$fault" AUTODEPLOY_TEST_ORIGIN_TIP="$tip" \
    AUTODEPLOY_TEST_MANIFEST_MARKER="$marker" test_stderr_fd=4 deploy_once 4>"$root/stderr-$fault") || true
  if [[ -e "$marker" || -s "$log" ]]; then
    fail "deployer looked for or started an image with origin state $fault"
  fi
  if [[ "$output" != *"$reason; not deploying"* || "$(<"$root/stderr-$fault")" == *"$reason"* ]]; then
    fail "deployer did not report on its standard output why origin state $fault stopped it; its standard error held: $(<"$root/stderr-$fault")"
  fi
  printf 'PASS: %s stops before any image inspection\n' "$fault"
done

fresh_env
if output=$(deploy_once); then
  fail 'deployer did not fail after the origin check rejected the deployment'
fi
no_secret 'the rollback'
if [[ $(<"$compose/.env") != *"ENVOY_IMAGE_TAG=old-image"* ]]; then
  fail 'deployer did not restore the previous image tag after the origin check failed'
fi
if ! compgen -G "$backups/pre-new-image-*.dump" >/dev/null; then
  fail 'deployer did not write the pre-deploy database backup'
fi
if [[ $(<"$log") != *" pull "*$'\n'*" run "*" dispatch migrate"$'\n'*" up "*$'\n'*" stop dispatch"$'\n'*" ps "*$'\n'*" up "* ]] || [[ $(wc -l <"$log") -ne 6 ]]; then
  fail 'deployer did not pull, migrate, deploy, stop, confirm the stop, and roll back after the origin check failed'
fi
if [[ "$output" != *"rolling back to old-image"* ]]; then
  fail 'deployer did not report the redirect-uri rollback'
fi
if [[ $(<"$compose/.env") != *"ENVOY_IMAGE_SCHEMA=old-image:$(schema_value)"* ]]; then
  fail 'deployer did not record the set of migrations old-image runs against'
fi
if [[ $(grep -c "^pg_dump -Fc $url_without_password\$" "$argv") -ne 1 ]] ||
  [[ $(grep -c "$psql_run" "$argv") -ne 3 ]] || [[ $(grep -cF "$schema_try" "$argv") -ne 3 ]] ||
  [[ $(grep -cF "$schema_read" "$argv") -ne 3 ]]; then
  fail 'deployer did not run pg_dump once and psql three times (before migrate, after migrate and after the stop) on the URL without its password, each run the try for the runner key and then the read'
fi
if [[ $(grep -c '^docker run ' "$argv") -ne 4 || $(grep -c '^docker run --init ' "$argv") -ne 4 ]]; then
  fail 'deployer ran a database client container without --init, which a timeout could not stop'
fi
if [[ "$output" == *"Nothing changed."* ]]; then
  fail "deployer printed what jj's fetch wrote on a fetch that succeeded"
fi
printf 'PASS: %s\n' 'a deploy that fails its origin check stops the candidate, confirms the stop, reads the schema, backs up once and rolls back, with no password in any output or argument and nothing of a fetch that succeeded'

fresh_env
if output=$(AUTODEPLOY_TEST_CANDIDATE_NATS=false deploy_once); then
  fail 'deployer kept an image whose NATS connection failed'
fi
if [[ "$output" != *"did not answer 200 with NATS connected"*"rolling back to old-image"* ]] ||
  [[ "$output" == *"OAuth redirect_uri"* ]] || [[ $(<"$compose/.env") != *"ENVOY_IMAGE_TAG=old-image"* ]]; then
  fail 'deployer did not roll back an image whose /healthz reported nats false'
fi
printf 'PASS: %s\n' 'an image whose NATS connection fails (nats false) fails the health check and is rolled back'
fresh_env
if output=$(AUTODEPLOY_TEST_CANDIDATE_NATS=null deploy_once); then
  fail 'deployer did not fail after the origin check rejected the deployment with NATS turned off'
fi
if [[ "$output" != *"OAuth redirect_uri"*"rolling back to old-image"* ]] || [[ "$output" == *"NATS connected"* ]]; then
  fail 'deployer did not pass the health check of an image with NATS turned off (nats null)'
fi
printf 'PASS: %s\n' 'an image with NATS turned off (nats null) passes the health check and goes on to the origin check'

fresh_env
if output=$(AUTODEPLOY_TEST_CANDIDATE_MIGRATE_TO=113 deploy_once); then
  fail 'deployer did not fail after a deploy that moved the schema failed its origin check'
fi
no_secret 'the refusal'
if [[ "$output" != *"refusing to roll back to old-image"*"schema 112 (112 applied)"*"113 (113 applied)"*"forward recovery is required"* ]]; then
  fail 'deployer did not refuse the rollback naming both schema versions'
fi
if [[ $(grep -c ' up ' "$log") -ne 1 || $(grep -c ' stop dispatch' "$log") -ne 1 ]]; then
  fail 'deployer did not deploy once and stop the new image once, without rolling back'
fi
if [[ $(<"$compose/.env") != *"ENVOY_IMAGE_TAG=old-image"* ]]; then
  fail 'deployer persisted the failed image tag after refusing its rollback'
fi
printf 'PASS: %s\n' 'a failed deploy that moved the schema refuses the rollback, naming both schema versions, and stops the new image once'

: >"$log"
if output=$(deploy_once); then
  fail 'deployer did not fail on the retry of an image whose rollback it refused'
fi
no_secret 'the retry'
if [[ "$output" != *"refusing to roll back to old-image"*"schema 112 (112 applied)"*"113 (113 applied)"* ]] || [[ $(grep -c ' up ' "$log") -ne 1 ]]; then
  fail 'deployer rolled back to old-image against schema 113 on the retry'
fi
printf 'PASS: %s\n' 'the retry of an image whose rollback was refused is refused again against schema 113'
}

group_rollback_2() {
fresh_env
if output=$(AUTODEPLOY_TEST_MIGRATE_ON_STOP=113 deploy_once); then
  fail 'deployer did not fail when the failed image migrated as it stopped'
fi
no_secret 'the migration committing as the image stops'
if [[ "$output" != *"refusing to roll back to old-image"*"schema 112 (112 applied)"*"113 (113 applied)"* ]] || [[ $(grep -c ' up ' "$log") -ne 1 ]] ||
  [[ $(schema_value) != 113-113-* ]]; then
  fail 'deployer rolled back to old-image while the failed image held a migration open'
fi
printf 'PASS: %s\n' 'a migration that commits as the failed image stops is read after the stop, and the rollback is refused'

fresh_env
printf '%s\n' 20260115123000 >>"$schema"
if output=$(AUTODEPLOY_TEST_CANDIDATE_MIGRATE_TO=113 deploy_once); then
  fail 'deployer did not fail after a deploy that applied an out-of-order migration failed its origin check'
fi
no_secret 'the out-of-order refusal'
if [[ "$output" != *"refusing to roll back to old-image"*"schema 20260115123000 (113 applied)"*"20260115123000 (114 applied)"*"forward recovery is required"* ]]; then
  fail 'deployer did not refuse the rollback after a migration applied below the highest one left max(version) where it was'
fi
if [[ $(grep -c ' up ' "$log") -ne 1 || $(<"$compose/.env") != *"ENVOY_IMAGE_TAG=old-image"* ]]; then
  fail 'deployer started old-image against a schema holding a migration old-image never ran'
fi
printf 'PASS: %s\n' 'an out-of-order migration that leaves max(version) where it was still refuses the rollback'

fresh_env
printf 'ENVOY_IMAGE_SCHEMA=old-image:112\n' >>"$compose/.env"
if output=$(AUTODEPLOY_TEST_CANDIDATE_MIGRATE_TO=113 deploy_once); then
  fail 'deployer did not fail on an old-form record after a deploy that moved the schema failed'
fi
no_secret 'the old-form record'
if [[ "$output" != *"refusing to roll back to old-image"*"schema 112"*"113 (113 applied)"*"forward recovery is required"* ]] ||
  [[ $(<"$compose/.env") != *"ENVOY_IMAGE_SCHEMA=old-image:112"* ]]; then
  fail 'deployer did not refuse the rollback against an old-form ENVOY_IMAGE_SCHEMA record, or rewrote it'
fi
printf 'PASS: %s\n' 'an old-form schema record whose max moved refuses the rollback and is left as it is'
fresh_env
printf 'ENVOY_IMAGE_SCHEMA=old-image:112\n' >>"$compose/.env"
if output=$(deploy_once); then
  fail 'deployer did not fail after the origin check rejected the deployment on an old-form record'
fi
no_secret 'the old-form record with the schema unmoved'
if [[ "$output" != *"rolling back to old-image"* ]] || [[ $(<"$compose/.env") != *"ENVOY_IMAGE_TAG=old-image"* ]]; then
  fail 'deployer did not roll back on an old-form record with the schema where old-image left it'
fi
printf 'PASS: %s\n' 'an old-form schema record with the schema where old-image left it rolls back'

for stop in AUTODEPLOY_TEST_STOP_FAIL AUTODEPLOY_TEST_STOP_LEAVES_RUNNING; do
  fresh_env
  if output=$(export "$stop=1" && deploy_once); then
    fail "deployer did not fail when $stop"
  fi
  no_secret "the refused stop ($stop)"
  if [[ "$output" != *"refusing to roll back to old-image"* ]] || [[ $(grep -c ' up ' "$log") -ne 1 ]]; then
    fail "deployer rolled back without a confirmed stop ($stop)"
  fi
  printf 'PASS: %s\n' "a stop that does not confirm the candidate stopped refuses the rollback ($stop)"
done

fresh_env
if output=$(AUTODEPLOY_TEST_SCHEMA_UNREADABLE_AFTER_UP=1 deploy_once); then
  fail 'deployer did not fail when it could not read the schema version after a failed deploy'
fi
no_secret 'the unreadable schema'
if [[ "$output" != *"could not read the schema version"*"status 2"*"refusing to roll back to old-image"* ]] ||
  [[ $(grep -c ' up ' "$log") -ne 1 ]]; then
  fail 'deployer rolled back without knowing the schema version'
fi
printf 'PASS: %s\n' 'a schema version unreadable after a failed deploy refuses the rollback'

fresh_env
if output=$(AUTODEPLOY_TEST_SCHEMA_UNREADABLE=1 deploy_once); then
  fail 'deployer deployed without reading the schema version first'
fi
no_secret 'the unreadable schema before the deploy'
if [[ "$output" != *"could not read the schema version"*"not deploying new-image"* ]] || [[ -s "$log" ]]; then
  fail 'deployer did not stop before deploying when the schema version was unreadable'
fi
printf 'PASS: %s\n' 'a schema version unreadable before a deploy stops it before anything changes'
}

group_schema_key() {
fresh_env
printf '2\n' >"$schema.key"
if output=$(deploy_once); then
  fail 'deployer did not fail after the origin check rejected the deployment behind a held key'
fi
no_secret 'the held migration key'
if [[ $(grep -cF "$schema_read" "$argv") -ne 3 ]] || [[ "$output" == *"could not read the schema version"* ]]; then
  fail 'deployer read the applied set while another session held the migration key, so a failing read ended its poll'
fi
if [[ $(<"$schema.key") -ne 0 ]]; then
  fail 'deployer did not try the held migration key more than once'
fi
if [[ $(grep -c "$psql_run" "$argv") -ne 5 ]] || [[ $(grep -cF "$schema_try" "$argv") -ne 5 ]] ||
  [[ "$output" != *"rolling back to old-image"* ]] ||
  [[ "$output" == *"refusing to roll back"* ]] || [[ $(<"$compose/.env") != *"ENVOY_IMAGE_SCHEMA=old-image:$(schema_value)"* ]]; then
  fail 'deployer did not poll the held migration key and deploy once it came free'
fi
if grep -qF 'select pg_advisory_lock(' "$argv"; then
  fail 'deployer waited on the migration key in a blocking statement, which deadlocks the migration runner'
fi
printf 'PASS: %s\n' 'a migration key held against two tries is tried again, never read behind, and taken on the third try'

fresh_env
printf 'always\n' >"$schema.key"
if output=$(deploy_once); then
  fail 'deployer deployed without reading the schema version behind a key no session released'
fi
no_secret 'the migration key held past the deadline'
if [[ $(grep -cF "$schema_try" "$argv") -ne 60 ]] || [[ $(grep -c "$psql_run" "$argv") -ne 60 ]]; then
  fail 'deployer did not poll the migration key through its deadline before giving up'
fi
if grep -qF "$schema_read" "$argv"; then
  fail 'deployer read the applied set while another session held the migration key'
fi
if [[ "$output" != *"could not read the schema version"*"not deploying new-image"* ]]; then
  fail 'deployer did not report the unreadable schema version behind the held key and stop'
fi
if [[ -s "$log" ]] || grep -q '^pg_dump ' "$argv" ||
  [[ $(<"$compose/.env") != *"ENVOY_IMAGE_TAG=old-image"* ]]; then
  fail 'deployer deployed, or backed up for a deploy, behind a migration key it could not take'
fi
printf 'PASS: %s\n' 'a migration key no session lets go of is tried 60 times, never read behind, and the deploy is refused before anything runs'

fresh_env
printf 'always\n' >"$schema.key"
if output=$(SCHEMA_READ_DEADLINE=3 AUTODEPLOY_TEST_SLEEP_REAL=1 deploy_once); then
  fail 'deployer deployed behind a key no session released under a three-second deadline'
fi
no_secret 'the poll its deadline ended'
tries=$(grep -cF "$schema_try" "$argv" || true)
if ((tries < 2 || tries >= 10)); then
  fail "deployer made $tries tries for the migration key under a three-second deadline, a real second apart: the count of tries ended its poll, not the deadline"
fi
if grep -qF "$schema_read" "$argv"; then
  fail 'deployer read the applied set while another session held the migration key'
fi
if [[ "$output" != *"could not read the schema version"*"not deploying new-image"* ]] || [[ -s "$log" ]]; then
  fail 'deployer did not report the unreadable schema version and stop once its deadline had passed'
fi
bounds=$(grep -o '^timeout [0-9]* docker run ' "$argv" | awk '{print $2}' || true)
if [[ -z "$bounds" ]]; then
  fail 'no container run of the schema read recorded the bound it was given'
fi
if [[ $(printf '%s\n' "$bounds" | wc -l) -ne $(grep -cF "$schema_try" "$argv") ]]; then
  fail 'the bounds recorded are not one for each try for the migration key'
fi
while IFS= read -r bound; do
  if ((bound < 1 || bound > 3)); then
    fail "a try for the migration key was given $bound seconds under a three-second deadline: 0 is unbounded to pg_client, and anything past the deadline is a fresh timeout that outlives it"
  fi
done <<<"$bounds"
printf 'PASS: %s\n' 'under a three-second deadline with a real second between tries, the deadline ends the poll and each try is bounded by what the deadline leaves'
fresh_env
if output=$(deploy_once); then
  fail 'deployer did not fail after the origin check rejected the deployment it read the schema for'
fi
first=$(grep -o '^timeout [0-9]* docker run ' "$argv" | awk 'NR == 1 {print $2}' || true)
if ((first < 1 || first > 60)); then
  fail "the first try for the migration key was given $first seconds, not the minute the default deadline leaves it"
fi
printf 'PASS: %s\n' 'against a free key the first try gets at most the minute the default deadline leaves'

cat >"$root/clock.sh" <<'EOF'
unset BASH_ENV SECONDS
autodeploy_test_clock=0
set -o functrace
trap '[[ "$BASH_COMMAND" != *SECONDS* ]] || SECONDS=$((autodeploy_test_clock++))' DEBUG
EOF
fresh_env
printf 'always\n' >"$schema.key"
if output=$(SCHEMA_READ_DEADLINE=4 BASH_ENV="$root/clock.sh" deploy_once); then
  fail 'deployer deployed behind a key no session released under a four-second deadline'
fi
no_secret 'the clock that moves at each read'
bounds=$(grep -o '^timeout [0-9]* docker run ' "$argv" | awk '{print $2}' || true)
if [[ -z "$bounds" ]]; then
  fail 'no container run of the schema read recorded the bound it was given'
fi
while IFS= read -r bound; do
  if ((bound < 1)); then
    fail "a try for the migration key was given $bound seconds: the clock reached the deadline between the deadline test and the bound, and pg_client reads 0 as unbounded"
  fi
done <<<"$bounds"
if [[ "${bounds//$'\n'/ }" != '3 2 1' ]] || [[ $(grep -cF "$schema_try" "$argv") -ne 3 ]]; then
  fail "the tries for the migration key were given ${bounds//$'\n'/ } seconds, not 3 2 1: each try gets what the deadline leaves at its own clock reading, and second 4 ends the poll"
fi
if grep -qF "$schema_read" "$argv"; then
  fail 'deployer read the applied set while another session held the migration key'
fi
if [[ "$output" != *"could not read the schema version (status 1); not deploying new-image"* ]] || [[ -s "$log" ]]; then
  fail 'deployer did not give up on the schema read (status 1) and stop once the moving clock reached the deadline'
fi
printf 'PASS: %s\n' 'a try reads the clock once: under a four-second deadline the tries get 3, 2 and 1 seconds'
}

group_url_refused_1() {
url_locale_control
url_refused_rows 68 81
}

group_url_refused_2() {
url_locale_control
url_refused_rows 82 97
}

group_url_accepted() {
url_locale_control
for case in \
  's@cret-canary|postgres://dispatch:s%40cret-canary@db.test:5432/dispatch?sslmode=require&connect_timeout=10&application_name=dispatch-deploy|postgres://dispatch@db.test:5432/dispatch?sslmode=require&connect_timeout=10&application_name=dispatch-deploy' \
  'Az09._~-:/?#[] @|postgresql://dispatch.ro:Az09._~-%3A%2F%3F%23%5B%5D%20%40@db-1.internal.example/dispatch_prod|postgresql://dispatch.ro@db-1.internal.example/dispatch_prod' \
  'süß-canary|postgres://dispatch:s%C3%BC%C3%9F-canary@10.0.0.7:65535/dispatch|postgres://dispatch@10.0.0.7:65535/dispatch' \
  '|postgres://dispatch@db.test/dispatch|postgres://dispatch@db.test/dispatch'; do
  IFS='|' read -r case_password case_url case_client_url <<<"$case"
  fresh_env "$case_url"
  if output=$(LC_ALL=en_US.UTF-8 test_password="$case_password" deploy_once); then
    fail "deployer did not reach the origin check with $case_url"
  fi
  no_secret "$case_url"
  if [[ "$output" != *"rolling back to old-image"* ]] ||
    ! awk -v url="$case_client_url" '($1 == "psql" || $1 == "pg_dump") { seen = 1; if ($NF != url) bad = 1 } END { exit bad || !seen }' "$argv" ||
    { [[ -n "$case_password" ]] && grep -qF -- "$case_password" "$argv"; }; then
    fail "deployer did not hand the clients $case_client_url, with the password as PGPASSWORD alone"
  fi
  printf 'PASS: %s\n' "DATABASE_URL $case_url reaches the origin check, and each client gets $case_client_url with the password as PGPASSWORD alone"
done

fresh_env
# shellcheck disable=SC2016
with_line DISPATCH_SERVER_URL 'DISPATCH_SERVER_URL=http://browser.test:8766/x$$y'
output=$(deploy_once) || true
[[ "$output" == *"expected 'http://browser.test:8766/x\$y/auth/callback'"* ]] ||
  fail 'deployer did not read a $ in DISPATCH_SERVER_URL as Compose gives it to the container'
printf 'PASS: %s\n' "a \$\$ in DISPATCH_SERVER_URL is read as one \$, as Compose gives it to the container"

fresh_env
for _ in 1 2; do
  if output=$(AUTODEPLOY_TEST_PULL_FAIL=1 deploy_once); then
    fail 'deployer did not fail when the image pull failed'
  fi
done
no_secret 'the failed pull'
if [[ $(grep -c ' pull ' "$log") -ne 2 || $(wc -l <"$log") -ne 2 ]]; then
  fail 'deployer did not retry the failed image pull on the next --once pass, or touched the running service'
fi
if [[ $(<"$compose/.env") != *"ENVOY_IMAGE_TAG=old-image"* ]]; then
  fail 'deployer persisted the failed image tag after a pull failure'
fi
printf 'PASS: %s\n' 'a failed pull changes nothing, and the next --once pass tries the pull again'
}

latest_refused() {
  local case_name=$1 diagnostic=$2
  fresh_env
  output=$(test_stderr_fd=2 deploy_once 2>"$root/latest.stderr") ||
    fail "$case_name: deployer exited $?"
  if [[ -s "$log" || -s "$argv" ]] || ! grep -qx 'ENVOY_IMAGE_TAG=old-image' "$compose/.env"; then
    fail "$case_name: deployment attempted"
  fi
  [[ ! -s "$root/latest.stderr" ]] ||
    fail "$case_name: unexpected stderr: $(<"$root/latest.stderr")"
  [[ "${output#* }" == "$diagnostic" ]] ||
    fail "$case_name: expected only '$diagnostic' on stdout"
  printf 'PASS: %s leaves the deployed tag unchanged and logs on stdout\n' "$case_name"
}

group_latest_selector() {
manifests="$root/manifests"
mkdir -p "$manifests"
export AUTODEPLOY_TEST_MANIFESTS="$manifests"
export AUTODEPLOY_TEST_COMMITS="newer-image new-image"

promoted_digest=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
candidate_digest=sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
printf '%s\n' '{"digest":"sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"}' >"$manifests/newer-image"
jq -n --arg d "$candidate_digest" '{digest:$d}' >"$manifests/new-image"
jq -n --arg d "$promoted_digest" '{digest:$d, mediaType:"application/vnd.oci.image.index.v1+json",
  annotations:{"org.opencontainers.image.revision":"new-image"}}' >"$manifests/latest"
cp "$manifests/latest" "$manifests/$promoted_digest"
registry_log="$root/registry.log"

fresh_env
output=$(AUTODEPLOY_TEST_REGISTRY_LOG="$registry_log" AUTODEPLOY_TEST_REDIRECT=http://browser.test:8766/auth/callback deploy_once) ||
  fail "deployer exited $? for a readable latest; registry requests: $(<"$registry_log")"
promoted_image="ghcr.io/cybermonklabs/legion/envoy:new-image@$promoted_digest"
expected=$(printf 'inspect example.test/dispatch:latest\npull %s -> %s\nrun %s -> %s\nup %s -> %s' \
  "$promoted_image" "$promoted_digest" "$promoted_image" "$promoted_digest" "$promoted_image" "$promoted_digest")
[[ $(<"$registry_log") == "$expected" ]] ||
  fail "expected one latest inspection and pull/migrate/up of $promoted_image; registry requests: $(<"$registry_log")"
if [[ "$output" == *"deployed new-image ("* ]]; then
  printf 'PASS: %s\n' 'deployer selects the commit latest names (new-image), not the newest published (newer-image)'
else
  fail "deployer did not deploy new-image; output: $output"
fi
[[ $(compose_dispatch_image) == "$promoted_image" ]] ||
  fail 'Compose did not select the exact promoted image from the persisted reference'
printf 'PASS: pull, migrate, up, and Compose reading the persisted ref select %s\n' "$promoted_image"
if [[ "$output" == *"newer-image"* ]]; then
  fail "deployer mentioned newer-image, which it should never consider"
fi
printf 'PASS: %s\n' 'deployer did not consider the newer published commit'

: >"$registry_log"
: >"$log"
: >"$argv"
output=$(AUTODEPLOY_TEST_REGISTRY_LOG="$registry_log" deploy_once) ||
  fail "deployer exited $? when already serving the promoted image"
[[ $(<"$registry_log") == 'inspect example.test/dispatch:latest' && ! -s "$log" && ! -s "$argv" ]] ||
  fail 'the same promoted image was not a no-op'
printf 'PASS: the persisted promotion is not deployed again\n'

fresh_env
with_line ENVOY_IMAGE_TAG 'ENVOY_IMAGE_TAG=new-image'
[[ $(compose_dispatch_image) == ghcr.io/cybermonklabs/legion/envoy:new-image ]] ||
  fail 'Compose did not select the operator-supplied ordinary tag'
output=$(deploy_once) || fail "deployer exited $? for a matching legacy tag"
if [[ -s "$log" || -s "$argv" ]] || ! grep -qx 'ENVOY_IMAGE_TAG=new-image' "$compose/.env"; then
  fail 'a deployed tag already matching the promoted revision was not a no-op'
fi
printf 'PASS: an ordinary deployed tag matching the promoted revision is left as-is\n'

fresh_env
with_line ENVOY_IMAGE_TAG "ENVOY_IMAGE_TAG=new-image@$candidate_digest"
: >"$registry_log"
output=$(AUTODEPLOY_TEST_REGISTRY_LOG="$registry_log" AUTODEPLOY_TEST_REDIRECT=http://browser.test:8766/auth/callback deploy_once) ||
  fail "deployer exited $? with the same revision but a different digest"
[[ $(<"$registry_log") == "$expected" && $(compose_dispatch_image) == "$promoted_image" ]] ||
  fail 'deployer did not replace the different digest for the same revision'
printf 'PASS: the same revision with a different pinned digest is replaced by the promoted image\n'

previous_digest=sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc
previous_ref="old-image@$previous_digest"
previous_image="ghcr.io/cybermonklabs/legion/envoy:$previous_ref"
jq -n --arg d "$previous_digest" '{digest:$d}' >"$manifests/$previous_digest"
cp "$manifests/new-image" "$manifests/old-image"
fresh_env
with_line ENVOY_IMAGE_TAG "ENVOY_IMAGE_TAG=$previous_ref"
baseline="$previous_ref:$(schema_value)"
: >"$registry_log"
if output=$(AUTODEPLOY_TEST_REGISTRY_LOG="$registry_log" deploy_once); then
  fail 'deployer did not fail after the origin check rejected the promotion'
fi
[[ $(<"$registry_log") == "$expected"$'\n'"up $previous_image -> $previous_digest" ]] ||
  fail "rollback did not use the last healthy reference; registry requests: $(<"$registry_log")"
[[ $(compose_dispatch_image) == "$previous_image" &&
   $(compose_resolves ENVOY_IMAGE_SCHEMA) == "$baseline" ]] ||
  fail 'rollback did not preserve the last healthy reference or record its schema'
printf 'PASS: failed promotion restarts the persisted previous digest, not its mutable tag\n'

if output=$(AUTODEPLOY_TEST_CANDIDATE_MIGRATE_TO=113 deploy_once); then
  fail 'deployer kept a failed image that changed the schema'
fi
if output=$(deploy_once); then
  fail 'deployer kept the failed image on retry'
fi
[[ "$output" == *"refusing to roll back to $previous_ref"*"schema 112 (112 applied)"*"113 (113 applied)"* &&
   $(compose_resolves ENVOY_IMAGE_SCHEMA) == "$baseline" ]] ||
  fail 'retry did not retain the previous digest-qualified schema record'
printf 'PASS: a retry after a schema change keeps the digest-qualified schema baseline and refuses rollback\n'

jq '.annotations["org.opencontainers.image.revision"] = "off-main"' \
  "$manifests/$promoted_digest" >"$manifests/latest"
latest_refused 'revision outside the selected main history' 'latest image revision does not match any of the last 30 main commits'

jq 'del(.digest)' "$manifests/$promoted_digest" >"$manifests/latest"
latest_refused 'missing latest manifest digest' 'latest image has no valid sha256 manifest digest'

jq '.digest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaag"' \
  "$manifests/$promoted_digest" >"$manifests/latest"
latest_refused 'malformed latest manifest digest' 'latest image has no valid sha256 manifest digest'

rm -f "$manifests/latest"
latest_refused 'missing latest' 'could not read latest image'

printf '%s\n' '{' >"$manifests/latest"
latest_refused 'malformed latest index' 'could not read latest image'

printf '%s\n' '{}' >"$manifests/latest"
latest_refused 'missing annotations' 'latest image has no readable revision annotation'

printf '%s\n' '{"annotations":null}' >"$manifests/latest"
latest_refused 'null annotations' 'latest image has no readable revision annotation'

printf '%s\n' '{"annotations":{"org.opencontainers.image.revision":null}}' >"$manifests/latest"
latest_refused 'null revision' 'latest image has no readable revision annotation'

printf '%s\n' '{"annotations":{"org.opencontainers.image.revision":123}}' >"$manifests/latest"
latest_refused 'non-string revision' 'could not read latest image'

export AUTODEPLOY_TEST_MANIFESTS="$default_manifests"
unset AUTODEPLOY_TEST_COMMITS
}

group_migrate_success() {
local configured elapsed deadline events
local image="ghcr.io/cybermonklabs/legion/envoy:$default_ref"
for configured in default 600; do
  fresh_env
  if [[ "$configured" == default ]]; then
    elapsed=480
    deadline=1800
  else
    elapsed=600
    deadline=600
  fi
  output=$(
    [[ "$configured" == default ]] || export MIGRATE_DEADLINE="$configured"
    AUTODEPLOY_TEST_MIGRATE_SECONDS="$elapsed" AUTODEPLOY_TEST_MIGRATE_TO=113 \
      AUTODEPLOY_TEST_REDIRECT=http://browser.test:8766/auth/callback deploy_once <<<'operator input'
  ) || fail "$configured deadline: deployer rejected a successful ${elapsed}s migration"
  events=$(<"$schema.events")
  [[ "$events" == "pull $default_ref"$'\n'"migrate-start $image serving=old-image"$'\n'"migrate-finish 0 serving=old-image"$'\n'*"serving-up $default_ref"$'\n'"health $default_ref"$'\n'"login $default_ref" &&
    "$events" != *serving-stop* && $(grep -c '^serving-up ' "$schema.events") == 1 ]] ||
    fail "$configured deadline: candidate replaced the base without a completed one-off migration, or the base stopped while it ran; events: $events"
  [[ -e "$schema.migrate.deadline" && "$(<"$schema.migrate.deadline")" == "$deadline" ]] ||
    fail "$configured deadline: migrate did not receive its ${deadline}s deadline"
  [[ ! -e "$schema.migrate.stdin" ]] ||
    fail "$configured deadline: migrate consumed the deployer's standard input"
  [[ $(compose_resolves ENVOY_IMAGE_TAG) == "$default_ref" && "$(<"$schema.serving")" == "$default_ref" &&
    "$output" == *"deployed new-image ("* && $(schema_value) == 113-113-* ]] ||
    fail "$configured deadline: the migrated candidate did not serve and save its immutable promoted pin"
  [[ $(compose_resolves ENVOY_IMAGE_SCHEMA) == "old-image:$(schema_value)" ]] ||
    fail "$configured deadline: successful migration did not advance the base's recorded schema"
  no_secret "$configured deadline successful migration"
  printf 'PASS: a %ss migration keeps the base serving, receives a %ss deadline, then deploys and pins the promoted digest\n' "$elapsed" "$deadline"
done
}

group_migrate_failure() {
local initial_record recorded events
local image="ghcr.io/cybermonklabs/legion/envoy:$default_ref"
for initial_record in missing present; do
fresh_env
recorded=
if [[ "$initial_record" == present ]]; then
  recorded="old-image:$(schema_value)"
  with_line ENVOY_IMAGE_SCHEMA "ENVOY_IMAGE_SCHEMA=$recorded"
fi
if output=$(AUTODEPLOY_TEST_MIGRATE_SECONDS=30 AUTODEPLOY_TEST_MIGRATE_STATUS=42 \
  AUTODEPLOY_TEST_REDIRECT=http://browser.test:8766/auth/callback deploy_once); then
  fail 'deployer accepted a one-off migration that exited 42'
fi
events=$(<"$schema.events")
[[ "$events" == "pull $default_ref"$'\n'"migrate-start $image serving=old-image"$'\n'"migrate-finish 42 serving=old-image"* &&
  "$events" != *serving-up* && "$events" != *serving-stop* &&
  -e "$schema.running" && "$(<"$schema.serving")" == old-image ]] ||
  fail "a failed migration stopped or replaced the serving base; events: $events"
[[ $(compose_resolves ENVOY_IMAGE_TAG) == old-image && $(compose_resolves ENVOY_IMAGE_SCHEMA) == "$recorded" &&
  "$output" == *migrat*"42"* && "$output" != *"deployed new-image ("* ]] ||
  fail 'a failed migration changed the pin or schema record, or did not report its exit status'
no_secret 'the failed migration'
printf 'PASS: a migration that exits 42 keeps the base and pin and reports the failure\n'
done
}

group_migrate_deadline() {
local configured elapsed deadline recorded events
local image="ghcr.io/cybermonklabs/legion/envoy:$default_ref"
for configured in default 600; do
  fresh_env
  recorded="old-image:$(schema_value)"
  with_line ENVOY_IMAGE_SCHEMA "ENVOY_IMAGE_SCHEMA=$recorded"
  if [[ "$configured" == default ]]; then deadline=1800; else deadline=600; fi
  elapsed=$((deadline + 1))
  if output=$(
    [[ "$configured" == default ]] || export MIGRATE_DEADLINE="$configured"
    AUTODEPLOY_TEST_MIGRATE_SECONDS="$elapsed" AUTODEPLOY_TEST_MIGRATE_TO=113 \
      AUTODEPLOY_TEST_REDIRECT=http://browser.test:8766/auth/callback deploy_once
  ); then
    fail "$configured deadline: deployer accepted a ${elapsed}s migration beyond its ${deadline}s deadline"
  fi
  events=$(<"$schema.events")
  [[ -e "$schema.migrate.deadline" && "$(<"$schema.migrate.deadline")" == "$deadline" &&
    "$events" == "pull $default_ref"$'\n'"migrate-start $image serving=old-image"$'\n'"migrate-timeout serving=old-image"* ]] ||
    fail "$configured deadline: migration was not cut off by its passed positive ${deadline}s deadline; events: $events"
  [[ ! -e "$schema.migrate.running" &&
    ("$events" == *$'\n'"migrate-stop "* || "$events" == *$'\n'"migrate-rm "*) ]] ||
    fail "$configured deadline: timeout ended only the Docker client and left the one-off container running; events: $events"
  [[ "$events" != *serving-up* && "$events" != *serving-stop* &&
    -e "$schema.running" && "$(<"$schema.serving")" == old-image &&
    $(compose_resolves ENVOY_IMAGE_TAG) == old-image && $(compose_resolves ENVOY_IMAGE_SCHEMA) == "$recorded" ]] ||
    fail "$configured deadline: migration timeout stopped or replaced the serving base, or changed its pin or schema record"
  [[ "$output" == *migrat* && ("$output" == *"124"* || "$output" == *"deadline"* || "$output" == *"timed out"*) &&
    "$output" != *"deployed new-image ("* ]] ||
    fail "$configured deadline: migration timeout cause was not logged"
  no_secret "$configured deadline migration timeout"
  printf 'PASS: a %ss migration exceeds its %ss deadline, stops its one-off container and keeps the base and pin\n' "$elapsed" "$deadline"
done

fresh_env
recorded="old-image:$(schema_value)"
with_line ENVOY_IMAGE_SCHEMA "ENVOY_IMAGE_SCHEMA=$recorded"
if output=$(MIGRATE_DEADLINE=1 AUTODEPLOY_TEST_MIGRATE_IGNORE_TERM=1 deploy_once); then
  fail 'deployer accepted a migration client that ignored TERM'
fi
[[ ! -e "$schema.migrate.watchdog" && ! -e "$schema.migrate.running" &&
  "$(<"$schema.serving")" == old-image && -e "$schema.running" &&
  $(compose_resolves ENVOY_IMAGE_TAG) == old-image && $(compose_resolves ENVOY_IMAGE_SCHEMA) == "$recorded" &&
  "$output" == *"137"*"deadline 1s"* ]] ||
  fail 'the migration deadline did not kill a TERM-ignoring client and clean up its container while preserving the base and pin'
no_secret 'the TERM-ignoring migration client'
printf 'PASS: the migration deadline kills a TERM-ignoring client before the watchdog and cleans up its container without stopping the base\n'
}

group_migrate_rollback() {
local events
local image="ghcr.io/cybermonklabs/legion/envoy:$default_ref"
fresh_env
if output=$(AUTODEPLOY_TEST_MIGRATE_SECONDS=30 AUTODEPLOY_TEST_MIGRATE_TO=113 \
  AUTODEPLOY_TEST_CANDIDATE_NATS=false AUTODEPLOY_TEST_REDIRECT=http://browser.test:8766/auth/callback deploy_once); then
  fail 'deployer kept a candidate that failed health after a successful migration'
fi
events=$(<"$schema.events")
[[ "$events" == "pull $default_ref"$'\n'"migrate-start $image serving=old-image"$'\n'"migrate-finish 0 serving=old-image"$'\n'*"serving-up $default_ref"$'\n'*"serving-stop $default_ref"$'\n'"serving-up old-image"$'\n'"health old-image" &&
  $(grep -c '^serving-up ' "$schema.events") == 2 && -e "$schema.running" && "$(<"$schema.serving")" == old-image ]] ||
  fail "a candidate health failure did not restore the base after migration advanced its schema; events: $events"
[[ $(schema_value) == 113-113-* && $(compose_resolves ENVOY_IMAGE_TAG) == old-image &&
  $(compose_resolves ENVOY_IMAGE_SCHEMA) == "old-image:$(schema_value)" &&
  "$output" == *"did not answer 200 with NATS connected"*"rolling back to old-image"* &&
  "$output" != *"refusing to roll back"* ]] ||
  fail 'a successful migration left a stale schema baseline that refused the compatible base rollback'
no_secret 'the compatible rollback after a successful migration'
printf 'PASS: after a successful migration, failed candidate health restores the base over its recorded advanced schema\n'

fresh_env
if output=$(AUTODEPLOY_TEST_MIGRATE_TO=113 deploy_once); then
  fail 'deployer kept a candidate whose login check failed after a successful migration'
fi
events=$(<"$schema.events")
[[ "$events" == *"migrate-finish 0 serving=old-image"$'\n'*"serving-up $default_ref"$'\n'"health $default_ref"$'\n'"login $default_ref"$'\n'"serving-stop $default_ref"$'\n'"serving-up old-image"$'\n'"health old-image" &&
  "$(<"$schema.serving")" == old-image && $(compose_resolves ENVOY_IMAGE_TAG) == old-image &&
  $(compose_resolves ENVOY_IMAGE_SCHEMA) == "old-image:$(schema_value)" && $(schema_value) == 113-113-* &&
  "$output" == *"OAuth redirect_uri"*"rolling back to old-image"* && "$output" != *"refusing to roll back"* ]] ||
  fail "a candidate login failure did not restore the base over the successfully migrated schema; events: $events"
no_secret 'the login rollback after a successful migration'
printf 'PASS: after a successful migration, failed candidate login restores the base over its advanced schema\n'
}

group_migrate_safety() {
local invalid recorded expected ended seconds status fault
for invalid in 0 -1 1.5 seconds 01; do
  fresh_env
  recorded="old-image:$(schema_value)"
  with_line ENVOY_IMAGE_SCHEMA "ENVOY_IMAGE_SCHEMA=$recorded"
  if output=$(MIGRATE_DEADLINE="$invalid" deploy_once); then
    fail "deployer accepted an invalid MIGRATE_DEADLINE ($invalid)"
  fi
  [[ "$output" == *MIGRATE_DEADLINE*"positive integer"* && ! -s "$log" &&
    "$(<"$schema.serving")" == old-image && $(compose_resolves ENVOY_IMAGE_TAG) == old-image &&
    $(compose_resolves ENVOY_IMAGE_SCHEMA) == "$recorded" ]] ||
    fail "invalid MIGRATE_DEADLINE ($invalid) changed the serving base or pin, or was not refused by name"
  if grep -q '^pg_dump ' "$argv"; then
    fail "invalid MIGRATE_DEADLINE ($invalid) reached the backup"
  fi
  no_secret 'the invalid migrate deadline'
  printf 'PASS: invalid MIGRATE_DEADLINE %s is refused before backup or container changes\n' "$invalid"
done

fresh_env
recorded="old-image:$(schema_value)"
with_line ENVOY_IMAGE_SCHEMA "ENVOY_IMAGE_SCHEMA=$recorded"
if output=$(AUTODEPLOY_TEST_MIGRATE_TO=113 AUTODEPLOY_TEST_SCHEMA_UNREADABLE_AFTER_MIGRATE=1 deploy_once); then
  fail 'deployer replaced the base without reading the schema after migrating'
fi
[[ "$output" == *"could not read the schema version after migrating new-image (status 2); not replacing old-image"* &&
  $(grep -c '^migrate-finish 0 ' "$schema.events") == 1 &&
  "$(<"$schema.serving")" == old-image && -e "$schema.running" &&
  $(compose_resolves ENVOY_IMAGE_TAG) == old-image && $(compose_resolves ENVOY_IMAGE_SCHEMA) == "$recorded" ]] ||
  fail 'an unreadable post-migration schema did not preserve the base, pin and original schema record'
if grep -q -e '^serving-up ' -e '^serving-stop ' "$schema.events"; then
  fail 'an unreadable post-migration schema stopped or replaced the base'
fi
no_secret 'the unreadable schema after migrating'
printf 'PASS: an unreadable post-migration schema leaves the base serving without advancing its record or pin\n'

fresh_env
recorded="old-image:$(schema_value)"
with_line ENVOY_IMAGE_SCHEMA "ENVOY_IMAGE_SCHEMA=$recorded"
if output=$(AUTODEPLOY_TEST_MIGRATE_TO=113 AUTODEPLOY_TEST_ENV_MV_FAIL=1 deploy_once); then
  fail 'deployer replaced the base without saving its migrated schema record'
fi
[[ "$output" == *"could not record the migrated schema version old-image runs against; not replacing old-image"* &&
  "$(<"$schema.serving")" == old-image && -e "$schema.running" && $(schema_value) == 113-113-* &&
  $(compose_resolves ENVOY_IMAGE_TAG) == old-image && $(compose_resolves ENVOY_IMAGE_SCHEMA) == "$recorded" ]] ||
  fail 'a failed migrated-schema write did not preserve the base, pin and original record'
if grep -q -e '^serving-up ' -e '^serving-stop ' "$schema.events"; then
  fail 'a failed migrated-schema write stopped or replaced the base'
fi
no_secret 'the failed migrated-schema record write'
printf 'PASS: a failed migrated-schema write leaves the base serving without replacing its pin or original record\n'

fresh_env
with_line ENVOY_IMAGE_SCHEMA 'ENVOY_IMAGE_SCHEMA=old-image:112'
if output=$(AUTODEPLOY_TEST_MIGRATE_TO=113 deploy_once); then
  fail 'deployer accepted the failed candidate after migration advanced an old-form baseline'
fi
expected="old-image:$(schema_value)"
[[ "$(<"$schema.serving")" == old-image && $(schema_value) == 113-113-* &&
  $(compose_resolves ENVOY_IMAGE_SCHEMA) == "$expected" && "$output" == *"rolling back to old-image"* &&
  "$output" != *"refusing to roll back"* ]] ||
  fail 'a clean migration did not advance the matching old-form record to a full-set compatible rollback baseline'
no_secret 'the migrated old-form baseline'
printf 'PASS: successful migration advances a matching old-form record before candidate failure and rollback\n'

for ended in timeout failure; do
  fresh_env
  with_line ENVOY_IMAGE_SCHEMA "ENVOY_IMAGE_SCHEMA=old-image:$(schema_value)"
  if [[ "$ended" == timeout ]]; then seconds=1801 status=0; else seconds=30 status=42; fi
  if output=$(AUTODEPLOY_TEST_MIGRATE_SECONDS="$seconds" AUTODEPLOY_TEST_MIGRATE_STATUS="$status" \
    AUTODEPLOY_TEST_MIGRATE_PARTIAL_TO=113 deploy_once); then
    fail "deployer accepted a migration that ended in $ended after applying one migration"
  fi
  [[ "$(<"$schema.serving")" == old-image && $(schema_value) == 113-113-* &&
    $(compose_resolves ENVOY_IMAGE_TAG) == old-image &&
    $(compose_resolves ENVOY_IMAGE_SCHEMA) == "old-image:$(schema_value)" ]] ||
    fail "a migration that ended in $ended after applying one migration did not leave the base serving"
  if output=$(AUTODEPLOY_TEST_MIGRATE_TO=114 AUTODEPLOY_TEST_CANDIDATE_NATS=false deploy_once); then
    fail "deployer kept an unhealthy candidate on the retry after a migration that ended in $ended"
  fi
  [[ -e "$schema.running" && "$(<"$schema.serving")" == old-image && $(schema_value) == 114-114-* &&
    $(compose_resolves ENVOY_IMAGE_SCHEMA) == "old-image:$(schema_value)" &&
    "$output" == *"rolling back to old-image"* && "$output" != *"refusing to roll back"* ]] ||
    fail "after a migration that ended in $ended partway, the retry's failed candidate left the base stopped"
  no_secret "the retry after a partial migration ($ended)"
  printf 'PASS: a retry after a migration that ended in %s partway restores the base when its candidate fails\n' "$ended"
done

for fault in AUTODEPLOY_TEST_MIGRATE_CLEANUP_FAIL AUTODEPLOY_TEST_MIGRATE_PS_FAIL; do
  fresh_env
  recorded="old-image:$(schema_value)"
  with_line ENVOY_IMAGE_SCHEMA "ENVOY_IMAGE_SCHEMA=$recorded"
  if output=$(
    export "$fault=1"
    AUTODEPLOY_TEST_MIGRATE_SECONDS=1801 AUTODEPLOY_TEST_MIGRATE_PARTIAL_TO=113 deploy_once
  ); then
    fail "deployer accepted a partial migration without confirmed cleanup ($fault)"
  fi
  [[ "$output" == *"could not confirm migration container for new-image stopped"* &&
    "$(<"$schema.serving")" == old-image && -e "$schema.running" && $(schema_value) == 113-113-* &&
    $(compose_resolves ENVOY_IMAGE_TAG) == old-image && $(compose_resolves ENVOY_IMAGE_SCHEMA) == "$recorded" ]] ||
    fail "unconfirmed migration cleanup advanced the baseline or changed the serving base ($fault)"
  no_secret "unconfirmed migration cleanup ($fault)"
  printf 'PASS: unconfirmed migration cleanup preserves the original schema record and serving base (%s)\n' "$fault"
done

fresh_env
recorded="old-image:$(schema_value)"
with_line ENVOY_IMAGE_SCHEMA "ENVOY_IMAGE_SCHEMA=$recorded"
printf '113\n' >>"$schema"
if output=$(AUTODEPLOY_TEST_MIGRATE_STATUS=42 AUTODEPLOY_TEST_MIGRATE_PARTIAL_TO=114 deploy_once); then
  fail 'deployer accepted a partial migration starting from an unexpected schema'
fi
[[ "$(<"$schema.serving")" == old-image && $(schema_value) == 114-114-* &&
  $(compose_resolves ENVOY_IMAGE_SCHEMA) == "$recorded" ]] ||
  fail 'a failed partial migration overwrote an already-mismatching baseline'
if output=$(AUTODEPLOY_TEST_CANDIDATE_NATS=false deploy_once); then
  fail 'deployer accepted an unhealthy candidate after an unexpected preexisting schema change'
fi
[[ "$output" == *"refusing to roll back to old-image"* &&
  $(compose_resolves ENVOY_IMAGE_SCHEMA) == "$recorded" ]] ||
  fail 'a partial migration adopted preexisting unexpected schema drift on retry'
no_secret 'the partial migration over preexisting schema drift'
printf 'PASS: a partial migration preserves refusal of preexisting unexpected schema drift across retry\n'
}

"group_${group//-/_}"
clients_bounded
printf 'PASS: %s: every database client container its cases ran had a bound of at least one second\n' "$group"
