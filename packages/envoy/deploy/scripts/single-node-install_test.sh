#!/usr/bin/env bash
set -euo pipefail

group_names=(install-and-compose paths-and-ports users-and-engine)
if [[ "$*" == --groups ]]; then
  printf '%s\n' "${group_names[@]}"
  exit 0
fi
selected_groups=()
if (($# == 0)); then
  selected_groups=("${group_names[@]}")
elif (($# == 1)); then
  for listed in "${group_names[@]}"; do
    [[ "$1" != "$listed" ]] || selected_groups=("$1")
  done
fi
if ((${#selected_groups[@]} == 0)); then
  {
    printf 'usage: single-node-install_test.sh [<group>], <group> one of these (--groups prints them):\n'
    printf '  %s\n' "${group_names[@]}"
  } >&2
  exit 2
fi

here=$(cd "$(dirname "$0")" && pwd)
root=$(mktemp -d)
trap 'chmod -R u+rwx "$root" 2>/dev/null; rm -rf "$root"' EXIT
# shellcheck source=SCRIPTDIR/compose-2.12.2_test.sh
. "$here/compose-2.12.2_test.sh"
failures=0
pass() { printf 'PASS: %s\n' "$1"; }
fail() {
  printf 'FAIL: %s\n' "$1"
  failures=$((failures + 1))
}

real_stat=$(command -v stat)
real_uid=$(id -u) real_gid=$(id -g)
bin=$root/bin
mkdir -p "$bin"

cat >"$bin/id" <<'EOF'
#!/usr/bin/env bash
if [ "$#" -eq 1 ] && [ "$1" = -u ]; then echo "${FAKE_RUN_UID:-0}"; exit 0; fi
flag=$1
shift
[ "${1:-}" != -- ] || shift
line=$(grep "^$1:" "$FAKE/passwd") || { echo "id: '$1': no such user" >&2; exit 1; }
IFS=: read -r name _ uid gid _ <<<"$line"
case $flag in
  -u) echo "$uid" ;;
  -g) echo "$gid" ;;
  -Gn) echo $(awk -F: -v g="$gid" -v u="$name" '$3 == g { print $1; next } { n = split($4, m, ","); for (i = 1; i <= n; i++) if (m[i] == u) print $1 }' "$FAKE/group") ;;
esac
EOF
cat >"$bin/getent" <<'EOF'
#!/usr/bin/env bash
file=$FAKE/$1
[ "$#" -gt 1 ] || { cat "$file"; exit 0; }
awk -F: -v k="$2" '$1 == k || $3 == k { print; found = 1 } END { exit !found }' "$file"
EOF
cat >"$bin/useradd" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$FAKE/useradd.log"
uid=''
while [ "$#" -gt 1 ]; do
  [ "$1" != --uid ] || uid=$2
  shift
done
echo "$1:x:$uid:$uid::/nonexistent:/usr/sbin/nologin" >>"$FAKE/passwd"
echo "$1:x:$uid:" >>"$FAKE/group"
EOF
cat >"$bin/groupadd" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$FAKE/groupadd.log"
for name; do :; done
gid=2301
while awk -F: -v g="$gid" '$3 == g { found = 1 } END { exit !found }' "$FAKE/group"; do gid=$((gid + 1)); done
echo "$name:x:$gid:" >>"$FAKE/group"
EOF
cat >"$bin/gpasswd" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$FAKE/gpasswd.log"
awk -F: -v OFS=: -v g="$3" -v u="$2" '$1 == g { $4 = ($4 == "" ? u : $4 "," u) } { print }' "$FAKE/group" >"$FAKE/group.new"
mv "$FAKE/group.new" "$FAKE/group"
EOF
cat >"$bin/chown" <<'EOF'
#!/usr/bin/env bash
[ "$1" != -- ] || shift
echo "$1 $2" >>"$FAKE/chown.log"
EOF
cat >"$bin/docker" <<'EOF'
#!/usr/bin/env bash
case $1 in
  info) echo "${FAKE_SECURITY:-[\"name=seccomp,profile=builtin\"]}" ;;
  run)
    echo "$*" >>"$FAKE/docker.log"
    case " $* " in
      *" --network host "*) echo "${FAKE_UNPRIVILEGED_PORT_START:-1024}" ;;
      *) echo "${FAKE_ENVOY_UID:-999}" ;;
    esac
    ;;
  *) echo "unexpected docker $*" >&2; exit 2 ;;
