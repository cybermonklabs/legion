# shellcheck shell=bash disable=SC2034,SC2154

with_line() {
  grep -v "^$1=" "$compose/.env" >"$compose/.env.new"
  printf '%s\n' "$2" >>"$compose/.env.new"
  mv "$compose/.env.new" "$compose/.env"
}
identity_refusal=ENVOY_ACCOUNT_GOOGLE_AUDIENCE
fresh_env
database_url=$(sed -n 's/^DATABASE_URL=//p' "$compose/.env")
[[ -n "$database_url" ]] || fail 'fresh_env wrote no DATABASE_URL'

env_spelling_rows() {
local first=$1 last=$2 row=1
for setting in \
  "ENVOY_ACCOUNT_GOOGLE_AUDIENCE|envoy-listener|$identity_refusal|-" \
  "ENVOY_ACCOUNT_TOKEN_FILE|/srv/dispatch/token|$identity_refusal|ENVOY_ACCOUNT_GOOGLE_AUDIENCE" \
  "DISPATCH_SERVER_URL|http://browser.test:8766|DISPATCH_SERVER_URL|-" \
  "DATABASE_URL|$database_url|DATABASE_URL|-"; do
  IFS='|' read -r name value refusal drop <<<"$setting"
  for spelling in "$name=\"\"" "$name=\"\${AUTODEPLOY_TEST_UNSET:-}\"" "export $name=$value" \
    "$name=$value # a note" "$name=\${AUTODEPLOY_TEST_VALUE}"; do
    row=$((row + 1))
    ((row >= first && row <= last)) || continue
    fresh_env
    [[ "$drop" == - ]] || sed -i "/^$drop=/d" "$compose/.env"
    with_line "$name" "$spelling"
    case "$spelling" in
      *=\"\" | *UNSET*)
        if output=$(deploy_once); then
          fail "deployer deployed with $spelling, which Compose resolves empty"
        fi
        no_secret "the refusal of $name resolved empty"
        if [[ "$output" != *"$refusal"*"not deploying new-image"* ]]; then
          fail "deployer did not refuse $spelling, which Compose resolves empty, naming $name"
        fi
        if [[ -s "$log" ]] || grep -q '^pg_dump ' "$argv"; then
          fail "deployer backed up or ran compose with $spelling, which Compose resolves empty"
        fi
        printf -v resolution 'empty, is refused before the backup, naming %s' "$refusal"
        ;;
      *)
        output=$(AUTODEPLOY_TEST_VALUE="$value" deploy_once) || true
        if [[ "$output" == *"$refusal"*"not deploying"* ]] || ! grep -q '^pg_dump ' "$argv"; then
          fail "deployer did not go on to its backup with $spelling, which Compose resolves to $value"
        fi
        printf -v resolution 'to %s, goes on to the backup' "$value"
        ;;
    esac
    printf 'PASS: %s\n' "$spelling, which Compose resolves $resolution"
  done
done
((row == 21)) || fail "env_spelling_rows: the loop's cases are rows 2 to $row, and the env-spellings groups run 2 to 21, so a case would run in no group"
}

compose_resolves() {
  local name=$1
  shift
  (
    for assignment in "$@"; do
      export "${assignment?}"
    done
    unset ENVOY_IMAGE_TAG
    "$docker_direct" compose -f "$compose/dispatch.compose.yml" config --environment 2>/dev/null |
      awk -v key="$name=" 'index($0, key) == 1 && !found { print substr($0, length(key) + 1); found = 1 }'
  )
}
compose_dispatch_image() {
  "$docker_direct" compose -f "$compose/dispatch.compose.yml" config --format json |
    jq -er '.services.dispatch.image'
}
good_deploy() {
  local name=$1 tag written schema_read
  shift
  output=$(
    for assignment in "$@" AUTODEPLOY_TEST_REDIRECT=http://browser.test:8766/auth/callback; do
      export "${assignment?}"
    done
    deploy_once
  ) || true
  if [[ "$output" != *"deployed new-image ("* ]] || [[ "$output" == *"rolling back"* ]]; then
    fail "$name: a good deploy did not land, or was rolled back"
  fi
  tag=$(compose_resolves ENVOY_IMAGE_TAG "$@")
  [[ "$tag" == "$default_ref" ]] || fail "$name: Compose resolves ENVOY_IMAGE_TAG to '$tag' after the deploy, not '$default_ref'"
  [[ $(grep -cE '^[[:space:]]*(export[[:space:]]+)?ENVOY_IMAGE_TAG[[:space:]]*=' "$compose/.env") == 1 ]] ||
    fail "$name: more than one line sets ENVOY_IMAGE_TAG after the deploy"
  written=$(sed -n 's/^ENVOY_IMAGE_SCHEMA=//p' "$compose/.env")
  schema_read=$(compose_resolves ENVOY_IMAGE_SCHEMA "$@")
  [[ "$written" == old-image:* && "$schema_read" == "$written" ]] ||
    fail "$name: the deployer wrote ENVOY_IMAGE_SCHEMA=$written, and Compose resolves '$schema_read'"
}

