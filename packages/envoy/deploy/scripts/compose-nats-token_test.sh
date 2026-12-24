#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(mktemp -d)
open_dir=$(mktemp -d /tmp/compose-nats-token.XXXXXX)
trap 'rm -rf "$root" "$open_dir"' EXIT
fail() {
  printf 'compose-nats-token: %s\n' "$1" >&2
  exit 1
}
# shellcheck source=SCRIPTDIR/compose-2.12.2_test.sh
. "$here/compose-2.12.2_test.sh"
# shellcheck source=SCRIPTDIR/compose-refusal.sh
. "$here/compose-refusal.sh"
make_test_compose "${DOCKER_COMPOSE_2_40_3:-}" 2.40.3 "$root/docker-2.40" || fail 'UNKNOWN: could not run the declared Compose 2.40.3 binary'
make_test_compose "${DOCKER_COMPOSE_2_12_2:-}" 2.12.2 "$root/docker-2.12" || fail 'UNKNOWN: could not run the declared Compose 2.12.2 binary'
mkdir -p "$root/deploy/scripts" "$root/deploy/compose" "$root/bin"
cp "$here/up-dispatch.sh" "$here/compose-refusal.sh" "$root/deploy/scripts/"
cp "$here/../compose/dispatch.compose.yml" "$root/deploy/compose/"
cat >"$root/bin/docker" <<'EOF'
#!/usr/bin/env bash
case "$*" in
  "compose version"* | *" config "*) exec "$NATS_TOKEN_TEST_REAL_DOCKER" "$@" ;;
esac
printf '%s\n' "$*" >>"$NATS_TOKEN_TEST_LOG"
EOF
chmod +x "$root/bin/docker"
log="$root/docker.log"

write_env() {
  printf '%s\n' DATABASE_URL=postgres://dispatch@db.test:5432/dispatch DISPATCH_AGENT_TOKEN=agent-token \
    DISPATCH_SERVER_URL=http://browser.test:8766 NATS_URLS=nats://nats.test:4222 ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener \
    "$1" >"$root/deploy/compose/.env"
}
render() {
  local docker=$1 line=$2
  write_env "$line"
  (cd "$root/deploy/compose" && env -u DISPATCH_NATS_TOKEN_DIR ENVOY_IMAGE_TAG=local "$docker" compose -f dispatch.compose.yml config --format json) ||
    fail "UNKNOWN: $docker's Compose did not resolve the compose file with $line in compose/.env"
}
up_with() {
  write_env "$1"
  : >"$log"
  env -u DISPATCH_NATS_TOKEN_DIR PATH="$root/bin:$PATH" NATS_TOKEN_TEST_LOG="$log" NATS_TOKEN_TEST_REAL_DOCKER="$root/docker-2.40" \
    bash "$root/deploy/scripts/up-dispatch.sh" 2>&1
}

token_dir() {
  local dir="$root/token-dirs/$1"
  mkdir -p "$dir"
  chmod 0755 "$dir"
  case $1 in
    good) printf 'a.b.c\n' >"$dir/token" ;;
    renamed-through-a-link)
      mkdir -p "$dir/..data" && chmod 0755 "$dir/..data" && printf 'a.b.c\n' >"$dir/..data/token" && chmod 0644 "$dir/..data/token"
      ln -sfn ..data/token "$dir/token"
      ;;
    no-token) ;;
    empty-token) : >"$dir/token" ;;
    blank-token) printf ' \n' >"$dir/token" ;;
    token-a-directory) mkdir -p "$dir/token" ;;
    closed-directory) printf 'a.b.c\n' >"$dir/token" && chmod 0700 "$dir" ;;
    closed-link-directory)
      mkdir -p "$dir/..data" && chmod 0700 "$dir/..data" && printf 'a.b.c\n' >"$dir/..data/token" && chmod 0644 "$dir/..data/token"
      ln -sfn ..data/token "$dir/token"
      ;;
    unreadable-token) printf 'a.b.c\n' >"$dir/token" && chmod 0600 "$dir/token" ;;
    token-outside) ln -sfn "$root/outside-token" "$dir/token" ;;
  esac
  [[ ! -f "$dir/token" || -L "$dir/token" || "$1" == unreadable-token ]] || chmod 0644 "$dir/token"
  printf '%s' "$dir"
}

cat >"$root/envoy-dispatch-stub" <<'EOF'
#!/bin/sh
env
EOF
chmod +x "$root/envoy-dispatch-stub"
process_sees() {
  local docker=$1 directory=$2 line=$3
  render "$docker" "$line" >"$root/config.json"
  STUB="$root/envoy-dispatch-stub" DIRECTORY="$directory" python3 -c '
import json, os, subprocess, sys
service = json.load(sys.stdin)["services"]["dispatch"]
entrypoint = [part.replace("$$", "$").replace("/usr/local/bin/envoy-dispatch", os.environ["STUB"]) for part in service["entrypoint"]]
environment = {name: value.replace("$$", "$") for name, value in service["environment"].items() if value is not None}
printed = subprocess.run(entrypoint, env=environment, capture_output=True, text=True, check=True).stdout.splitlines()
seen = [line.split("=", 1)[1] for line in printed if line.startswith("NATS_SERVICE_TOKEN_FILE=")]
directory = os.environ["DIRECTORY"]
binds = [v for v in service["volumes"] if v.get("type") == "bind" and v.get("source") == directory]
if not directory:
    print("NATS_SERVICE_TOKEN_FILE=" + seen[0] if seen else "no NATS_SERVICE_TOKEN_FILE")
elif len(binds) != 1:
    print("binds the directory", len(binds), "times, and the process sees", seen)
elif not binds[0].get("read_only"):
    print("binds the directory writable")
elif seen != [binds[0]["target"] + "/token"]:
    print("binds the directory at", binds[0]["target"], "and the process sees", seen)
else:
    print("token in the read-only directory")
' <"$root/config.json" || fail "UNKNOWN: could not run the entrypoint of $docker's resolution of the compose file with $line in compose/.env"
}

