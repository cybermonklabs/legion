#!/usr/bin/env bash
set -euo pipefail
# Run it as `autodeploy_test.sh <group>`; `autodeploy_test.sh --groups` lists the groups, one a
# line, in the order their cases stand in this file and autodeploy_test_env.sh. Each group runs
# alone, from a fresh fixture, as its own CI pool entry, so no group reads what another left. Each
# case prints a `PASS:` line, and each group ends with a line of its own, once the bound of every
# database client container its cases ran is checked.
group_names=(env-spellings-1 env-spellings-2 env-reads env-writer-1 env-writer-2 rollback-1 rollback-2
  schema-key url-refused-1 url-refused-2 url-accepted latest-selector)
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
# The deployer reads Dispatch's settings from Compose's own resolution (`docker compose config`), so
# the fake docker below hands `compose version` and `compose ... config` to the real binary, run on
# the real compose file. A run without it fails here, by name: it never skips.
real_docker=$(command -v docker || true)
[[ -n "$real_docker" ]] || { printf 'autodeploy_test: docker is not on PATH; this test reads the resolution of docker compose config\n' >&2; exit 1; }
"$real_docker" compose version >&2 || { printf 'autodeploy_test: docker compose version failed with %s; this test needs Docker Compose\n' "$real_docker" >&2; exit 1; }
# Each `docker compose` start runs the docker CLI and then its Compose plugin, and the cases make
# about 235 Compose reads. The INFRA-6360 probe (CI run 46134562966, job 140947658045) ran each read
# the cases make three ways on the runner: `docker compose`, the plugin straight (`docker-compose
# <args>`, without the leading `compose`), and the plugin straight with DOCKER_HOST on a socket
# nothing listens on. For each read but one, all three printed the same standard output, standard
# error and exit status, byte for byte. The one is compose_resolves' `config --environment`, which
# prints Compose's whole environment: there the docker CLI's own DOCKER_CLI_PLUGIN_* lines (a new
# socket name each run), its `_` and the DOCKER_HOST line differ, and the line it reads does not.
# A read through the CLI took 0.066 s of wall time at the median, the plugin straight 0.035 s, and
# with no daemon 0.029 s: Compose asks the daemon for /_ping and /info before each command, and with
# nothing on DOCKER_HOST that ask fails at once, which Compose's config reads do not need. So the
# test takes the first docker-compose in the docker CLI's default plugin directories (its config
# directory's cli-plugins, then the four system directories); it must answer the version
# `docker compose` answers, or the fixture fails by name. docker_direct below is a `docker` that
# runs it straight, with that DOCKER_HOST, for `compose ...`, and the docker CLI for anything else:
# run_deployer hands it to the fake docker as the real binary, and compose_resolves calls it.
# Production still calls Compose through the docker CLI. A run without the plugin fails here, by
# name: it never skips.
plugin_dirs=("${DOCKER_CONFIG:-$HOME/.docker}/cli-plugins" /usr/local/lib/docker/cli-plugins
  /usr/local/libexec/docker/cli-plugins /usr/lib/docker/cli-plugins /usr/libexec/docker/cli-plugins)
compose_plugin=
for plugin_dir in "${plugin_dirs[@]}"; do
  if [[ -f "$plugin_dir/docker-compose" && -x "$plugin_dir/docker-compose" ]]; then
    compose_plugin="$plugin_dir/docker-compose"
    break
  fi
done
[[ -n "$compose_plugin" ]] || { printf 'autodeploy_test: no executable docker-compose in %s; this test runs the config reads on the Compose plugin straight\n' "${plugin_dirs[*]}" >&2; exit 1; }
compose_version=$("$real_docker" compose version --short) || true
plugin_version=$("$compose_plugin" version --short) || true
[[ -n "$plugin_version" && "$plugin_version" == "$compose_version" ]] || { printf 'autodeploy_test: the Compose plugin %s answers version --short with "%s", and %s compose with "%s"; this test needs the plugin docker compose runs\n' "$compose_plugin" "$plugin_version" "$real_docker" "$compose_version" >&2; exit 1; }
docker_direct="$root/docker-direct"
cat >"$docker_direct" <<EOF
#!/usr/bin/env bash
[[ "\$1" == compose ]] || exec "$real_docker" "\$@"
shift
DOCKER_HOST="unix://$root/no-daemon.sock" exec "$compose_plugin" "\$@"
EOF
chmod +x "$docker_direct"
cp "$(dirname "$0")/../compose/dispatch.compose.yml" "$compose/dispatch.compose.yml"
# Compose takes the shell's value of a setting over the .env's: only a row that means to set one does.
unset ENVOY_ACCOUNT_GOOGLE_AUDIENCE ENVOY_ACCOUNT_TOKEN_FILE DISPATCH_SERVER_URL DATABASE_URL \
  DISPATCH_AGENT_TOKEN NATS_URLS ENVOY_IMAGE_TAG AUTODEPLOY_TEST_UNSET