group_env_spellings_1() {
fresh_env
sed -i '/^ENVOY_ACCOUNT_GOOGLE_AUDIENCE=/d' "$compose/.env"
if output=$(deploy_once); then
  fail 'deployer deployed with no identity for Dispatch in .env'
fi
if [[ "$output" != *ENVOY_ACCOUNT_GOOGLE_AUDIENCE* || "$output" != *ENVOY_ACCOUNT_TOKEN_FILE* || "$output" != *ENVOY_ACCOUNT_TOKEN_DIR* ]]; then
  fail 'deployer did not name all identity settings when it refused'
fi
if [[ -s "$log" ]] || grep -q '^pg_dump ' "$argv" ||
  [[ $(<"$compose/.env") != *"ENVOY_IMAGE_TAG=old-image"* ]]; then
  fail 'deployer backed up or ran compose with no identity for Dispatch in .env'
fi
printf 'PASS: %s\n' 'a .env with no identity is refused before the backup or any compose run'

env_spelling_rows 2 10
}

group_env_spellings_2() {
env_spelling_rows 11 21
}

group_env_reads() {
fresh_env
sed -i '/^NATS_URLS=/d' "$compose/.env"
if output=$(deploy_once); then
  fail 'deployer deployed with NATS_URLS missing, which Compose refuses'
fi
if [[ "$output" != *"Compose refused"*"NATS_URLS"*"not deploying new-image"* ]] ||
  [[ -s "$log" ]] || grep -q '^pg_dump ' "$argv"; then
  fail 'deployer did not refuse a configuration Compose refuses, by Compose'"'"'s own line, before its backup'
fi
printf 'PASS: %s\n' "NATS_URLS missing is refused before the backup by Compose's own line, naming NATS_URLS"
fresh_env
with_line DATABASE_URL "DATABASE_URL=\"postgres://dispatch:$password@db.test:5432/dispatch"
if output=$(deploy_once); then
  fail 'deployer deployed with a DATABASE_URL Compose cannot read'
fi
no_secret 'Compose'"'"'s refusal of a DATABASE_URL it cannot read'
[[ "$output" == *"not deploying new-image"* ]] || fail 'deployer did not refuse a DATABASE_URL Compose cannot read'
printf 'PASS: %s\n' "a DATABASE_URL that Compose cannot read is refused, with its password in no output and no process's arguments"

fresh_env
sed -i '/^NATS_URLS=/d' "$compose/.env"
with_line DISPATCH_PORT "DISPATCH_PORT=\${AUTODEPLOY_TEST_UNSET}"
if output=$(deploy_once); then
  fail 'deployer deployed with NATS_URLS missing behind a warning'
fi
[[ "$output" == *"a required variable is missing a value: NATS_URLS; not deploying new-image"* && "$output" != *level=warning* && "$output" != *AUTODEPLOY_TEST_UNSET* ]] ||
  fail 'deployer did not name NATS_URLS alone when Compose warned first'
printf 'PASS: %s\n' "NATS_URLS missing behind a \${...} warning is refused naming NATS_URLS alone, with no text of the warning"
for line in "DATABASE_URL=\"postgres://dispatch@db.test:5432/dispatch?password='se cret'" 'DISPATCH_AGENT_TOKEN="agent-token-CANARY-1234'; do
  fresh_env
  with_line "${line%%=*}" "$line"
  if output=$(deploy_once); then
    fail "deployer deployed with an unterminated quote: ${line%%=*}"
  fi
  if [[ "$output" == *cret* || "$output" == *CANARY* ]] ||
    [[ "$output" != *"docker compose config exited "[0-9]*"; its message is not shown"*"docker compose -p dispatch-test -f $compose/dispatch.compose.yml config"* ]]; then
    fail "deployer logged a value from Compose's refusal of ${line%%=*}, or no command to read it"
  fi
  printf 'PASS: %s\n' "an unterminated quote in ${line%%=*} logs no value and names the command that shows Compose's message"
done
fresh_env
if output=$(AUTODEPLOY_TEST_PYTHON_FAIL=1 deploy_once); then
  fail 'deployer deployed when python3 could not read the configuration'
fi
[[ "$output" == *"from docker compose config: python3 exited 3; could not read the deployed ENVOY_IMAGE_TAG; not deploying new-image"* && ! -s "$log" ]] ||
  fail 'deployer did not name the python3 failure'
printf 'PASS: %s\n' 'a python3 that cannot read the configuration is refused by name, before any compose run'
fresh_env
if output=$(AUTODEPLOY_TEST_CONFIG_TIMEOUT=1 deploy_once); then
  fail 'deployer deployed when docker compose config timed out'
fi
[[ "$output" == *"docker compose config did not answer within 60 s; run \`docker compose -p dispatch-test -f $compose/dispatch.compose.yml config\` to see why; could not read the deployed ENVOY_IMAGE_TAG; not deploying new-image"* && ! -s "$log" ]] ||
  fail 'deployer did not name the config timeout'
printf 'PASS: %s\n' 'a docker compose config that does not answer within 60 s is refused by name, with the command to run'

fresh_env
if output=$(AUTODEPLOY_TEST_ENV_READ_FAIL=1 deploy_once); then
  fail 'deployer deployed when it could not read the deployed tag'
fi
if [[ "$output" != *"docker compose config exited 1; its message is not shown"*"could not read the deployed ENVOY_IMAGE_TAG; not deploying new-image"* ]] ||
  [[ "$output" == *"resolves no ENVOY_IMAGE_TAG"* || -s "$log" ]] || grep -q '^pg_dump ' "$argv"; then
  fail 'deployer did not refuse a failed read of the deployed tag by name, before its backup'
fi
printf 'PASS: %s\n' 'a failed read of the deployed tag is refused by name before the backup, and never read as no tag'

fresh_env
output=$(AUTODEPLOY_TEST_ENV_READ_FAIL=1 test_stderr_fd=4 deploy_once 4>"$root/stderr") || true
if [[ "$output" != *"could not read the deployed ENVOY_IMAGE_TAG; not deploying new-image"* ||
  "$(<"$root/stderr")" == *"could not read the deployed ENVOY_IMAGE_TAG"* ]]; then
  fail "deployer did not log the failed read of the deployed tag on its standard output; its standard error held: $(<"$root/stderr")"
fi
printf 'PASS: %s\n' 'the failed read of the deployed tag is logged on standard output, not on standard error'

fresh_env
test_real_docker=/bin/false
if output=$(deploy_once); then
  fail 'deployer deployed when docker compose cannot run'
fi
unset test_real_docker
if [[ "$output" != *"docker compose cannot run"*"not deploying new-image"* ]] ||
  [[ -s "$log" ]] || grep -q '^pg_dump ' "$argv"; then
  fail 'deployer did not refuse, by name and before its backup, when docker compose cannot run'
fi
printf 'PASS: %s\n' 'a docker compose that cannot run is refused by name before the backup'

fresh_env
with_line DISPATCH_PORT 'DISPATCH_PORT="8766"'
good_deploy 'DISPATCH_PORT="8766"'
printf 'PASS: %s\n' 'DISPATCH_PORT="8766" is read as Compose resolves it, and a good deploy lands'
fresh_env
with_line DISPATCH_PORT "DISPATCH_PORT=\${PORT_FROM_SHELL}"
# shellcheck disable=SC2016
good_deploy 'DISPATCH_PORT=${PORT_FROM_SHELL}' PORT_FROM_SHELL=9123 AUTODEPLOY_TEST_PORT=9123
printf 'PASS: %s\n' "DISPATCH_PORT=\${PORT_FROM_SHELL} is read from the deployer's environment as Compose resolves it, and a good deploy lands"
fresh_env
with_line ENVOY_IMAGE_TAG 'export ENVOY_IMAGE_TAG="old-image"'
good_deploy 'export ENVOY_IMAGE_TAG="old-image"'
[[ "$output" == *"(deployed old-image)"* ]] || fail 'the deployer did not read export ENVOY_IMAGE_TAG="old-image" as old-image'
printf 'PASS: %s\n' 'export ENVOY_IMAGE_TAG="old-image" is read as old-image, and the deploy leaves one line with the pinned reference'
fresh_env
with_line DISPATCH_PORT 'DISPATCH_PORT=not-a-port'
if output=$(deploy_once); then
  fail 'deployer deployed with DISPATCH_PORT=not-a-port'
fi
if [[ "$output" != *"DISPATCH_PORT to 'not-a-port'"*"not deploying new-image"* || -s "$log" ]] ||
  grep -q '^pg_dump ' "$argv"; then
  fail 'deployer did not refuse DISPATCH_PORT=not-a-port before its backup'
fi
printf 'PASS: %s\n' 'DISPATCH_PORT=not-a-port is refused before the backup'
}