esac
EOF
cat >"$bin/stat" <<EOF
#!/usr/bin/env bash
if [ "\$1" = -c ] && [ "\$2" = '%u %g %a' ]; then
  read -r uid gid mode < <('$real_stat' -c '%u %g %a' "\${@:3}") || exit 1
  case \$uid in 65534 | $real_uid) uid=0 ;; esac
  [ "\${@: -1}" != "\${FAKE_USER_OWNED:-}" ] || uid=2201
  [ "\${@: -1}" != "\${FAKE_STARTER_OWNED:-}" ] || uid=2202
  [ "\$gid" != $real_gid ] || gid=\${FAKE_SETUP_GID:-2101}
  echo "\$uid \$gid \$mode"
  exit 0
fi
if [ "\$1" = -f ] && [ -n "\${FAKE_FS_TYPE:-}" ]; then
  echo "\$FAKE_FS_TYPE"
  exit 0
fi
exec '$real_stat' "\$@"
EOF
chmod +x "$bin"/*

new_world() {
  world=$root/world-$1
  mkdir -p "$world/fake" "$world/compose" "$world/scripts" "$world/disk"
  printf '%s\n' 'root:x:0:0::/root:/bin/sh' 'envoy-single-node:x:2101:2101::/nonexistent:/usr/sbin/nologin' \
    'alice:x:2201:2201::/home/alice:/bin/sh' 'bob:x:2202:2202::/home/bob:/bin/sh' 'mallory:x:2203:2203::/home/mallory:/bin/sh' \
    'envoyclash:x:999:999::/home/envoyclash:/bin/sh' >"$world/fake/passwd"
  printf '%s\n' 'root:x:0:' 'envoy-single-node:x:2101:' 'alice:x:2201:' 'bob:x:2202:' 'docker:x:2400:' >"$world/fake/group"
  : >"$world/fake/chown.log"
  cp "$here/../compose/"single-node* "$world/compose/"
  sed -e 's/^ENVOY_IMAGE_TAG=.*/ENVOY_IMAGE_TAG=test-tag/' -e 's/^ENVOY_MACHINE_ID=.*/ENVOY_MACHINE_ID=test-machine/' \
    "$world/compose/single-node.env.example" >"$world/compose/.env"
  chmod 0644 "$world/compose/.env"
}

output='' status=0
install() {
  status=0
  output=$(env PATH="$bin:$PATH" FAKE="$world/fake" bash "$world/compose/single-node-install.sh" --env-file "$world/compose/.env" "$@" 2>&1) || status=$?
}
installs_as() { install --sessions-user alice --dispatch-user bob --state-dir "$world/disk/state"; }
refused() {
  local what=$1 want=$2
  shift 2
  if [ "$status" -ne 0 ] && [[ $output == *"refused"*"$want"* ]]; then pass "$what"; else fail "$what: exit $status, want a refusal naming '$want':
$output"; fi
}
made_nothing() {
  if [ ! -e "$world/disk/state" ] && [ ! -s "$world/fake/chown.log" ] && ! grep -q '^ENVOY_UID=' "$world/compose/.env"; then
    pass "$1 made nothing"
  else
    fail "$1 made a directory, an owner or a setting before it refused"
  fi
}