# The database password, percent-encoded in DATABASE_URL as s%40cret-canary. Neither spelling may
# appear in the deployer's output or in any process's arguments.
password='s@cret-canary'
url_without_password='postgres://dispatch@db.test:5432/dispatch?sslmode=require'
# The schema read, as it reaches psql: the connection on the command line, and on standard input
# a script that tries for the migration key and reads the versions only once the try was granted.
# The fake psql below reads that script on standard input, refuses a run that sends none, and
# records every statement it actually runs as a psql-sql line of the argv log, so the test counts
# the reads apart from the runs.
psql_run="^psql .*$url_without_password\$"
schema_try='psql-sql select pg_try_advisory_lock(8150001)'
schema_read='psql-sql select version from schema_migrations order by version'
fresh_env() {
  # The case before this one ends here, so its client runs are checked before the log is emptied.
  clients_bounded
  cat >"$compose/.env" <<EOF
ENVOY_IMAGE_TAG=old-image
DATABASE_URL=${1:-postgres://dispatch:s%40cret-canary@db.test:5432/dispatch?sslmode=require}
DISPATCH_SERVER_URL=http://browser.test:8766
ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener
DISPATCH_AGENT_TOKEN=agent-token
NATS_URLS=nats://nats.test:4222
EOF
  # The versions schema_migrations holds, one per line, as the deployer reads them: a set, not a
  # level. A migration applied below the highest one changes the set and leaves max(version) where
  # it was.
  seq 1 112 >"$schema"
  rm -f "$schema.up" "$schema.running" "$schema.candidate" "$schema.held" "$schema.key"
  touch "$schema.running"
  : >"$log"
  : >"$argv"
}

# AUTODEPLOY_TEST_COMMITS: the commits jj lists for the 30 ancestors of origin main's default tip,
# newest first. Default: new-image (the one commit the existing cases use).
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
# docker runs a container's command for real, as the container would: in an environment holding
# only the variables passed by name with -e, and with the fake psql and pg_dump below on its PATH.
# Every process it starts records its arguments, so the test reads what a host's
# /proc/<pid>/cmdline would show.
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
    if [[ -n "${AUTODEPLOY_TEST_REGISTRY_LOG:-}" && (" $* " == *" pull "* || " $* " == *" up "*) ]]; then
      if ! { [[ $# == 8 && "$6" == pull && "$7" == -q && "$8" == dispatch ]] ||
             [[ $# == 9 && "$6" == up && "$7" == -d && "$8" == --no-deps && "$9" == dispatch ]]; }; then
        printf 'unexpected Dispatch pull or start: %s\n' "$*" >&2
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
      *" pull "*)
        if [[ "${AUTODEPLOY_TEST_PULL_FAIL:-}" == 1 ]]; then
          exit 1
        fi
        ;;
      *" up "*)
        tag=${ENVOY_IMAGE_TAG:-}
        if [[ "${tag%@*}" == new-image ]]; then
          touch "$AUTODEPLOY_TEST_SCHEMA.up" "$AUTODEPLOY_TEST_SCHEMA.candidate"
          if [[ -n "${AUTODEPLOY_TEST_MIGRATE_TO:-}" ]]; then
            printf '%s\n' "$AUTODEPLOY_TEST_MIGRATE_TO" >>"$AUTODEPLOY_TEST_SCHEMA"
          fi
        else
          held_migration_commits
          rm -f "$AUTODEPLOY_TEST_SCHEMA.candidate"
        fi
        touch "$AUTODEPLOY_TEST_SCHEMA.running"
        ;;
      *" stop "*)
        if [[ "${AUTODEPLOY_TEST_STOP_FAIL:-}" == 1 ]]; then
          exit 1
        fi
        held_migration_commits
        if [[ "${AUTODEPLOY_TEST_STOP_LEAVES_RUNNING:-}" != 1 ]]; then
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
# Default latest index: deploys new-image, the one commit the fake jj lists by default.
# Groups that need a different fixture set AUTODEPLOY_TEST_MANIFESTS to a directory of their own.
default_manifests="$root/default-manifests"
mkdir -p "$default_manifests"
default_digest=sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd
default_ref="new-image@$default_digest"
jq -n --arg d "$default_digest" '{digest:$d, mediaType:"application/vnd.oci.image.index.v1+json",
  annotations:{"org.opencontainers.image.revision":"new-image"}}' >"$default_manifests/latest"
export AUTODEPLOY_TEST_MANIFESTS="$default_manifests"

# curl answers on Dispatch's port alone, AUTODEPLOY_TEST_PORT (default 8766): a check that dials
# another, a quoted port among them, gets nothing, as from a port no process listens on. /healthz
# answers 200 with NATS connected, but for new-image with AUTODEPLOY_TEST_CANDIDATE_NATS set, which
# it reports as `nats`. /auth/start redirects to AUTODEPLOY_TEST_REDIRECT, the callback a good
# deploy's login check expects, and to a wrong host when that is unset.
cat >"$bin/curl" <<'EOF'
#!/usr/bin/env bash
case "$*" in
  *"http://127.0.0.1:${AUTODEPLOY_TEST_PORT:-8766}/"*) ;;
  *) exit 7 ;;