printf 'outside.token.value\n' >"$root/outside-token"
good=$(token_dir good)
chmod 0755 "$open_dir"
printf 'a.b.c\n' >"$open_dir/token"
chmod 0644 "$open_dir/token"
python3 -c '
import os, stat, sys
above = os.path.dirname(os.path.realpath(sys.argv[1]))
while os.stat(above).st_mode & stat.S_IXOTH and above != os.path.dirname(above):
    above = os.path.dirname(above)
sys.exit(not os.stat(above).st_mode & stat.S_IXOTH)
' "$open_dir" || fail "UNKNOWN: a directory above $open_dir is closed to other users here, so the case of no closed directory above the token's cannot run"
process_cases="$good|DISPATCH_NATS_TOKEN_DIR=$good|token in the read-only directory
|DISPATCH_NATS_TOKEN_DIR=|no NATS_SERVICE_TOKEN_FILE
|# no DISPATCH_NATS_TOKEN_DIR|no NATS_SERVICE_TOKEN_FILE"
token_canary='pasted.token.TOKEN-DIR-CANARY'
: >"$root/a-file"
refusal_cases="$token_canary|is not an existing directory
$root/a-file|is not an existing directory
$root/no-such-directory|is not an existing directory
$(token_dir no-token)|holds no file token, or an empty one
$(token_dir empty-token)|holds no file token, or an empty one
$(token_dir blank-token)|holds no file token, or an empty one
$(token_dir token-a-directory)|holds no file token, or an empty one
$(token_dir token-outside)|holds a token that resolves outside it
$(token_dir closed-directory)|is not open to every user
$(token_dir closed-link-directory)|is not open to every user
$(token_dir unreadable-token)|holds a token that not every user can read
$open_dir|has no directory above it closed to other users
$good|
$(token_dir renamed-through-a-link)|
|"
judged=0
for docker in "$root/docker-2.40" "$root/docker-2.12"; do
  while IFS='|' read -r directory line want; do
    got=$(process_sees "$docker" "$directory" "$line")
    [[ "$got" == "$want" ]] ||
      fail "Compose ($docker) with compose/.env holding $line: Dispatch's process reads '$got', want '$want'"
    judged=$((judged + 1))
  done <<<"$process_cases"
  while IFS='|' read -r value why; do
    refusal=$(render "$docker" "DISPATCH_NATS_TOKEN_DIR=$value" | nats_token_dir_refusal)
    if [[ -z "$why" ]]; then
      [[ -z "$refusal" ]] || fail "Compose ($docker): DISPATCH_NATS_TOKEN_DIR=$value is refused: $refusal"
    elif [[ "$refusal" != "DISPATCH_NATS_TOKEN_DIR, as Compose resolves it, $why"* || "$refusal" == *CANARY* || "$refusal" == *outside.token* ]] ||
      [[ "$refusal" == *"$value"* ]]; then
      fail "Compose ($docker): a DISPATCH_NATS_TOKEN_DIR that $why is answered '$refusal', where it is refused by its name alone"
    fi
    judged=$((judged + 1))
  done <<<"$refusal_cases"
done
[[ "$judged" == 36 ]] || fail "UNKNOWN: judged $judged cases, want 36"

if output=$(up_with "DISPATCH_NATS_TOKEN_DIR=$token_canary"); then
  fail 'up-dispatch.sh started Dispatch with a pasted token in DISPATCH_NATS_TOKEN_DIR'
fi
[[ "$output" == "up-dispatch.sh: DISPATCH_NATS_TOKEN_DIR, as Compose resolves it, is not an existing directory"* && "$output" != *CANARY* && ! -s "$log" ]] ||
  fail "up-dispatch.sh did not refuse a pasted token in DISPATCH_NATS_TOKEN_DIR by its name alone, before starting anything: $output"
for line in "DISPATCH_NATS_TOKEN_DIR=$good" 'DISPATCH_NATS_TOKEN_DIR=' '# no DISPATCH_NATS_TOKEN_DIR'; do
  output=$(up_with "$line") || fail "up-dispatch.sh refused to start Dispatch with $line in compose/.env: $output"
  [[ -s "$log" ]] || fail "up-dispatch.sh did not start Dispatch with $line in compose/.env"
done

printf 'compose-nats-token: the token directory'"'"'s bind, Dispatch'"'"'s NATS_SERVICE_TOKEN_FILE set and unset, each refused directory on Compose 2.40.3 and 2.12.2, and up-dispatch.sh'"'"'s refusal: PASS\n'