one_credential_each() {
  local block step
  block=$(awk '/^  provision:$/ { on = 1; next } on && /^  [a-z]/ { exit } on' <<<"$1")
  [[ $block != *'NATS_SERVICE_TOKEN_FILE'* && $block != *'environment:'* ]] || return 1
  step=$(grep -F 'envoy-infra buckets create' <<<"$block") || return 1
  [[ $step == *'NATS_NKEY_SEED_FILE=/run/envoy/seed/buckets.seed envoy-infra buckets create '* && $step != *--token-file* && $step != *--admit-wait* ]] || return 1
  step=$(grep -F 'envoy-infra topology apply' <<<"$block") || return 1
  [[ $step == *'--token-file /run/envoy/token/nats'* && $step != *NATS_NKEY_SEED_FILE* && $step != *--max-replicas* ]] || return 1
  step=$(grep -F 'envoy-infra roles generation advance' <<<"$block") || return 1
  [[ $step != *NATS_NKEY_SEED_FILE* ]] || return 1
  [ "$(grep -c NATS_NKEY_SEED_FILE <<<"$block")" = 1 ]
}

audiences_apart() {
  local name line audiences=() account
  for name in BROKER_NATS_K8S_AUDIENCE BROKER_K8S_OIDC_AUDIENCE BROKER_POD_REGISTRATION_AUDIENCE BROKER_EXCHANGE_K8S_AUDIENCE ENVOY_OIDC_AUDIENCE; do
    line=$(grep -m1 -E "^ +$name: [^ ]+$" <<<"$1") || return 1
    audiences+=("${line#*: }")
  done
  [ "$(printf '%s\n' "${audiences[@]}" | sort -u | wc -l)" -eq 5 ] || return 1
  account=$(grep -m1 -oE 'dispatch/[^ /]+/\*=[^ ]+' <<<"$1") || return 1
  account=${account#*=}
  grep -qE "^ +ENVOY_OIDC_ACCOUNTS: $account$" <<<"$1" || return 1
  grep -qE "^ +ENVOY_DISPATCH_PRINCIPAL: $account$" <<<"$1" || return 1
  grep -qE "^ +ENVOY_OIDC_ISSUER: http://issuer:8080$" <<<"$1" || return 1
  grep -qE -- "- --url=http://issuer:8080$" <<<"$1" || return 1
  grep -qE -- "- --readable-token=${audiences[4]}=$account=/run/envoy/tokens/dispatch-account/token$" <<<"$1" || return 1
  grep -qE -- "- --readable-token=${audiences[0]}=$account=/run/envoy/tokens/dispatch/token$" <<<"$1"
}

authority_wired() {
  python3 -c '
import json, sys
services = json.load(sys.stdin)["services"]
form = sys.argv[1]
issuer, role = services["issuer"], services["role-service"]
settings = {name: value for name, value in role["environment"].items() if name.startswith("ENVOY_ROLE_PROJECT_ACCESS_")}
mounts = {mount["target"]: bool(mount.get("read_only")) for service in (issuer, role) for mount in service["volumes"] if mount["type"] == "bind"}
published = sorted((name, port["host_ip"], str(port["published"])) for name, service in services.items() for port in service.get("ports") or [])
token = "--token=envoy-dispatch=system:serviceaccount:envoy:role-service=/run/envoy/tokens/role-service/dispatch"
setup = [("broker", "127.0.0.1", "930"), ("listener", "127.0.0.1", "920"), ("nats", "127.0.0.1", "422")]
if form == "integrated":
    good = settings == {"ENVOY_ROLE_PROJECT_ACCESS_URL": "http://dispatch:8766", "ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE": "/run/envoy/token/dispatch"}
    good = good and published == sorted([*setup, ("dispatch", "127.0.0.1", "910")]) and "build" not in services["dispatch"]
    good = good and token in issuer["command"]
elif form == "host":
    good = settings == {"ENVOY_ROLE_PROJECT_ACCESS_URL": "http://dispatch", "ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE": "/run/envoy/token/dispatch", "ENVOY_ROLE_PROJECT_ACCESS_SOCKET": "/run/envoy/project-authority/dispatch.sock"}
    good = good and published == setup and "dispatch" not in services and role["group_add"] == ["2303"]
    good = good and mounts["/run/envoy/project-authority"] and not mounts["/run/envoy/issuer-public"]
    good = good and "--discovery-socket=/run/envoy/issuer-public/issuer.sock" in issuer["command"]
    good = good and token in issuer["command"]
else:
    good = settings == {"ENVOY_ROLE_PROJECT_ACCESS_MODE": "named-only"}
    good = good and published == setup and "dispatch" not in services and token not in issuer["command"]
sys.exit(not good)
' "$1"
}

group_install_and_compose() {
  new_world install
  env_before=$(cat "$world/compose/.env")
  install --sessions-user alice --dispatch-user bob --state-dir "$world/disk/state"
  if [ "$status" -eq 0 ]; then pass 'an install as root on a rootful engine succeeds'; else fail "the install failed: $output"; fi
  state=$world/disk/state
  directories=("$state" "$state/sessions" "$state/private" "$state/private/dispatch-nats" "$state/private/dispatch-account"
    "$state/project-authority" "$state/issuer-public" "$state/installation" "$state/installation/guard")
  modes=$("$real_stat" -c '%a' "${directories[@]}" | tr '\n' ' ')
  want_modes="711 2750 750 755 755 2750 2750 700 2750 "
  if [ "$modes" = "$want_modes" ]; then pass 'each directory has its mode'; else fail "the modes are $modes, want $want_modes"; fi
  want_chowns="0:0 $state
2101:2301 $state/sessions
2101:2101 $state/private/dispatch-nats
2101:2101 $state/private/dispatch-account
2101:2302 $state/private
999:2303 $state/project-authority
2101:2304 $state/issuer-public
2202:999 $state/installation/guard
2202:2302 $state/installation"
  if [ "$(cat "$world/fake/chown.log")" = "$want_chowns" ]; then pass 'each directory has its owner'; else fail "the owners set were
$(cat "$world/fake/chown.log")
want
$want_chowns"; fi
  if grep -qx 'envoy-sessions:x:2301:alice' "$world/fake/group" && grep -qx -- '--system -- envoy-sessions' "$world/fake/groupadd.log"; then
    pass 'the group envoy-sessions holds the sessions user alone'
  else fail "the group is $(grep envoy-sessions "$world/fake/group")"; fi
  if grep -qx 'envoy-dispatch:x:2302:bob' "$world/fake/group" && grep -qx -- '--system -- envoy-dispatch' "$world/fake/groupadd.log"; then
    pass 'the group envoy-dispatch holds the user who starts Dispatch alone'
  else fail "the group is $(grep envoy-dispatch "$world/fake/group")"; fi
  want_env="$env_before
ENVOY_UID=2101
ENVOY_GID=2101
ENVOY_STATE_DIR=$state
ENVOY_SOCKET_DIR=$state/sessions
DISPATCH_NATS_TOKEN_DIR=$state/private/dispatch-nats
ENVOY_ACCOUNT_TOKEN_DIR=$state/private/dispatch-account
ENVOY_DISPATCH_UID=999
ENVOY_DISPATCH_GID=999
ENVOY_DISPATCH_OPERATOR_UID=2202
ENVOY_PROJECT_AUTHORITY_GID=2303
ENVOY_ISSUER_PUBLIC_GID=2304
DISPATCH_PROJECT_VISIBILITY_SOCKET_DIR=$state/project-authority
ENVOY_ISSUER_PUBLIC_SOCKET_DIR=$state/issuer-public"
  if [ "$(cat "$world/compose/.env")" = "$want_env" ]; then pass 'the env file gains the installation'"'"'s settings'; else fail "the env file is
$(cat "$world/compose/.env")"; fi
  if grep -qx 'envoy-project-authority:x:2303:envoy-single-node' "$world/fake/group" && grep -qx 'envoy-issuer-public:x:2304:envoy-single-node' "$world/fake/group"; then
    pass "each socket directory's group holds the setup's user alone"
  else fail "the socket groups are $(grep -E 'authority|issuer' "$world/fake/group")"; fi
  if grep -q 'run --rm --entrypoint id ghcr.io/cybermonklabs/legion/envoy:test-tag -u' "$world/fake/docker.log"; then pass 'the image envoy uid is read from the pinned image'; else fail 'the image was not asked for its envoy uid'; fi
  if grep -qx 'run --rm --network host --entrypoint cat ghcr.io/cybermonklabs/legion/envoy:test-tag /proc/sys/net/ipv4/ip_unprivileged_port_start' "$world/fake/docker.log"; then
    pass "the unprivileged port start is read on the host's network, where the ports are published"
  else fail "the unprivileged port start was not read on the host's network: $(cat "$world/fake/docker.log")"; fi

  env_after=$(cat "$world/compose/.env")
  inodes=$("$real_stat" -c '%i' "${directories[@]}")
  install --sessions-user alice --dispatch-user bob --state-dir "$state"
  if [ "$status" -eq 0 ] && [ "$(cat "$world/compose/.env")" = "$env_after" ] &&
    [ "$("$real_stat" -c '%i' "${directories[@]}")" = "$inodes" ]; then
    pass 'a second run changes no setting and makes no directory again'
  else fail "a second run: exit $status: $output"; fi

  for docker_flag in DOCKER_COMPOSE_2_40_3:2.40.3 DOCKER_COMPOSE_2_12_2:2.12.2; do
    variable=${docker_flag%%:*} version=${docker_flag#*:}
    wrapper=$root/compose-$version
    if ! make_test_compose "${!variable:-}" "$version" "$wrapper"; then
      fail "UNKNOWN: no declared Compose $version"
      continue
    fi
    if resolved=$("$wrapper" compose -f "$world/compose/single-node.compose.yml" --env-file "$world/compose/.env" config 2>&1) &&
      [[ $resolved == *"source: $state/private/dispatch-nats"* && $resolved == *"source: $state/private/dispatch-account"* && $resolved == *"source: $state/sessions"* && $resolved == *'user: 2101:2101'* && $resolved == *'published: "422"'* && $resolved == *'published: "930"'* && $resolved == *'published: "920"'* && $resolved != *ENVOY_ROLE_PROJECT_ACCESS_* ]]; then
      pass "Compose $version resolves the setup with the installed settings and no implicit project-access mode"
    else fail "Compose $version: $resolved"; fi
    if one_credential_each "$resolved"; then
      pass "Compose $version gives buckets create the buckets seed alone and topology apply the token alone"
    else fail "Compose $version: a provisioning step sees another step's credential:
$(awk '/^  provision:$/ { on = 1 } on && /^  [a-z]/ && !/^  provision:$/ { exit } on' <<<"$resolved")"; fi
    if audiences_apart "$resolved"; then
      pass "Compose $version keeps five audiences apart and gives Dispatch's listener token its hub account"
    else fail "Compose $version: the audiences, or Dispatch's account at the listener, do not hold:
$(grep -E 'AUDIENCE|OIDC_|DISPATCH_PRINCIPAL|NATS_SERVICES|readable-token|--url=' <<<"$resolved")"; fi
    for form in integrated:single-node.dispatch.compose.yml host:single-node.host-authority.compose.yml named-only:single-node.named-only.compose.yml; do
      if env DATABASE_URL=postgres://dispatch:password@db.example/dispatch ENVOY_DISPATCH_DATA_VOLUME=dispatch-data DISPATCH_AGENT_TOKEN=token \
        DISPATCH_SERVER_URL=http://127.0.0.1:910 "$wrapper" compose -f "$world/compose/single-node.compose.yml" -f "$world/compose/${form#*:}" \
        --env-file "$world/compose/.env" config --format json | authority_wired "${form%%:*}"; then
        pass "Compose $version wires the role service in the ${form%%:*} form"
      else fail "Compose $version: ${form#*:} does not wire the role service for ${form%%:*}"; fi
    done
    if unresolved=$(cd "$world/compose" && "$wrapper" compose -f single-node.compose.yml --env-file single-node.env.example config 2>&1); then
      fail "Compose $version resolved the setup with no installation"
    elif [[ $unresolved == *ENVOY_IMAGE_TAG* || $unresolved == *ENVOY_UID* || $unresolved == *ENVOY_MACHINE_ID* ]]; then
      pass "Compose $version refuses the setup before an installation, naming a setting it needs"
    else fail "Compose $version refused the uninstalled setup without naming a setting: $unresolved"; fi
  done
}

group_paths_and_ports() {
  new_world conflict
  echo "DISPATCH_NATS_TOKEN_DIR=/srv/elsewhere" >>"$world/compose/.env"
  installs_as
  refused 'an env file naming another token directory' DISPATCH_NATS_TOKEN_DIR
  made_nothing 'the token directory conflict'
  new_world samedir
  echo "ENVOY_ACCOUNT_TOKEN_DIR=$world/disk/state/private/dispatch-nats" >>"$world/compose/.env"
  installs_as
  refused "Dispatch's two token directories as one" "ENVOY_ACCOUNT_TOKEN_DIR and DISPATCH_NATS_TOKEN_DIR name one directory, $world/disk/state/private/dispatch-nats"
  made_nothing 'the one token directory refusal'

  for filesystem in tmpfs ramfs; do
    new_world "$filesystem"
    FAKE_FS_TYPE=$filesystem install --sessions-user alice --dispatch-user bob --state-dir "$world/disk/state"
    refused "a state directory on a $filesystem" "on a $filesystem"
    made_nothing "the $filesystem refusal"
  done
  if [ "$("$real_stat" -f -c %T /dev/shm)" != tmpfs ]; then
    fail "UNKNOWN: stat -f -c %T reads /dev/shm as $("$real_stat" -f -c %T /dev/shm), not tmpfs, so the type the script reads is not the one a tmpfs reports here"
  fi

  for volatile in /run/user/2201/envoy /run/envoy /tmp/envoy /var/tmp/envoy /dev/shm/envoy; do
    new_world "volatile${volatile//\//-}"
    install --sessions-user alice --dispatch-user bob --state-dir "$volatile/state"
    refused "a state directory under ${volatile%/envoy}" "under"
  done

  new_world symlink
  mkdir -p "$world/disk/real"
  ln -s "$world/disk/real" "$world/disk/link"
  install --sessions-user alice --dispatch-user bob --state-dir "$world/disk/link/state"
  refused 'a state directory a symlink reaches' symlink
  made_nothing 'the symlink refusal'

  new_world open
  chmod 0777 "$world/disk"
  installs_as
  refused 'a state directory under a directory any user can write' 'can be written by every user'
  [[ $output == *'choose a state directory whose every parent only root can write'* ]] && pass 'the open parent refusal tells the operator what to choose' || fail "the open parent refusal gives no advice: $output"
  made_nothing 'the open parent refusal'
  chmod 0755 "$world/disk"
  chmod 0666 "$world/compose/.env"
  installs_as
  refused 'an env file any user can write' 'can be written by every user'
  [[ $output == *'copy the compose directory into a directory only root, the setup'"'"'s uid and the user who starts Dispatch can write'* ]] && pass 'the env file refusal tells the operator to copy the compose directory' || fail "the env file refusal gives no copy advice: $output"
  chmod 0644 "$world/compose/.env"
  new_world userowned
  FAKE_USER_OWNED=$(realpath "$world/compose") installs_as
  refused "a compose directory a user owns, as a checkout is" "$(realpath "$world/compose"), which holds $world/compose, can be written by the user alice"
  [[ $output == *'run this script and single-node.sh from there'* ]] && pass 'the user-owned compose directory refusal tells the operator to copy it' || fail "the user-owned refusal gives no copy advice: $output"
  made_nothing 'the user-owned compose directory refusal'
  new_world starterenv
  FAKE_STARTER_OWNED=$(realpath "$world/compose/.env") installs_as
  if [ "$status" -eq 0 ]; then pass 'an env file the user who starts Dispatch owns is accepted, as its autodeploy writes it'; else fail "the starter-owned env file: exit $status: $output"; fi
  new_world starterstate
  FAKE_STARTER_OWNED=$(realpath "$world/disk") installs_as
  refused 'a state directory under a directory the user who starts Dispatch can write' "can be written by the user bob"
  made_nothing 'the starter-owned state parent refusal'

  new_world clash
  install --sessions-user envoyclash --dispatch-user bob --state-dir "$world/disk/state"
  refused "a sessions user with the image envoy uid" "uid 999"
  made_nothing 'the envoy uid refusal'
  install --sessions-user envoy-single-node --dispatch-user bob --state-dir "$world/disk/state"
  refused "the setup's user as the sessions user" "setup's user"

  new_world samestarter
  install --sessions-user alice --dispatch-user alice --state-dir "$world/disk/state"
  refused "the sessions user as the user who starts Dispatch" "is the sessions' user alice"
  made_nothing 'the Dispatch starter refusal'
  new_world nostarter
  install --sessions-user alice --state-dir "$world/disk/state"
  if [ "$status" -eq 2 ] && [[ $output == *"--dispatch-user <user>"* ]]; then pass 'an install naming no user who starts Dispatch is a usage error'; else fail "no --dispatch-user: exit $status: $output"; fi
  made_nothing 'the missing Dispatch starter'

  new_world highport
  echo 'NATS_PORT=4222' >>"$world/compose/.env"
  installs_as
  refused 'a published port an unprivileged user may bind' 'sets NATS_PORT to 4222, at or above net.ipv4.ip_unprivileged_port_start (1024)'
  made_nothing 'the high port refusal'
  new_world highdispatch
  echo 'ENVOY_DISPATCH_PORT=8766' >>"$world/compose/.env"
  installs_as
  refused "a new Dispatch's port that an unprivileged user may bind" 'sets ENVOY_DISPATCH_PORT to 8766, at or above'
  made_nothing "the Dispatch port refusal"
  echo 'ENVOY_PROJECT_ACCESS_MODE=named-only' >>"$world/compose/.env"
  installs_as
  if [ "$status" -eq 0 ]; then pass "a named-only setup, which publishes no Dispatch, takes no port of one"; else fail "the named-only install: exit $status: $output"; fi
  for value in '' private; do
    new_world "mode-${value:-empty}"
    echo "ENVOY_PROJECT_ACCESS_MODE=$value" >>"$world/compose/.env"
    installs_as
    refused "ENVOY_PROJECT_ACCESS_MODE=${value:-nothing}" 'it is public or named-only'
    made_nothing "the refusal of ENVOY_PROJECT_ACCESS_MODE=${value:-nothing}"
  done
  new_world noscripts
  rmdir "$world/scripts"
  installs_as
  refused 'a copy without the scripts directory' "there is no $world/scripts"
  made_nothing 'the missing scripts refusal'
  new_world userscripts
  FAKE_USER_OWNED=$(realpath "$world/scripts") installs_as
  refused 'a scripts directory a user owns' "$world/scripts, can be written by the user alice"
  made_nothing 'the user-owned scripts refusal'
  new_world othergroup
  echo 'ENVOY_ISSUER_PUBLIC_GID=2400' >>"$world/compose/.env"
  installs_as
  refused "an env file naming another group for the issuer's socket" 'sets ENVOY_ISSUER_PUBLIC_GID to 2400'
  made_nothing 'the socket group conflict'
  new_world loweredstart
  FAKE_UNPRIVILEGED_PORT_START=900 installs_as
  refused 'a default port above a lowered net.ipv4.ip_unprivileged_port_start' 'ENVOY_BROKER_PORT is 930 by default, at or above net.ipv4.ip_unprivileged_port_start (900)'
  made_nothing 'the lowered start refusal'
  new_world notaport
  echo 'ENVOY_LISTENER_PORT=9o20' >>"$world/compose/.env"
  installs_as
  refused 'a published port that is no number' 'sets ENVOY_LISTENER_PORT to 9o20, which is no port'
  made_nothing 'the malformed port refusal'
}

group_users_and_engine() {
  new_world engines
  for security in '["name=rootless"]' '["name=seccomp,profile=builtin","name=userns"]'; do
    FAKE_SECURITY="$security" install --sessions-user alice --state-dir "$world/disk/state"
    refused "a Docker Engine with $security" 'Docker Engine'
  done
  made_nothing 'the engine refusals'

  new_world notroot
  FAKE_RUN_UID=1000 install --sessions-user alice --dispatch-user bob --state-dir "$world/disk/state"
  refused 'a run that is not root' 'as root'
  made_nothing 'the non-root refusal'

  new_world member
  echo 'envoy-sessions:x:2301:alice,bob' >>"$world/fake/group"
  installs_as
  refused 'a sessions group with another member' 'member bob'
  made_nothing 'the group member refusal'
  new_world primary
  echo 'envoy-sessions:x:2301:' >>"$world/fake/group"
  sed -i 's/^mallory:x:2203:2203:/mallory:x:2203:2301:/' "$world/fake/passwd"
  installs_as
  refused "a user whose own group is the sessions group" mallory

  new_world starters
  echo 'envoy-dispatch:x:2302:bob,mallory' >>"$world/fake/group"
  installs_as
  refused "a Dispatch starters' group with another member" 'member mallory'
  made_nothing "the Dispatch starters' member refusal"
  new_world starterprimary
  echo 'envoy-dispatch:x:2302:' >>"$world/fake/group"
  sed -i 's/^mallory:x:2203:2203:/mallory:x:2203:2302:/' "$world/fake/passwd"
  installs_as
  refused "a user whose own group is the Dispatch starters' group" 'mallory has the group envoy-dispatch'

  new_world authoritymember
  echo 'envoy-project-authority:x:2303:envoy-single-node,mallory' >>"$world/fake/group"
  installs_as
  refused "a group of Dispatch's socket with another member" 'member mallory'
  made_nothing "the socket group's member refusal"

  new_world dockergroup
  sed -i 's/^docker:x:2400:$/docker:x:2400:alice/' "$world/fake/group"
  installs_as
  if [ "$status" -eq 0 ] && [[ $output == *"warning"*"group docker"* ]]; then pass 'a sessions user in the docker group is warned about and installed'; else fail "the docker group case: exit $status: $output"; fi

  new_world reserve
  sed -i '/^envoy-single-node:/d' "$world/fake/passwd" "$world/fake/group"
  FAKE_SETUP_GID=998 install --sessions-user alice --dispatch-user bob --state-dir "$world/disk/state"
  if [ "$status" -eq 0 ] && grep -q -- '--system --uid 998 --user-group' "$world/fake/useradd.log" && grep -q '^ENVOY_UID=998$' "$world/compose/.env"; then
    pass 'the setup uid is reserved below the image envoy uid 999 it must not share'
  else fail "the reservation: exit $status: $output; useradd $(cat "$world/fake/useradd.log" 2>/dev/null)"; fi
}

for selected_group in "${selected_groups[@]}"; do
  "group_${selected_group//-/_}"
done

if [ "$failures" -ne 0 ]; then
  printf 'single-node-install: %d failed\n' "$failures"
  exit 1
fi
printf 'single-node-install: the install, a rerun, Compose 2.40.3 and 2.12.2, and each refusal: PASS\n'
