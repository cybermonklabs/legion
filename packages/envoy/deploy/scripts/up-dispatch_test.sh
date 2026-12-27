#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
# shellcheck source=SCRIPTDIR/compose-2.12.2_test.sh
. "$here/compose-2.12.2_test.sh"
docker_direct="$root/docker-direct"
make_test_compose "${DOCKER_COMPOSE_2_40_3:-}" 2.40.3 "$docker_direct"
mkdir -p "$root/deploy/scripts" "$root/deploy/compose" "$root/bin"
cp "$here/up-dispatch.sh" "$here/compose-refusal.sh" "$root/deploy/scripts/"
cp "$here/../compose/dispatch.compose.yml" "$root/deploy/compose/"
cat >"$root/bin/docker" <<'EOF'
#!/usr/bin/env bash
case "$*" in
  "compose version"* | *" config "*) exec "$UP_DISPATCH_TEST_REAL_DOCKER" "$@" ;;
esac
printf '%s\n' "$*" >>"$UP_DISPATCH_TEST_LOG"
EOF
chmod +x "$root/bin/docker"
log="$root/docker.log"
output=

fail() {
  printf 'up-dispatch: %s\n--- output:\n%s\n--- docker:\n%s\n' "$1" "$output" "$(cat "$log" 2>/dev/null)" >&2
  exit 1
}
canary='s@cret-canary'
write_env() {
  local line=$1
  cat >"$root/deploy/compose/.env" <<EOF
DATABASE_URL=postgres://dispatch:${canary//@/%40}@db.test:5432/dispatch
DISPATCH_AGENT_TOKEN=agent-token
DISPATCH_SERVER_URL=http://browser.test:8766
NATS_URLS=nats://nats.test:4222
$line
EOF
}

up_with() {
  write_env "$1"
  shift
  : >"$log"
  env -u ENVOY_ACCOUNT_GOOGLE_AUDIENCE -u ENVOY_ACCOUNT_TOKEN_FILE -u ENVOY_ACCOUNT_TOKEN_DIR -u DISPATCH_NATS_TOKEN_DIR -u UP_DISPATCH_TEST_UNSET "$@" \
    PATH="${test_path:-$root/bin:$PATH}" UP_DISPATCH_TEST_LOG="$log" UP_DISPATCH_TEST_REAL_DOCKER="${test_real_docker:-$docker_direct}" \
    bash "$root/deploy/scripts/up-dispatch.sh" 2>&1
}

mkdir -m 0755 "$root/account-token"
printf 'account.token.CANARY\n' >"$root/account-token/token"
chmod 0644 "$root/account-token/token"

for name in ENVOY_ACCOUNT_GOOGLE_AUDIENCE ENVOY_ACCOUNT_TOKEN_FILE ENVOY_ACCOUNT_TOKEN_DIR; do
  for spelling in "$name=\"\"" "$name=\"\${UP_DISPATCH_TEST_UNSET:-}\""; do
    if output=$(up_with "$spelling"); then
      fail "started Dispatch with $spelling in compose/.env, which Compose resolves empty"
    fi
    if [[ "$output" != *ENVOY_ACCOUNT_GOOGLE_AUDIENCE* || "$output" != *ENVOY_ACCOUNT_TOKEN_FILE* || "$output" != *ENVOY_ACCOUNT_TOKEN_DIR* || -s "$log" ]]; then
      fail "did not refuse $spelling by name before starting anything"
    fi
  done
  value=envoy-listener
  [[ "$name" != ENVOY_ACCOUNT_TOKEN_DIR ]] || value="$root/account-token"
  for spelling in "export $name=$value" "$name=$value # a note" "$name=\${UP_DISPATCH_TEST_VALUE}"; do
    output=$(up_with "$spelling" UP_DISPATCH_TEST_VALUE="$value") ||
      fail "refused $spelling in compose/.env, which Compose resolves to $value"
    [[ -s "$log" ]] || fail "did not start Dispatch with $spelling in compose/.env"
  done
done

if output=$(up_with "ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener" ENVOY_ACCOUNT_GOOGLE_AUDIENCE=); then
  fail "started Dispatch with ENVOY_ACCOUNT_GOOGLE_AUDIENCE set empty in the shell, which Compose uses over compose/.env"
fi
[[ ! -s "$log" ]] || fail "started Dispatch with ENVOY_ACCOUNT_GOOGLE_AUDIENCE set empty in the shell"
output=$(up_with "# no identity here" ENVOY_ACCOUNT_TOKEN_FILE=/srv/token) ||
  fail "refused ENVOY_ACCOUNT_TOKEN_FILE set in the shell"
[[ -s "$log" ]] || fail "did not start Dispatch with ENVOY_ACCOUNT_TOKEN_FILE set in the shell"
if output=$(up_with "ENVOY_ACCOUNT_TOKEN_DIR=$root/account-token" ENVOY_ACCOUNT_TOKEN_DIR=); then
  fail 'started Dispatch when the shell cleared its only directory identity'
fi
[[ ! -s "$log" ]] || fail 'started Dispatch when the shell cleared its directory identity'
output=$(up_with "# no identity here" ENVOY_ACCOUNT_TOKEN_DIR="$root/account-token") ||
  fail 'refused a directory identity from the shell'
[[ -s "$log" ]] || fail 'did not start Dispatch with a directory identity from the shell'

# shellcheck disable=SC2016
if output=$(up_with $'ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener\nDISPATCH_PORT=${UP_DISPATCH_TEST_UNSET}' NATS_URLS=); then
  fail "started Dispatch with NATS_URLS empty, which Compose refuses"
