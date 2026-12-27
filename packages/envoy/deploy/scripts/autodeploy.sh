#!/usr/bin/env bash
set -euo pipefail

POLL="${POLL:-300}"
REPO="${REPO:-/home/ubuntu/.worktrees/legion/dn-an}"
COMPOSE_PROJECT="${COMPOSE_PROJECT:-envoy-dispatch}"
COMPOSE_DIR="${COMPOSE_DIR:-$REPO/packages/envoy/deploy/compose}"
BACKUPS="${BACKUPS:-/home/ubuntu/tmp/dispatch-backups}"
IMAGE="${IMAGE:-ghcr.io/cybermonklabs/legion/envoy}"
COMPOSE_FILE="$COMPOSE_DIR/dispatch.compose.yml"
PG_DUMP_IMAGE="${PG_DUMP_IMAGE:-postgres:16.11-alpine}"
SCHEMA_READ_DEADLINE="${SCHEMA_READ_DEADLINE:-60}"

env_stage=
if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  case "$*" in
    "")
      once=false
      ;;
    --once)
      once=true
      ;;
    --installation-env)
      printf '%s\n' "$COMPOSE_DIR/.env"
      exit 0
      ;;
    *)
      printf 'usage: %s [--once | --installation-env]\n' "$0" >&2
      exit 2
      ;;
  esac
  trap 'rm -f -- "${env_stage:-}"' EXIT
fi

unset ENVOY_IMAGE_TAG

exec 3>&1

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


config_failed() {
  if (($1 == 124)); then
    log "docker compose config did not answer within 60 s; run \`$3\` to see why; $4" >&3
  elif ! docker compose version >/dev/null 2>&1; then
    log "docker compose cannot run (docker compose version failed); the deployer reads Dispatch's settings through Compose's own configuration; $4" >&3
  else
    log "Compose refused $COMPOSE_FILE with the env file in $COMPOSE_DIR: $(compose_refusal "$2" "$1" "$3"); $4" >&3
  fi
}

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

deployed_tag() {
  local value
  value=$(compose_values "$1" ENVOY_IMAGE_TAG) || return 1
  printf '%s' "${value#=}"
}

env_file() {
  local env_path="$COMPOSE_DIR/.env" stage_prefix=".env.stage." mode status=0
  case $1 in
    sweep)
      find "$COMPOSE_DIR" -maxdepth 1 -type f -user "$(id -u)" -name "$stage_prefix*" -mmin +1 -delete
      ;;
    set)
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

declare -A resolved=()
token_dir_refusal=
resolved_settings() {
  local sha=$1 image_ref=$2 err answer values value i=0 status command
  local -a names=(DISPATCH_SERVER_URL ENVOY_ACCOUNT_GOOGLE_AUDIENCE ENVOY_ACCOUNT_TOKEN_FILE ENVOY_ACCOUNT_TOKEN_DIR DATABASE_URL DISPATCH_PORT)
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
  token_dir_refusal=$(dispatch_token_refusal <<<"$answer")
  return 0
}

python3_ready() {
  if ! command -v python3 >/dev/null; then
    log "python3 is not on PATH; the deployer reads Dispatch's settings from docker compose config with it; $1"
    return 1
  fi
}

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
  userinfo="${1#*://}"
  userinfo="${userinfo%%@*}"
  if [[ "$userinfo" == *:* ]]; then
    password="${userinfo#*:}"
  fi
  printf -v db_password '%b' "${password//%/\\x}"
  if ! printf '%s' "$db_password" | iconv -f UTF-8 -t UTF-8 >/dev/null 2>&1; then
    return 1
  fi
  db_url="${1%%://*}://${userinfo%%:*}@${1#*@}"
}

pg_client() {
  PGPASSWORD="$db_password" DATABASE_URL="$db_url" timeout "$1" \
    docker run --init --rm --network "${PG_CLIENT_NETWORK:-host}" -e PGPASSWORD -e DATABASE_URL "$PG_DUMP_IMAGE" sh -c "$2"
}

schema_applied() {
  local sql answer versions line count max digest deadline try now left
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
    now=$SECONDS
    ((now < deadline && try++ < 60)) || return 1
    left=$((deadline - now))
    ((left > 60)) && left=60
    answer=$(pg_client "$left" "$sql" 2>/dev/null) ||
      return
    [[ "$answer" == t || "$answer" == t$'\n'* ]] && break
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

schema_changed() {
  local baseline="$1"
  local now="$2"
  if [[ "$baseline" == *-* ]]; then
    [[ "$now" != "$baseline" ]]
    return
  fi
  ((${now%%-*} > baseline))
}

schema_label() {
  local rest
  if [[ "$1" == *-* ]]; then
    rest="${1#*-}"
    printf '%s (%s applied)\n' "${1%%-*}" "${rest%%-*}"
  else
    printf '%s\n' "$1"
  fi
}

newest_published_main() {
  local tip sha fetched latest latest_digest latest_sha
  local LC_ALL=C
  if ! fetched=$(jj -R "$REPO" git fetch 2>&1 >/dev/null); then
    log "could not fetch origin: ${fetched//$'\n'/ }; not deploying" >&3
    return 1
  fi
  if ! tip=$(jj --ignore-working-copy -R "$REPO" bookmark list --all-remotes 'exact:main' \
    -T 'if(remote == "origin" && present && !conflict, added_targets.map(|c| c.commit_id()).join("\n") ++ "\n")'); then
    log "could not read origin's main bookmark; not deploying" >&3
    return 1
  fi
  if [[ ! "$tip" =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]]; then
    log "origin's main bookmark has no single unconflicted tip; not deploying" >&3
    return 1
  fi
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
  local base="$2"
  local host="${origin#http://}"
  host="${host#https://}"
  curl -s --max-time 30 -o /dev/null -w '%{redirect_url}' -H "Host: $host" "$base/auth/start" |
    python3 -c 'import sys, urllib.parse as u; query = u.parse_qs(u.urlparse(sys.stdin.read()).query); print(query.get("redirect_uri", [""])[0])'
}

wait_for_health() {
  local base="$1"
  local attempt
  for ((attempt = 0; attempt < 30; attempt++)); do
    sleep 3
    if curl -sf --max-time 3 "$base/healthz" |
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
  if ! wait_for_health "http://127.0.0.1:$dispatchPort"; then
    log "rollback to $previous did not become healthy within 90s"
    return 1
  fi
}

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
  flock 9 || {
    log "could not take the deployment lock on $COMPOSE_DIR; not deploying ${1%@*}"
    return 1
  }
  deploy_alone "$@"
} 9<"$COMPOSE_DIR"