esac
case "$*" in
  *"/healthz"*)
    nats=true
    if [[ -e "$AUTODEPLOY_TEST_SCHEMA.candidate" ]]; then
      nats="${AUTODEPLOY_TEST_CANDIDATE_NATS:-true}"
    fi
    printf '{"ok":true,"db":true,"nats":%s}' "$nats"
    ;;
  *"/auth/start"*)
    if [[ -n "${AUTODEPLOY_TEST_REDIRECT:-}" ]]; then
      printf 'https://github.com/login/oauth/authorize?redirect_uri=%s' \
        "$(python3 -c 'import sys, urllib.parse as u; print(u.quote(sys.argv[1], safe=""))' "$AUTODEPLOY_TEST_REDIRECT")"
    else
      printf 'https://github.com/login/oauth/authorize?redirect_uri=http%%3A%%2F%%2Fwrong.test%%3A8766%%2Fauth%%2Fcallback'
    fi
    ;;
esac
EOF
# The health check's three-second waits pass at once, so a check that never passes fails in no
# time. A case whose subject is how long the deployer takes, such as the poll of the migration
# key against its deadline, sets AUTODEPLOY_TEST_SLEEP_REAL=1 and gets the real sleep instead;
# every other case keeps its speed.
cat >"$bin/sleep" <<'EOF'
#!/usr/bin/env bash
if [[ "${AUTODEPLOY_TEST_SLEEP_REAL:-}" == 1 ]]; then
  exec /bin/sleep "$@"
fi
EOF
# timeout records the bound a database client container was given and then runs it, so a case can
# read what each try for the migration key was allowed. It bounds nothing itself: whatever the
# duration, 0 (pg_client's unbounded) included, the command runs as it would have, so every case
# runs as it did before this stand-in existed. Only a container run is recorded, because the
# deployer also bounds its compose and manifest runs this way, and a case that reaches no client
# reads an empty argument log as proof that nothing ran. clients_bounded reads these bounds back
# after every case. With AUTODEPLOY_TEST_CONFIG_TIMEOUT=1 a `docker compose ... config` run ends
# as a timeout ends it, status 124, without running.
cat >"$bin/timeout" <<'EOF'
#!/usr/bin/env bash
if [[ "$2 $3" == "docker run" ]]; then
  printf 'timeout %s\n' "$*" >>"$AUTODEPLOY_TEST_ARGV"
fi
if [[ "${AUTODEPLOY_TEST_CONFIG_TIMEOUT:-}" == 1 && "$2 $3" == "docker compose" && " $* " == *" config "* ]]; then
  exit 124
fi
exec "${@:2}"
EOF
# python3 is the real one, but for a run with AUTODEPLOY_TEST_PYTHON_FAIL=1, where it exits 3 having
# read its input and printed nothing, as an interpreter that cannot run does. The real one is named
# by the interpreter's own path (sys.executable), not looked up on PATH again, where a shim (mise's)
# would find this fake and recurse.
real_python3=$(python3 -c 'import sys; print(sys.executable)')
cat >"$bin/python3" <<EOF
#!/usr/bin/env bash
if [[ "\${AUTODEPLOY_TEST_PYTHON_FAIL:-}" == 1 ]]; then
  cat >/dev/null
  exit 3
