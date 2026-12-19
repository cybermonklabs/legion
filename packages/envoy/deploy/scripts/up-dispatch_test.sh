#!/usr/bin/env bash
# up-dispatch.sh refuses to start Dispatch when Compose resolves neither of its identity settings,
# reading them from Compose's own resolution (`docker compose config`). The script runs from a copy
# of the deploy directory, with the real compose file, so no real compose/.env is read. A docker on
# PATH hands `compose version` and `compose ... config ...` to the real binary and records every
# other command, running nothing. The real binary is the Compose plugin DOCKER_COMPOSE names (the
# docker_compose tool of bazel/tools/defs.bzl), run straight as autodeploy_test.sh's docker_direct
# runs it, with DOCKER_HOST on a socket nothing listens on, since a config read needs no daemon.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
[[ -x "${DOCKER_COMPOSE:-}" ]] || { printf 'up-dispatch: DOCKER_COMPOSE names no executable (%s); this test reads the resolution of docker compose config\n' "${DOCKER_COMPOSE:-unset}" >&2; exit 1; }
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
mkdir -p "$root/deploy/scripts" "$root/deploy/compose" "$root/bin"
docker_direct="$root/docker-direct"
cat >"$docker_direct" <<EOF
#!/usr/bin/env bash
[[ "\$1" == compose ]] || { printf 'docker-direct runs compose alone, not: %s\n' "\$*" >&2; exit 1; }
shift
DOCKER_HOST="unix://$root/no-daemon.sock" exec "$DOCKER_COMPOSE" "\$@"
EOF
chmod +x "$docker_direct"
"$docker_direct" compose version >/dev/null || { printf 'up-dispatch: %s version failed; this test needs Docker Compose\n' "$DOCKER_COMPOSE" >&2; exit 1; }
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
# The stand-in bazel records its call as the stand-in docker does, and fails where
# UP_DISPATCH_TEST_BAZEL_FAILS is set.
cat >"$root/bin/bazel" <<'EOF'
#!/usr/bin/env bash
printf 'bazel %s\n' "$*" >>"$UP_DISPATCH_TEST_LOG"
[[ -z "${UP_DISPATCH_TEST_BAZEL_FAILS:-}" ]]
EOF
chmod +x "$root/bin/bazel"
log="$root/docker.log"
output=

fail() {
  printf 'up-dispatch: %s\n--- output:\n%s\n--- docker:\n%s\n' "$1" "$output" "$(cat "$log" 2>/dev/null)" >&2
  exit 1
}
# The database's canary password, which holds an @ as the deployer test's does: no output may
# carry it.
canary='s@cret-canary'
# up_with LINE [VAR=value...] runs up-dispatch.sh with compose/.env holding the settings the compose
# file requires and LINE, with no identity setting in the environment unless a VAR=value names it.
# test_path, when set, is the PATH the script sees: the missing-python row uses it to hide python3.
up_with() {
  local line=$1
  shift
  cat >"$root/deploy/compose/.env" <<EOF
DATABASE_URL=postgres://dispatch:${canary//@/%40}@db.test:5432/dispatch
DISPATCH_AGENT_TOKEN=agent-token
DISPATCH_SERVER_URL=http://browser.test:8766
NATS_URLS=nats://nats.test:4222
$line
EOF
  : >"$log"
  env -u ENVOY_ACCOUNT_GOOGLE_AUDIENCE -u ENVOY_ACCOUNT_TOKEN_FILE -u UP_DISPATCH_TEST_UNSET "$@" \
    PATH="${test_path:-$root/bin:$PATH}" UP_DISPATCH_TEST_LOG="$log" UP_DISPATCH_TEST_REAL_DOCKER="${test_real_docker:-$docker_direct}" \
    bash "$root/deploy/scripts/up-dispatch.sh" 2>&1
}
# The start: the checkout's listener image, loaded by Bazel and tagged as the compose file names
# it, then Compose, which builds nothing.
started='bazel run //packages/envoy/image:listener_built_load
tag legion-built/packages/envoy/image:listener ghcr.io/cybermonklabs/legion/envoy:local
compose -f compose/dispatch.compose.yml up -d'