deploy_alone() {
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
  local held
  local installation

  previous=$2
  held=$(compose_values "not deploying $sha" ENVOY_IMAGE_TAG ENVOY_INSTALLATION_STATE) || return 1
  { IFS= read -r held && IFS= read -r installation; } <<<"$held"
  if [[ "$installation" != "=" || "$held" != "=$previous" ]]; then
    log "the env file in $COMPOSE_DIR changed while this deploy waited for the deployment lock; not deploying $sha"
    return 1
  fi
  resolved_settings "$sha" "$image_ref" || return 1
  origin=${resolved[DISPATCH_SERVER_URL]}
  if [[ -z "$origin" ]]; then
    log "Compose resolves DISPATCH_SERVER_URL empty from the env file in $COMPOSE_DIR; not deploying $sha"
    return 1
  fi
  if [[ -z "${resolved[ENVOY_ACCOUNT_GOOGLE_AUDIENCE]}${resolved[ENVOY_ACCOUNT_TOKEN_FILE]}${resolved[ENVOY_ACCOUNT_TOKEN_DIR]}" ]]; then
    log "Compose resolves no ENVOY_ACCOUNT_GOOGLE_AUDIENCE, ENVOY_ACCOUNT_TOKEN_DIR or ENVOY_ACCOUNT_TOKEN_FILE from the env file in $COMPOSE_DIR, and Dispatch refuses to start without its identity at the Envoy listener (see packages/envoy/deploy/README.md, \"Dispatch's identity at the Envoy listener\"); not deploying $sha"
    return 1
  fi
  if [[ -n "$token_dir_refusal" ]]; then
    log "$token_dir_refusal; not deploying $sha"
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
  mkdir -p "$BACKUPS"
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
  if ! wait_for_health "http://127.0.0.1:$dispatchPort"; then
    log "deployed $sha but /healthz did not answer 200 with NATS connected within 90s"
    roll_back_or_stop "$sha" "$previous" "$baseline" "$dispatchPort"
    return 1
  fi
  redirect=$(oauth_redirect_uri "$origin" "http://127.0.0.1:$dispatchPort")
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

update_installation() {
  local state="$1" image_ref="$2" sha="${2%@*}" facts lifecycle current current_sha
  facts=$(python3 -c '
import json, sys
state = json.load(open(sys.argv[1], encoding="utf-8"))
print(state["release_dir"])
print(state["dispatch_image"])
' "$state") || {
    log "could not read the installation $state; not deploying $sha"
    return 1
  }
  { IFS= read -r lifecycle && IFS= read -r current; } <<<"$facts"
  if [[ "$current" == "$image_ref" || "$current" == "$sha" ]]; then
    return 0
  fi
  current_sha=${current%@*}
  if [[ ! "$current_sha" =~ ^[0-9a-f]{40}$ ]]; then
    current_sha=$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$IMAGE:$current") || current_sha=
  fi
  if [[ -z "$current_sha" ]] || ! jj --ignore-working-copy -R "$REPO" log --no-graph -T 'commit_id ++ "\n"' \
    -r "ancestors(commit_id(\"$sha\")) & commit_id(\"$current_sha\")" | grep -qx "$current_sha"; then
    log "the installed Dispatch runs $current, which is no ancestor of $sha; not deploying $sha over it"
    return 0
  fi
  log "main has a newer published image: $image_ref (deployed $current)"
  "$lifecycle/single-node.sh" update --state-file "$state" --image-tag "$image_ref" --from-updater
}

run_once() {
  local image_ref sha deployed recorded values installation
  if image_ref=$(newest_published_main); then
    sha=${image_ref%@*}
    python3_ready "not deploying $sha" || return 1
    values=$(compose_values "could not read the deployed ENVOY_IMAGE_TAG; not deploying $sha" ENVOY_IMAGE_TAG ENVOY_IMAGE_SCHEMA ENVOY_INSTALLATION_STATE) || return 1
    { IFS= read -r deployed && IFS= read -r recorded && IFS= read -r installation; } <<<"$values"
    if [[ "$installation" != "=" ]]; then
      update_installation "${installation#=}" "$image_ref"
      return
    fi
    deployed=${deployed#=}
    if [[ "$deployed" != "$image_ref" && "$deployed" != "$sha" ]]; then
      log "main has a newer published image: $image_ref (deployed $deployed)"
      deploy "$image_ref" "$deployed" "${recorded#=}"
    fi
  fi
}

if [[ "${BASH_SOURCE[0]}" != "$0" ]]; then
  return 0
fi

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