group_token_directories() {
mkdir -m 0755 "$root/nats-token-dir" "$root/account-token-dir" "$root/empty-token-dir" "$root/absolute-link-dir"
printf 'account.token.CANARY\n' >"$root/absolute-link-dir/token.1"
chmod 0644 "$root/absolute-link-dir/token.1"
ln -s "$root/absolute-link-dir/token.1" "$root/absolute-link-dir/token"
printf 'nats.token.CANARY\n' >"$root/nats-token-dir/token"
printf 'account.token.CANARY\n' >"$root/account-token-dir/token"
chmod 0644 "$root/nats-token-dir/token" "$root/account-token-dir/token"
ln -s "$root/nats-token-dir" "$root/nats-alias"
make_test_compose "${DOCKER_COMPOSE_2_12_2:-}" 2.12.2 "$root/docker-2.12" ||
  fail 'UNKNOWN: could not run the declared Compose 2.12.2 binary'
for test_real_docker in "$docker_direct" "$root/docker-2.12"; do
  for name in DISPATCH_NATS_TOKEN_DIR ENVOY_ACCOUNT_TOKEN_DIR; do
    while IFS='|' read -r value why; do
      fresh_env
      with_line "$name" "$name=$value"
      if output=$(deploy_once); then
        fail "deployer deployed with a $name that $why"
      fi
      if [[ "$output" != *"$name"*"$why"*"not deploying new-image"* || "$output" == *"$value"* || "$output" == *CANARY* || -s "$log" ]] ||
        grep -q '^pg_dump ' "$argv" || [[ "$(<"$compose/.env")" != *ENVOY_IMAGE_TAG=old-image* ]]; then
        fail "deployer did not refuse a $name that $why by its name alone, before its backup"
      fi
      printf 'PASS: %s\n' "a $name that $why is refused before the backup, without its value"
    done <<EOF
pasted.token.TOKEN-DIR-CANARY|is not an existing directory
$root/no-such-directory|is not an existing directory
$root/empty-token-dir|holds no token, or a token link that leads to nothing
$root/absolute-link-dir|holds a link with an absolute target
EOF
  done
  for value in "$root/nats-token-dir/../nats-token-dir" "$root/nats-alias"; do
    fresh_env
    with_line DISPATCH_NATS_TOKEN_DIR "DISPATCH_NATS_TOKEN_DIR=$root/nats-token-dir"
    with_line ENVOY_ACCOUNT_TOKEN_DIR "ENVOY_ACCOUNT_TOKEN_DIR=$value"
    if output=$(deploy_once); then
      fail 'deployer deployed with same-inode token directories'
    fi
    [[ "$output" == *ENVOY_ACCOUNT_TOKEN_DIR*"same directory"*DISPATCH_NATS_TOKEN_DIR*"not deploying new-image"* &&
      "$output" != *"$root"* && "$output" != *CANARY* && ! -s "$log" ]] && ! grep -q '^pg_dump ' "$argv" ||
      fail 'same-inode conflict did not refuse before the backup without input values'
  done
  fresh_env
  with_line ENVOY_ACCOUNT_TOKEN_DIR "ENVOY_ACCOUNT_TOKEN_DIR=$root/account-token-dir"
  with_line ENVOY_ACCOUNT_TOKEN_FILE 'ENVOY_ACCOUNT_TOKEN_FILE=pasted.file.CANARY'
  if output=$(deploy_once); then
    fail 'deployer deployed with both account host inputs'
  fi
  [[ "$output" == *ENVOY_ACCOUNT_TOKEN_DIR*"conflicts with"*ENVOY_ACCOUNT_TOKEN_FILE*"not deploying new-image"* &&
    "$output" != *"$root/account-token-dir"* && "$output" != *CANARY* && ! -s "$log" ]] && ! grep -q '^pg_dump ' "$argv" ||
    fail 'account host input conflict was not refused before the backup without values'

  fresh_env
  with_line ENVOY_ACCOUNT_GOOGLE_AUDIENCE ENVOY_ACCOUNT_GOOGLE_AUDIENCE=
  with_line ENVOY_ACCOUNT_TOKEN_DIR "ENVOY_ACCOUNT_TOKEN_DIR=$root/account-token-dir"
  with_line DISPATCH_NATS_TOKEN_DIR "DISPATCH_NATS_TOKEN_DIR=$root/nats-token-dir"
  good_deploy 'distinct token directories and directory-only listener identity'
  fresh_env
  with_line ENVOY_ACCOUNT_GOOGLE_AUDIENCE ENVOY_ACCOUNT_GOOGLE_AUDIENCE=
  with_line ENVOY_ACCOUNT_TOKEN_DIR "ENVOY_ACCOUNT_TOKEN_DIR=$root/account-token-dir"
  if output=$(ENVOY_ACCOUNT_TOKEN_DIR= deploy_once); then
    fail 'deployer deployed when the shell cleared its only directory identity'
  fi
  [[ "$output" == *ENVOY_ACCOUNT_TOKEN_DIR*"without its identity"*"not deploying new-image"* && ! -s "$log" ]] && ! grep -q '^pg_dump ' "$argv" ||
    fail 'the shell-cleared directory identity did not refuse before the backup'

  fresh_env
  with_line ENVOY_ACCOUNT_GOOGLE_AUDIENCE ENVOY_ACCOUNT_GOOGLE_AUDIENCE=
  with_line ENVOY_ACCOUNT_TOKEN_DIR "export ENVOY_ACCOUNT_TOKEN_DIR=\${AUTODEPLOY_TEST_ACCOUNT_DIR}"
  good_deploy 'a directory identity resolved from the shell' AUTODEPLOY_TEST_ACCOUNT_DIR="$root/account-token-dir"

  fresh_env
  with_line ENVOY_ACCOUNT_TOKEN_DIR "ENVOY_ACCOUNT_TOKEN_DIR=$root/no-such-directory"
  with_line ENVOY_ACCOUNT_TOKEN_FILE 'ENVOY_ACCOUNT_TOKEN_FILE=/srv/legacy-token'
  good_deploy 'the shell clears the directory and keeps the legacy identity' ENVOY_ACCOUNT_TOKEN_DIR=
  fresh_env
  with_line ENVOY_ACCOUNT_TOKEN_FILE 'ENVOY_ACCOUNT_TOKEN_FILE=/srv/legacy-token'
  good_deploy 'the shell supplies the directory and clears the legacy input' \
    ENVOY_ACCOUNT_TOKEN_DIR="$root/account-token-dir" ENVOY_ACCOUNT_TOKEN_FILE=
  for line in 'ENVOY_ACCOUNT_TOKEN_DIR=' '# no ENVOY_ACCOUNT_TOKEN_DIR'; do
    fresh_env
    with_line ENVOY_ACCOUNT_TOKEN_DIR "$line"
    good_deploy 'an empty or unset account directory with Google identity'
  done
done
unset test_real_docker
printf 'PASS: %s\n' 'both Compose versions refuse invalid and shared directories and conflicting host inputs before the backup, accept distinct directories, and honor shell precedence'
}