for name in ENVOY_ACCOUNT_GOOGLE_AUDIENCE ENVOY_ACCOUNT_TOKEN_FILE; do
  # Compose resolves these empty: the start is refused naming both settings, and nothing is started.
  for spelling in "$name=\"\"" "$name=\"\${UP_DISPATCH_TEST_UNSET:-}\""; do
    if output=$(up_with "$spelling"); then
      fail "started Dispatch with $spelling in compose/.env, which Compose resolves empty"
    fi
    if [[ "$output" != *"neither ENVOY_ACCOUNT_GOOGLE_AUDIENCE nor ENVOY_ACCOUNT_TOKEN_FILE"* ]] || [[ -s "$log" ]]; then
      fail "did not refuse $spelling by name before starting anything"
    fi
  done
  # Compose resolves these to the value: Dispatch is started.
  for spelling in "export $name=envoy-listener" "$name=envoy-listener # a note" "$name=\${UP_DISPATCH_TEST_VALUE}"; do
    output=$(up_with "$spelling" UP_DISPATCH_TEST_VALUE=envoy-listener) ||
      fail "refused $spelling in compose/.env, which Compose resolves to envoy-listener"
    [[ $(<"$log") == "$started" ]] || fail "did not start Dispatch with $spelling in compose/.env"
  done
done

# The shell's value wins, as Compose takes it: one set empty refuses though compose/.env sets the
# setting, and one set in the shell starts with a compose/.env that sets neither.
if output=$(up_with "ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener" ENVOY_ACCOUNT_GOOGLE_AUDIENCE=); then
  fail "started Dispatch with ENVOY_ACCOUNT_GOOGLE_AUDIENCE set empty in the shell, which Compose uses over compose/.env"
fi
[[ ! -s "$log" ]] || fail "started Dispatch with ENVOY_ACCOUNT_GOOGLE_AUDIENCE set empty in the shell"
output=$(up_with "# no identity here" ENVOY_ACCOUNT_TOKEN_FILE=/srv/token) ||
  fail "refused ENVOY_ACCOUNT_TOKEN_FILE set in the shell"
[[ $(<"$log") == "$started" ]] || fail "did not start Dispatch with ENVOY_ACCOUNT_TOKEN_FILE set in the shell"

# A Bazel build that fails leaves the image untagged and starts nothing.
if output=$(up_with "ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener" UP_DISPATCH_TEST_BAZEL_FAILS=1); then
  fail "reported a start after the build of the listener image failed"
fi
[[ $(<"$log") == "bazel run //packages/envoy/image:listener_built_load" ]] ||
  fail "tagged or started an image after the build of the listener image failed"

# A refusal prints no text of Compose's. A required variable missing a value behind a `${...}`
# warning is named alone; an unterminated quote around a password (one with an @, one with a space)
# or around the agent token prints no value, and names the command that shows Compose's message.
# The second .env line is written as the file holds it, `${...}` unexpanded.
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

# Without `docker compose`, the script refuses by name.
if output=$(test_real_docker=/bin/false up_with "ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener"); then
  fail "started Dispatch when docker compose cannot run"
fi
[[ "$output" == *"docker compose cannot run"* && ! -s "$log" ]] ||
  fail "did not refuse by name when docker compose cannot run"

# `python3` first has to be on PATH, then has to read Compose's JSON. Both refusals stop before up.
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

# The script reads only through `docker compose config --format json`, so it runs on Compose
# releases that lack `config --environment` (before 2.28): it starts Dispatch through Compose 2.12.2,
# the oldest release measured, the declared release binary (compose-2.12.2_test.sh), through a
# `docker` that hands `compose ...` to it, as docker_direct does, and counts the calls.
# shellcheck source=SCRIPTDIR/compose-2.12.2_test.sh
. "$here/compose-2.12.2_test.sh"
compose_2_12="$root/docker-compose-2.12.2"
take_compose_2_12 "$compose_2_12" ||
  fail 'UNKNOWN: could not take the declared Compose 2.12.2, so the oldest release was not judged'