fi
exec "$real_python3" "\$@"
EOF
# mv is the real one, but a move onto the env file records its source and the source's mode, and,
# for a run with AUTODEPLOY_TEST_KILL_AT_ENV_MV=1, kills the deployer there with SIGKILL, which no
# trap sees, or, with AUTODEPLOY_TEST_TERM_AT_ENV_MV=1, sends it TERM, as a deployer stopped between
# its write and its rename is.
cat >"$bin/mv" <<'EOF'
#!/usr/bin/env bash
if [[ "${*: -1}" == */.env ]]; then
  source=${*: -2:1}
  printf 'mv-source %s %s\n' "$source" "$(stat -c %a "$source")" >>"$AUTODEPLOY_TEST_ARGV"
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
# The fake libpq, which splits a URL as libpq does rather than as the deployer does: the
# credentials run to the first @ before the first /, a raw ? included, and a query key or value is
# percent-decoded, so password= (however its key is spelled) sets the password. The password is
# PGPASSWORD, else the URL's. A malformed percent-encoding is quoted on stderr, as psql 16 does.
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
# The python3 fake runs the real interpreter, on any PATH this box has (a mise shim included).
PATH="$bin:$PATH" python3 -c 'import sys' ||
  { printf 'autodeploy_test: the python3 stand-in cannot run the real python3 (%s)\n' "$real_python3" >&2; exit 1; }

# run_deployer ARG... runs the deployer with ARGs against the fakes, its standard error on its
# standard output, or on the descriptor test_stderr_fd names.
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
# fail prints the deployer's output a case captured last, and a group can fail before any case has
# captured one.
output=
fail() {
  printf '%s\n' "$1" >&2
  printf -- '--- deployer output:\n%s\n--- compose:\n%s\n--- argv:\n%s\n' "$output" "$(<"$log")" "$(<"$argv")" >&2
  exit 1
}
# No secret in the output, and none in any process's arguments, Docker's or the container's.
no_secret() {
  if [[ "$output" == *cret-canary* || "$output" == *review-secret* || "$output" == *PSQL-STDERR-CANARY* ]] ||
    grep -q -e 'cret-canary' -e 'review-secret' "$argv"; then
    fail "$1: a password or psql's stderr reached the output or a process's arguments"
  fi
}
# A value with a byte outside printable ASCII shows as LC_ALL=C printf %q prints it; LC_ALL stays.
shown() ( LC_ALL=C; if [[ "$1" == *[![:print:]]* ]]; then printf %q "$1"; else printf %s "$1"; fi )
# Every database client container runs under pg_client's timeout, so each one records its bound.
# Each try of the schema read (a psql run) gets at least one second: pg_client reads 0 as
# unbounded. The pre-deploy backup (pg_dump) asks pg_client for no bound (0), and this check
# leaves it out. fresh_env runs this check before it empties the argument log, and the suite runs
# it once more at its end. So it reads every client run of every case.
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
# The value the deployer records for the version set in $schema: <max>-<count>-<sha256 of the
# versions, ascending, one per line>.
schema_value() {
  local versions
  versions=$(sort -n "$schema")
  printf '%s-%s-%s\n' "$(printf '%s\n' "$versions" | tail -n1)" "$(printf '%s\n' "$versions" | wc -l)" \
    "$(printf '%s\n' "$versions" | sha256sum | cut -d' ' -f1)"
}

# The .env scenarios: how the deployer reads and writes compose/.env, in a file of their own.
# shellcheck source=SCRIPTDIR/autodeploy_test_env.sh
. "$(dirname "$0")/autodeploy_test_env.sh"

arguments_refused() {
# autodeploy_test.sh run with no group, or with a name that is no group, exits 2 before its setup,
# so a CI pool entry that lost its group fails at once, and its refusal names every group that
# --groups prints. Each of the two runs has a TMPDIR of its own under $root, which stays empty, and
# first on its PATH a stand-in mktemp in a directory of its own, which leaves a marker under $root,
# outside that TMPDIR, and exits 1. A refusal moved below the setup's `root=$(mktemp -d)` would
# leave that TMPDIR empty all the same, since the setup's EXIT trap deletes what mktemp made; the
# stand-in's marker stays, and its exit fails the setup with status 1.
bash "$0" --groups >"$root/groups" || fail "autodeploy_test.sh --groups exited $?, not 0"
printf '%s\n' "${group_names[@]}" | cmp -s - "$root/groups" ||
  fail "autodeploy_test.sh --groups printed $(<"$root/groups"), not the list of groups"
for refused in '' no-such-group; do
  tmp="$root/tmpdir${refused:+-$refused}"
  stand_in="$root/mktemp-bin${refused:+-$refused}"
  marker="$root/mktemp-ran${refused:+-$refused}"
  mkdir "$tmp" "$stand_in"
  printf '#!/usr/bin/env bash\n: >%q\nexit 1\n' "$marker" >"$stand_in/mktemp"
  chmod +x "$stand_in/mktemp"
  status=0
  output=$(PATH="$stand_in:$PATH" TMPDIR="$tmp" bash "$0" ${refused:+"$refused"} 2>&1 >/dev/null) || status=$?
  ((status == 2)) || fail "autodeploy_test.sh ${refused:-with no group} exited $status, not 2"
  while IFS= read -r listed; do
    [[ "$output" == *"$listed"* ]] || fail "autodeploy_test.sh ${refused:-with no group} did not name the group $listed"
  done <"$root/groups"
  [[ ! -e "$marker" ]] || fail "autodeploy_test.sh ${refused:-with no group} ran mktemp before it refused"
  [[ -z "$(find "$tmp" -mindepth 1)" ]] ||
    fail "autodeploy_test.sh ${refused:-with no group} made $(find "$tmp" -mindepth 1) in its TMPDIR before it refused"
done
printf 'PASS: %s\n' 'autodeploy_test.sh with no group, or with an unknown one, exits 2 before its setup, naming every group that --groups prints'
}