group_env_writer_1() {
fresh_env
with_line ENVOY_IMAGE_TAG "ENVOY_IMAGE_TAG='old-image' # the tag that serves"
# shellcheck disable=SC2016 # the .env lines are written as the file holds them, `${...}` unexpanded
with_line DISPATCH_SERVER_URL 'DISPATCH_SERVER_URL="${AUTODEPLOY_TEST_ORIGIN}"'
with_line DATABASE_URL "DATABASE_URL=\"$database_url\""
# shellcheck disable=SC2016
with_line DISPATCH_PORT 'DISPATCH_PORT="${AUTODEPLOY_TEST_PORT_VALUE}" # the port'
with_line ENVOY_ACCOUNT_GOOGLE_AUDIENCE "export ENVOY_ACCOUNT_GOOGLE_AUDIENCE='envoy-listener'"
good_deploy 'a .env whose every raw value differs from Compose'"'"'s resolution' \
  AUTODEPLOY_TEST_ORIGIN=http://browser.test:8766 AUTODEPLOY_TEST_PORT_VALUE=9124 AUTODEPLOY_TEST_PORT=9124
printf 'PASS: %s\n' "a .env whose every raw value differs from Compose's resolution lands a good deploy, so only Compose's reading is read"

fresh_env
good_deploy 'a deployer started with ENVOY_IMAGE_TAG=old-image exported' ENVOY_IMAGE_TAG=old-image
: >"$log"
: >"$argv"
output=$(export ENVOY_IMAGE_TAG=old-image; deploy_once) || true
if [[ "$output" == *"main has a newer published image"* || -s "$log" ]] || grep -q '^pg_dump ' "$argv"; then
  fail 'a deployer started with ENVOY_IMAGE_TAG exported deployed the same image again on its next pass'
fi
printf 'PASS: %s\n' 'a deployer started with ENVOY_IMAGE_TAG=old-image exported deploys once, and its next pass deploys nothing'

fresh_env
target="$root/.env.target"
mv "$compose/.env" "$target"
chmod 600 "$target"
ln -s "$target" "$compose/.env"
good_deploy 'a .env symlink whose 0600 target keeps the replacement private'
[[ ! -L "$compose/.env" && "$(stat -c %a "$compose/.env")" == 600 && "$(stat -c %a "$target")" == 600 ]] ||
  fail "the 0600 target of a symlinked .env did not keep its replacement private: .env=$(stat -c %a "$compose/.env"), target=$(stat -c %a "$target")"
printf 'PASS: %s\n' 'a .env symlink to a file of mode 0600 is replaced by a file of mode 0600, and the target keeps 0600'

fresh_env
running="$compose/.env.stage.running"
printf 'keep\n' >"$running"
deploy_once >/dev/null 2>&1 || true
[[ -f "$running" ]] || fail 'the start swept a fresh staging file a concurrent writer may still use'
touch -d '2 minutes ago' "$running"
deploy_once >/dev/null 2>&1 || true
[[ ! -e "$running" ]] || fail 'the start did not sweep a staging file older than one minute'
printf 'PASS: %s\n' 'a start keeps a staging file younger than a minute and deletes one older than a minute'

fresh_env
AUTODEPLOY_TEST_KILL_AT_ENV_MV=1 deploy_once >/dev/null 2>&1 || true
read -r _ staged staged_mode < <(grep '^mv-source ' "$argv" | head -n 1) ||
  fail 'UNKNOWN: the deployer reached no move onto the env file, so nothing of its write was judged'
[[ "$(dirname "$staged")" == "$compose" && "$(basename "$staged")" == .env.stage.?????? ]] ||
  fail "the deployer staged the env file's new contents at $staged, not $compose/.env.stage.XXXXXX"
[[ "$staged_mode" == 600 ]] || fail "the staging file's mode was $staged_mode, want 600"
[[ -f "$staged" ]] || fail 'UNKNOWN: a deployer killed by SIGKILL at its rename left no staging file, so the sweep was not judged'
printf 'keep\n' >"$compose/env.stage.keep"
printf 'keep\n' >"$compose/.env.staged"
mkdir -p "$compose/.env.stage.dir"
touch -d '2 minutes ago' "$staged"
deploy_once >/dev/null 2>&1 || true
[[ ! -e "$staged" ]] || fail "the next start did not remove the staging file a killed deployer left: $staged"
[[ -f "$compose/env.stage.keep" && -f "$compose/.env.staged" && -d "$compose/.env.stage.dir" ]] ||
  fail 'the start removed a file or directory of COMPOSE_DIR other than a regular .env.stage.* file'
rm -rf "$compose/env.stage.keep" "$compose/.env.staged" "$compose/.env.stage.dir"
printf 'PASS: %s\n' 'a deployer killed by SIGKILL at its rename leaves one mode-0600 staging file, and the next start deletes it and nothing else'
}