cat >"$root/docker-2.12" <<EOF
#!/usr/bin/env bash
[[ "\$1" == compose ]] || { printf 'docker-2.12 runs compose alone, not: %s\n' "\$*" >&2; exit 1; }
shift
printf '%s\n' "\$*" >>"$root/compose-2.12.calls"
DOCKER_HOST="unix://$root/no-daemon.sock" exec "$compose_2_12" "\$@"
EOF
chmod +x "$root/docker-2.12"
: >"$root/compose-2.12.calls"
output=$(test_real_docker="$root/docker-2.12" up_with "ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener") ||
  fail "refused to start Dispatch through Compose 2.12.2"
[[ $(<"$log") == "$started" ]] || fail "did not start Dispatch through Compose 2.12.2"
grep -q ' config --format json' "$root/compose-2.12.calls" || fail 'UNKNOWN: Compose 2.12.2 served no config read'

# The compose file gives Dispatch the listener's verdict App from one compose/.env:
# DISPATCH_VERDICT_APP_ID where it is set, else the listener's ENVOY_VERDICT_APP_ID, and the
# listener's ENVOY_REVIEWER_APP_ID as DISPATCH_REVIEWER_APP_ID, which Dispatch reads while
# DISPATCH_VERDICT_APP_ID is empty, as the listener reads that name while its ENVOY_VERDICT_APP_ID
# is empty. Each case is read from Compose's own resolution of the real compose file, through the
# declared Compose and through 2.12.2, the oldest release the deploy scripts are held to, with no
# shell value to override compose/.env, and with the image tag up-dispatch.sh itself defaults.
# resolved_dispatch_variable DOCKER NAME LINES is NAME in the dispatch service's environment as
# DOCKER's Compose resolves it with compose/.env holding LINES, or <absent>; a resolution or a read
# that fails fails the test by name rather than answering empty.
resolved_dispatch_variable() {
  local docker=$1 name=$2 lines=$3 json="$root/dispatch-config.json"
  up_with "ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener${lines:+$'\n'"$lines"}" >/dev/null ||
    fail "refused to start Dispatch with ${lines:-no App id} in compose/.env"
  (cd "$root/deploy" && env -u DISPATCH_VERDICT_APP_ID -u DISPATCH_REVIEWER_APP_ID -u ENVOY_VERDICT_APP_ID -u ENVOY_REVIEWER_APP_ID \
    ENVOY_IMAGE_TAG=local "$docker" compose -f compose/dispatch.compose.yml config --format json >"$json") ||
    fail "UNKNOWN: $docker's Compose did not resolve the compose file with ${lines:-no App id} in compose/.env"
  NAME="$name" python3 -c 'import json, os, sys; print(json.load(sys.stdin)["services"]["dispatch"]["environment"].get(os.environ["NAME"], "<absent>"))' <"$json" ||
    fail "UNKNOWN: could not read $name from $docker's resolution of the compose file"
}
# Each row: the variable read, compose/.env's App id lines (\n between two), and the value wanted.
verdict_cases='DISPATCH_VERDICT_APP_ID|DISPATCH_VERDICT_APP_ID=5341240|5341240
DISPATCH_VERDICT_APP_ID||
DISPATCH_VERDICT_APP_ID|ENVOY_VERDICT_APP_ID=5341240|5341240
DISPATCH_VERDICT_APP_ID|ENVOY_VERDICT_APP_ID=5341240\nENVOY_REVIEWER_APP_ID=5341243|5341240
DISPATCH_VERDICT_APP_ID|DISPATCH_VERDICT_APP_ID=5341240\nENVOY_VERDICT_APP_ID=5341241|5341240
DISPATCH_VERDICT_APP_ID|ENVOY_REVIEWER_APP_ID=5341243|
DISPATCH_REVIEWER_APP_ID|ENVOY_REVIEWER_APP_ID=5341243|5341243
DISPATCH_REVIEWER_APP_ID||'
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
[[ "$judged" == 16 ]] || fail "UNKNOWN: judged $judged verdict App cases, want 16"

printf 'up-dispatch: refusal and start for each spelling, the shell override, Compose'"'"'s refusal, no Compose, Compose 2.12.2 and the verdict App ids: PASS\n'