url_locale_control() {
# CI's step 'Generate en_US.UTF-8 where the runner lacks it' runs the same test; the two must match.
# Both URL loops below run under en_US.UTF-8, where bash's [[ =~ ]] ranges such as [a-z] and
# [0-9] also match non-ASCII characters, so a grammar that left the locale in force would accept
# what it should refuse. The control needs that locale installed and widening the ranges.
if ! LC_ALL=en_US.UTF-8 bash -c '[[ "ä" =~ ^[a-z]$ ]]' 2>/dev/null; then
  fail 'en_US.UTF-8 is not installed here (sudo locale-gen en_US.UTF-8), so the URL loops would not test the locale'
fi
}

# url_refused_rows FIRST LAST runs the loop's cases FIRST to LAST, numbered as env_spelling_rows
# numbers them: the loop's are 68 to 97, and two groups each run a part of them.
url_refused_rows() {
local first=$1 last=$2 row=67
# The deployer accepts one URL shape and refuses every other before any client starts, so no
# password in a refused URL can reach a process's arguments, and the refusal never prints the URL.
# The cases cover each way out of the shape:
#   - the password: a malformed escape, %00, an escape that decodes to bytes that are not UTF-8, a
#     raw ? / @ or space, raw non-ASCII, and a double-byte character whose second byte is @;
#   - the query: a password under any spelling (password, sslpassword, an encoded key, a space
#     beside the key), a key outside the list, an @, and a non-ASCII value;
#   - the user, host and port: a non-ASCII user, a bracketed, IPv6, multi-host or socket host, an
#     empty or hyphen-edged host label, a port of 0, above 65535 or not ASCII digits;
#   - an @ in the path, and a keyword/value string.
# Most are URLs pgx or libpq would connect with; the fake is given the password libpq would read,
# so a deployer that let one through would show it in some client's arguments.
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

# This file's groups: each is a function whose body is its cases as they stood at the top level,
# unindented.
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
  # Standard error goes to a file of its own: the stop reason belongs on standard output, the
  # deployer's log, beside every other line it writes.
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

# A deploy that fails its origin check with the schema where it was stops the candidate, confirms
# it stopped, reads the schema, and rolls back. Every database client gets the URL without its
# password and the password as PGPASSWORD.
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
if [[ $(<"$log") != *" pull "*$'\n'*" up "*$'\n'*" stop dispatch"$'\n'*" ps "*$'\n'*" up "* ]] || [[ $(wc -l <"$log") -ne 5 ]]; then
  fail 'deployer did not pull, deploy, stop, confirm the stop, and roll back after the origin check failed'
fi
if [[ "$output" != *"rolling back to old-image"* ]]; then
  fail 'deployer did not report the redirect-uri rollback'
fi
if [[ $(<"$compose/.env") != *"ENVOY_IMAGE_SCHEMA=old-image:$(schema_value)"* ]]; then
  fail 'deployer did not record the set of migrations old-image runs against'
fi
if [[ $(grep -c "^pg_dump -Fc $url_without_password\$" "$argv") -ne 1 ]] ||
  [[ $(grep -c "$psql_run" "$argv") -ne 2 ]] || [[ $(grep -cF "$schema_try" "$argv") -ne 2 ]] ||
  [[ $(grep -cF "$schema_read" "$argv") -ne 2 ]]; then
  fail 'deployer did not run pg_dump once and psql twice (before the deploy and after the stop) on the URL without its password, each run the try for the runner key and then the read'
fi
# Each client container runs under an init that passes on a signal, so `timeout` ends it.
if [[ $(grep -c '^docker run ' "$argv") -ne 3 || $(grep -c '^docker run --init ' "$argv") -ne 3 ]]; then
  fail 'deployer ran a database client container without --init, which a timeout could not stop'
fi
if [[ "$output" == *"Nothing changed."* ]]; then
  fail "deployer printed what jj's fetch wrote on a fetch that succeeded"
fi
printf 'PASS: %s\n' 'a deploy that fails its origin check stops the candidate, confirms the stop, reads the schema, backs up once and rolls back, with no password in any output or argument and nothing of a fetch that succeeded'

# A new image that serves with its NATS connection failing (`nats` false) fails the health check
# and is rolled back, as when Dispatch exited at boot without NATS; one with NATS turned off
# (`nats` null) passes it and goes on to the origin check.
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

# A deploy whose image moved the schema before it failed refuses to start the previous image
# against that schema: it stops the new one, names both versions, and fails.
fresh_env
if output=$(AUTODEPLOY_TEST_MIGRATE_TO=113 deploy_once); then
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

# The next pass retries the same image. The schema is already at 113 before it starts, and the
# rollback is still refused: old-image runs against 112, as recorded on the first attempt.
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
# A migration the failed image held open commits only as the image stops. The deployer reads the
# schema after the stop, so it sees 113 and refuses; a read before the stop would see 112.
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

# An out-of-order migration: the failed image applied a version below the highest one already
# applied, a numbered migration under a timestamped one, so max(version) is where it was and only
# the set changed. The deployer compares the set, so it refuses this rollback too.
fresh_env
printf '%s\n' 20260115123000 >>"$schema"
if output=$(AUTODEPLOY_TEST_MIGRATE_TO=113 deploy_once); then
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

# A compose/.env the deployer before this one wrote records <tag>:<max(version)>, with no set
# behind it. While that tag is still deployed it is compared the old way, so a retry in flight
# across the upgrade keeps the safety it started with: a schema whose max has moved refuses, and
# the record is left as it is.
fresh_env
printf 'ENVOY_IMAGE_SCHEMA=old-image:112\n' >>"$compose/.env"
if output=$(AUTODEPLOY_TEST_MIGRATE_TO=113 deploy_once); then
  fail 'deployer did not fail on an old-form record after a deploy that moved the schema failed'
fi
no_secret 'the old-form record'
if [[ "$output" != *"refusing to roll back to old-image"*"schema 112"*"113 (113 applied)"*"forward recovery is required"* ]] ||
  [[ $(<"$compose/.env") != *"ENVOY_IMAGE_SCHEMA=old-image:112"* ]]; then
  fail 'deployer did not refuse the rollback against an old-form ENVOY_IMAGE_SCHEMA record, or rewrote it'
fi
printf 'PASS: %s\n' 'an old-form schema record whose max moved refuses the rollback and is left as it is'
# The same record with the schema where old-image left it rolls back.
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

# A stop that fails, or that leaves the candidate running, proves nothing about the schema.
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

# A schema version it cannot read after the stop is no proof the schema stayed: it refuses.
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

# A schema version it cannot read before a deploy stops the deploy before anything changes.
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
# A key another session holds does not make the read wait on it: a blocking wait deadlocks against
# a migration runner building an index concurrently under that key, so the read tries the key,
# reads nothing while it is held, and tries again. Here the key is held against the first two
# tries; the third takes it, and the deploy runs as it does with a free key.
fresh_env
printf '2\n' >"$schema.key"
if output=$(deploy_once); then
  fail 'deployer did not fail after the origin check rejected the deployment behind a held key'
fi
no_secret 'the held migration key'
# While the key is held the read must not run at all, not merely be dropped from the answer: the
# fake fails such a read, as the server can, and under ON_ERROR_STOP=1 psql's non-zero status
# would end the deployer's read rather than its poll. So of the four runs only the two granted
# the key read anything: the third try, which took it, and the one after the stop.
if [[ $(grep -cF "$schema_read" "$argv") -ne 2 ]] || [[ "$output" == *"could not read the schema version"* ]]; then
  fail 'deployer read the applied set while another session held the migration key, so a failing read ended its poll'
fi
if [[ $(<"$schema.key") -ne 0 ]]; then
  fail 'deployer did not try the held migration key more than once'
fi
# Four psql runs, each trying the key: it refused the first two, the third took it and read the
# set, and one more after the stop. An f answer taken for the applied set would record 0 versions
# and refuse the rollback.
if [[ $(grep -c "$psql_run" "$argv") -ne 4 ]] || [[ $(grep -cF "$schema_try" "$argv") -ne 4 ]] ||
  [[ "$output" != *"rolling back to old-image"* ]] ||
  [[ "$output" == *"refusing to roll back"* ]] || [[ $(<"$compose/.env") != *"ENVOY_IMAGE_SCHEMA=old-image:$(schema_value)"* ]]; then
  fail 'deployer did not poll the held migration key and deploy once it came free'
fi
# Nothing in the run waits on the key inside the database, in a statement run or in an argument.
if grep -qF 'select pg_advisory_lock(' "$argv"; then
  fail 'deployer waited on the migration key in a blocking statement, which deadlocks the migration runner'
fi
printf 'PASS: %s\n' 'a migration key held against two tries is tried again, never read behind, and taken on the third try'

# A key no session ever lets go of, as a pod killed mid-CREATE INDEX CONCURRENTLY leaves behind:
# the backend goes on building the index, and holds the key for minutes. The deployer tries the
# key a second apart for its whole deadline, never reads behind it, and then refuses: a schema
# version it cannot read is no ground to deploy on. (The deployer's waits are the fake sleep
# above, which returns at once, so its 60 tries take no time here.)
fresh_env
printf 'always\n' >"$schema.key"
if output=$(deploy_once); then
  fail 'deployer deployed without reading the schema version behind a key no session released'
fi
no_secret 'the migration key held past the deadline'
# The whole poll, not a first try taken for an answer: 60 tries, one per psql run, and no read in
# any of them. A deployer that gave up on the first refusal would try once.
if [[ $(grep -cF "$schema_try" "$argv") -ne 60 ]] || [[ $(grep -c "$psql_run" "$argv") -ne 60 ]]; then
  fail 'deployer did not poll the migration key through its deadline before giving up'
fi
if grep -qF "$schema_read" "$argv"; then
  fail 'deployer read the applied set while another session held the migration key'
fi
if [[ "$output" != *"could not read the schema version"*"not deploying new-image"* ]]; then
  fail 'deployer did not report the unreadable schema version behind the held key and stop'
fi
# Nothing of the deploy ran: no pg_dump, which is how the pre-deploy backup is taken, and no
# compose, so the previous image still serves. ($backups holds the dumps of the cases above, so
# what this reads is the argument log of this run, which fresh_env emptied.)
if [[ -s "$log" ]] || grep -q '^pg_dump ' "$argv" ||
  [[ $(<"$compose/.env") != *"ENVOY_IMAGE_TAG=old-image"* ]]; then
  fail 'deployer deployed, or backed up for a deploy, behind a migration key it could not take'
fi
printf 'PASS: %s\n' 'a migration key no session lets go of is tried 60 times, never read behind, and the deploy is refused before anything runs'

# What ends that poll is the deadline, and the count of tries is only the bound behind it, for a
# run whose sleep returns early. With a real second between two tries the deadline comes first: a
# three-second deadline holds three or four tries, nowhere near the sixty the counter allows. A
# poll that had lost its deadline would run all sixty here, over a minute, and the count below is
# what says which of the two bounds ended this one.
# Each try is bounded by what the deadline leaves, never by a fresh minute of its own: a try that
# started a second before the deadline would otherwise end a minute past it, while the script's
# comments and store.go promise a read that ends inside the deadline. The timeout stand-in
# recorded the bound every client container was given, so the same run reads those bounds back:
# both are facts of one poll, and each run of it waits out its three real seconds.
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
# And the default deadline is what it was for an operator: against a free key the first try still
# gets the whole minute, and no try gets more.
fresh_env
if output=$(deploy_once); then
  fail 'deployer did not fail after the origin check rejected the deployment it read the schema for'
fi
first=$(grep -o '^timeout [0-9]* docker run ' "$argv" | awk 'NR == 1 {print $2}' || true)
if ((first < 1 || first > 60)); then
  fail "the first try for the migration key was given $first seconds, not the minute the default deadline leaves it"
fi
printf 'PASS: %s\n' 'against a free key the first try gets at most the minute the default deadline leaves'

# A try reads the clock once, and its deadline test and its bound both use that one reading. A
# clock can reach the deadline between two reads. A try that read it twice would then pass the
# test and get a bound of 0, which pg_client reads as unbounded. Here the deployer's clock moves
# one second each time one of its commands reads SECONDS. Bash runs the file in BASH_ENV before
# the deployer's script. That file unsets SECONDS, so SECONDS is a plain variable, and its DEBUG
# trap sets SECONDS before each command that reads it. Under a four-second deadline the three
# tries read seconds 1, 2 and 3, and get 3, 2 and 1 seconds. Second 4 ends the poll. A try that
# read the clock twice would pass the test at second 3 and then read second 4 for its bound.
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
# The accepted shape splits as intended: each allowed query key, the highest port, a URL with no
# port, escapes that decode to reserved characters or to multi-byte UTF-8, and a URL with no
# password at all. The clients get the URL without its password as their last argument, the
# password reaches the fake libpq only as PGPASSWORD, and the deploy goes on (here to the origin
# check's rollback).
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
    [[ $(awk -v url="$case_client_url" '$NF == url' "$argv" | wc -l) -ne 3 ]] ||
    { [[ -n "$case_password" ]] && grep -qF -- "$case_password" "$argv"; }; then
    fail "deployer did not hand the clients $case_client_url, with the password as PGPASSWORD alone"
  fi
  printf 'PASS: %s\n' "DATABASE_URL $case_url reaches the origin check, and each client gets $case_client_url with the password as PGPASSWORD alone"
done

# Compose prints a value's `$` doubled in `config --format json`; the deployer halves it back. An
# origin written `x$$y` in the .env, which Compose reads as `x$y`, is the origin the login check
# expects, with one `$`.
fresh_env
# shellcheck disable=SC2016
with_line DISPATCH_SERVER_URL 'DISPATCH_SERVER_URL=http://browser.test:8766/x$$y'
output=$(deploy_once) || true
[[ "$output" == *"expected 'http://browser.test:8766/x\$y/auth/callback'"* ]] ||
  fail 'deployer did not read a $ in DISPATCH_SERVER_URL as Compose gives it to the container'
printf 'PASS: %s\n' "a \$\$ in DISPATCH_SERVER_URL is read as one \$, as Compose gives it to the container"

# A failed pull changes nothing: the previous image still serves, so there is nothing to stop or
# restart, and the next pass tries the pull again.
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
# The deployer selects the main commit whose image `latest` names (its revision annotation),
# not the newest commit with any published image.
manifests="$root/manifests"
mkdir -p "$manifests"
export AUTODEPLOY_TEST_MANIFESTS="$manifests"
export AUTODEPLOY_TEST_COMMITS="newer-image new-image"

# An off-main build overwrote the SHA tag for new-image. latest promotes different bytes.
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
expected=$(printf 'inspect example.test/dispatch:latest\npull %s -> %s\nup %s -> %s' \
  "$promoted_image" "$promoted_digest" "$promoted_image" "$promoted_digest")
[[ $(<"$registry_log") == "$expected" ]] ||
  fail "expected one latest inspection and pull/up of $promoted_image; registry requests: $(<"$registry_log")"
if [[ "$output" == *"deployed new-image ("* ]]; then
  printf 'PASS: %s\n' 'deployer selects the commit latest names (new-image), not the newest published (newer-image)'
else
  fail "deployer did not deploy new-image; output: $output"
fi
grep -Fxq "ENVOY_IMAGE_TAG=new-image@$promoted_digest" "$compose/.env" ||
  fail 'deployer did not persist the promoted image reference'
[[ $(compose_dispatch_image) == "$promoted_image" ]] ||
  fail 'Compose did not select the exact promoted image from the persisted reference'
printf 'PASS: pull, up, and Compose reading the persisted ref select %s\n' "$promoted_image"
# The deployer must not have tried newer-image at all.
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

# The digest's colon must not make the next retry lose the previous reference's recorded schema.
if output=$(AUTODEPLOY_TEST_MIGRATE_TO=113 deploy_once); then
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

# Restore defaults.
export AUTODEPLOY_TEST_MANIFESTS="$default_manifests"
unset AUTODEPLOY_TEST_COMMITS
}

# Each group runs as the function group_ and its name with each - as _. A group_ function the list
# at the top does not name would never run, and a group the list names with no function would run
# no case: either fails here, by name.
listed_functions=' '
for listed in "${group_names[@]}"; do
  declare -F "group_${listed//-/_}" >/dev/null ||
    fail "autodeploy_test: the group $listed has no function group_${listed//-/_}, so it would run no case"
  listed_functions+="group_${listed//-/_} "
done
for defined in $(compgen -A function group_); do
  [[ "$listed_functions" == *" $defined "* ]] ||
    fail "autodeploy_test: the function $defined is no group the list at the top of autodeploy_test.sh names, so no run calls it"
done
# The group the argument names, called as a plain command, so set -e holds inside it.
"group_${group//-/_}"
clients_bounded
printf 'PASS: %s: every database client container its cases ran had a bound of at least one second\n' "$group"