group_env_writer_2() {
fresh_env
AUTODEPLOY_TEST_TERM_AT_ENV_MV=1 deploy_once >/dev/null 2>&1 || true
grep -q '^mv-source ' "$argv" || fail 'UNKNOWN: the deployer reached no move onto the env file under TERM'
left=$(find "$compose" -maxdepth 1 -name '.env.stage.*' | head -n 1)
[[ -z "$left" ]] || fail "a deployer stopped by TERM at its rename left its staging file: $left"
printf 'PASS: %s\n' 'a deployer stopped by TERM at its rename leaves no staging file'

fresh_env
output=$(AUTODEPLOY_TEST_REDIRECT=http://browser.test:8766/auth/callback deploy_once) || true
[[ "$output" == *"deployed new-image ("* ]] ||
  fail 'UNKNOWN: the deploy before the poll did not land, so the stop was not judged'
POLL=3600 AUTODEPLOY_TEST_SLEEP_REAL=1 run_deployer >"$root/poll.out" 2>&1 &
job=$!
poll_sleep=
deadline=$((SECONDS + 30))
while ((SECONDS < deadline)); do
  for pid in "$job" $(pgrep -P "$job" || true); do
    poll_sleep=$(pgrep -P "$pid" -x sleep) && break 2
  done
  sleep 0.1
done
if [[ -z "$poll_sleep" ]]; then
  tree=()
  descendants() {
    local pid=$1 child
    for child in $(pgrep -P "$pid" || true); do
      descendants "$child"
      tree+=("$child")
    done
  }
  descendants "$job"
  for pid in "${tree[@]}"; do
    kill "$pid" 2>/dev/null || true
  done
  kill "$job" 2>/dev/null || true
  wait "$job" || true
  alive=()
  for pid in "${tree[@]}"; do
    gone=$((SECONDS + 5))
    while state=$(ps -o stat= -p "$pid") && [[ ${state// /} != Z* ]] && ((SECONDS < gone)); do
      sleep 0.1
    done
    if state=$(ps -o stat= -p "$pid") && [[ ${state// /} != Z* ]]; then
      alive+=("$pid")
    fi
  done
  left=
  ((${#alive[@]} == 0)) || left=" (and the give-up left process(es) ${alive[*]} running)"
  fail "UNKNOWN: the deployer reached no poll within 30 s, so its stop was not judged$left; its output: $(<"$root/poll.out")"
fi
deployer=$(ps -o ppid= -p "$poll_sleep" | tr -d ' ')
kill -TERM "$deployer"
stopped=false
termed=$SECONDS
deadline=$((SECONDS + 120))
while ((SECONDS <= deadline)); do
  state=$(ps -o stat= -p "$deployer") || { stopped=true; break; }
  [[ ${state// /} != Z* ]] || { stopped=true; break; }
  sleep 0.1
done
$stopped || kill -KILL "$deployer" 2>/dev/null || true
kill "$poll_sleep" 2>/dev/null || true
wait "$job" || true
$stopped || fail "a deployer stopped by TERM while it waited out its hour's poll was still running $((SECONDS - termed)) s later"
printf 'PASS: %s\n' 'a deployer stopped by TERM while it waits out its poll stops at once'

other_fs=$(mktemp -d /dev/shm/autodeploy-test.XXXXXX) || fail 'UNKNOWN: no /dev/shm to put BACKUPS on another filesystem'
[[ "$(stat -c %d "$other_fs")" != "$(stat -c %d "$compose")" ]] ||
  fail 'UNKNOWN: /dev/shm is on the compose directory'"'"'s filesystem here, so the case was not judged'
fresh_env
with_line ENVOY_IMAGE_SCHEMA 'ENVOY_IMAGE_SCHEMA=old-image:5'
good_deploy 'the schema recorded for the serving tag and BACKUPS on another filesystem' test_backups="$other_fs"
rm -rf "$other_fs"
printf 'PASS: %s\n' 'a deploy with BACKUPS on another filesystem than the env file lands with its tag written'

make_test_compose "${DOCKER_COMPOSE_2_12_2:-}" 2.12.2 "$root/docker-2.12" ||
  fail 'UNKNOWN: could not run the declared Compose 2.12.2 binary'
fresh_env
test_real_docker="$root/docker-2.12"
good_deploy 'a deploy through Compose 2.12.2'
unset test_real_docker
printf 'PASS: %s\n' 'a good deploy lands through the declared Compose 2.12.2 binary'
}