fi
[[ "$output" == *"Compose refused"*"a required variable is missing a value: NATS_URLS"* && "$output" != *level=warning* && ! -s "$log" ]] ||
  fail "did not name NATS_URLS alone when Compose warned first"
for line in "DATABASE_URL=\"postgres://dispatch:$canary@db.test:5432/dispatch" \
  "DATABASE_URL=\"postgres://dispatch@db.test:5432/dispatch?password='se cret'" 'DISPATCH_AGENT_TOKEN="agent-token-CANARY-1234'; do
  if output=$(up_with "$line"); then
    fail "started Dispatch with an unterminated quote in ${line%%=*}"
  fi
  [[ "$output" == *"Compose refused"*"docker compose config exited "[0-9]*"; its message is not shown"*"docker compose -f compose/dispatch.compose.yml config"* && ! -s "$log" ]] ||
    fail "did not refuse an unterminated quote in ${line%%=*} with the command to read Compose's message"
  [[ "$output" != *cret* && "$output" != *CANARY* ]] || fail "the refusal carries a value of ${line%%=*}: $output"
done

if output=$(up_with $'ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener\nENVOY_INSTALLATION_STATE=/srv/state.json'); then
  fail "started a Dispatch that belongs to an installation"
fi
[[ "$output" == *"only that installation's single-node.sh starts it"* && ! -s "$log" ]] ||
  fail "did not refuse a Dispatch that belongs to an installation, naming what starts it"

if output=$(test_real_docker=/bin/false up_with "ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener"); then
  fail "started Dispatch when docker compose cannot run"
fi
[[ "$output" == *"docker compose cannot run"* && ! -s "$log" ]] ||
  fail "did not refuse by name when docker compose cannot run"

mkdir "$root/no-python"
ln -s "$(command -v bash)" "$root/no-python/bash"
ln -s "$(command -v dirname)" "$root/no-python/dirname"
test_path="$root/bin:$root/no-python"
if output=$(up_with "ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener"); then
  fail 'started Dispatch without python3 on PATH'
fi
[[ "$output" == *"python3 is not on PATH"* && ! -s "$log" ]] ||
  fail 'did not refuse by name without python3 on PATH'
unset test_path
cat >"$root/bin/python3" <<'EOF'
#!/usr/bin/env bash
exit 3
EOF
chmod +x "$root/bin/python3"
if output=$(up_with "ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener"); then
  fail 'started Dispatch when python3 failed to read Compose JSON'
fi
[[ "$output" == *"could not read the dispatch service's environment from docker compose config"* && ! -s "$log" ]] ||
  fail 'did not refuse by name when python3 failed to read Compose JSON'
rm "$root/bin/python3"

make_test_compose "${DOCKER_COMPOSE_2_12_2:-}" 2.12.2 "$root/docker-2.12" ||
  fail 'UNKNOWN: could not run the declared Compose 2.12.2 binary'
output=$(test_real_docker="$root/docker-2.12" up_with "ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener") ||
  fail "refused to start Dispatch through Compose 2.12.2"
[[ -s "$log" ]] || fail "did not start Dispatch through Compose 2.12.2"

resolved_dispatch_variable() {
  local docker=$1 name=$2 lines=$3 json="$root/dispatch-config.json"
  write_env "${lines:-# no App id}"
  (cd "$root/deploy" && env -u DISPATCH_VERDICT_APP_ID -u DISPATCH_REVIEWER_APP_ID -u ENVOY_VERDICT_APP_ID -u ENVOY_REVIEWER_APP_ID \
    ENVOY_IMAGE_TAG=local "$docker" compose -f compose/dispatch.compose.yml config --format json >"$json") ||
    fail "UNKNOWN: $docker's Compose did not resolve the compose file with ${lines:-no App id} in compose/.env"
  NAME="$name" python3 -c 'import json, os, sys; print(json.load(sys.stdin)["services"]["dispatch"]["environment"].get(os.environ["NAME"], "<absent>"))' <"$json" ||
    fail "UNKNOWN: could not read $name from $docker's resolution of the compose file"
}
verdict_cases='DISPATCH_VERDICT_APP_ID|DISPATCH_VERDICT_APP_ID=5341240|5341240
DISPATCH_VERDICT_APP_ID||
DISPATCH_VERDICT_APP_ID|ENVOY_VERDICT_APP_ID=5341240|5341240
DISPATCH_VERDICT_APP_ID|ENVOY_VERDICT_APP_ID=5341240\nENVOY_REVIEWER_APP_ID=5341243|5341240
DISPATCH_VERDICT_APP_ID|DISPATCH_VERDICT_APP_ID=5341240\nENVOY_VERDICT_APP_ID=5341241|5341240
DISPATCH_VERDICT_APP_ID|ENVOY_REVIEWER_APP_ID=5341243|5341243
DISPATCH_REVIEWER_APP_ID|ENVOY_REVIEWER_APP_ID=5341243|<absent>'
judged=0
for docker in "$docker_direct" "$root/docker-2.12"; do
  while IFS='|' read -r name lines want; do
    lines=${lines//\\n/$'\n'}
    got=$(resolved_dispatch_variable "$docker" "$name" "$lines")
    [[ "$got" == "$want" ]] ||
      fail "Compose ($docker) gives Dispatch $name=$got with compose/.env holding ${lines:-no App id}, want ${want:-it empty}"
    judged=$((judged + 1))
  done <<<"$verdict_cases"
done
[[ "$judged" == 14 ]] || fail "UNKNOWN: judged $judged verdict App cases, want 14"

printf 'up-dispatch: refusal and start for each spelling, the shell override, an installation, Compose'"'"'s refusal, no Compose, Compose 2.12.2 and the verdict App ids: PASS\n'
