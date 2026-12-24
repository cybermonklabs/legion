#!/usr/bin/env bash
set -euo pipefail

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
echo "$name:x:${FAKE_NEW_GID:-2301}:" >>"$FAKE/group"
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
  run) for image; do :; done; echo "$*" >>"$FAKE/docker.log"; echo "${FAKE_ENVOY_UID:-999}" ;;
  *) echo "unexpected docker $*" >&2; exit 2 ;;
esac
EOF
cat >"$bin/stat" <<EOF
#!/usr/bin/env bash
if [ "\$1" = -c ] && [ "\$2" = '%u %g %a' ]; then
  read -r uid gid mode < <('$real_stat' -c '%u %g %a' "\${@:3}") || exit 1
  case \$uid in 65534 | $real_uid) uid=0 ;; esac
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
  mkdir -p "$world/fake" "$world/compose" "$world/disk"
  printf '%s\n' 'root:x:0:0::/root:/bin/sh' 'envoy-single-node:x:2101:2101::/nonexistent:/usr/sbin/nologin' \
    'alice:x:2201:2201::/home/alice:/bin/sh' 'bob:x:2202:2202::/home/bob:/bin/sh' 'mallory:x:2203:2203::/home/mallory:/bin/sh' \
    'envoyclash:x:999:999::/home/envoyclash:/bin/sh' >"$world/fake/passwd"
  printf '%s\n' 'root:x:0:' 'envoy-single-node:x:2101:' 'alice:x:2201:' 'bob:x:2202:' 'docker:x:2400:' >"$world/fake/group"
  : >"$world/fake/chown.log"
  cp "$here/../compose/single-node-install.sh" "$here/../compose/single-node.compose.yml" "$here/../compose/single-node.env.example" "$world/compose/"
  sed -e 's/^ENVOY_IMAGE_TAG=.*/ENVOY_IMAGE_TAG=test-tag/' -e 's/^ENVOY_MACHINE_ID=.*/ENVOY_MACHINE_ID=test-machine/' \
    "$world/compose/single-node.env.example" >"$world/compose/.env"
  chmod 0644 "$world/compose/.env"
}

output='' status=0
install() {
  status=0
  output=$(env PATH="$bin:$PATH" FAKE="$world/fake" bash "$world/compose/single-node-install.sh" --env-file "$world/compose/.env" "$@" 2>&1) || status=$?
}
installs_as() { install --sessions-user alice --state-dir "$world/disk/state"; }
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

new_world install
env_before=$(cat "$world/compose/.env")
install --sessions-user alice --state-dir "$world/disk/state"
if [ "$status" -eq 0 ]; then pass 'an install as root on a rootful engine succeeds'; else fail "the install failed: $output"; fi
state=$world/disk/state
modes=$("$real_stat" -c '%a' "$state" "$state/sessions" "$state/private" "$state/private/dispatch-nats" | tr '\n' ' ')
if [ "$modes" = "755 2750 750 755 " ]; then pass 'each directory has its mode'; else fail "the modes are $modes, want 755 2750 750 755"; fi
want_chowns="0:0 $state
2101:2301 $state/sessions
2101:2101 $state/private/dispatch-nats
0:2101 $state/private"
if [ "$(cat "$world/fake/chown.log")" = "$want_chowns" ]; then pass 'each directory has its owner'; else fail "the owners set were
$(cat "$world/fake/chown.log")
want
$want_chowns"; fi
if grep -qx 'envoy-sessions:x:2301:alice' "$world/fake/group" && grep -qx -- '--system -- envoy-sessions' "$world/fake/groupadd.log"; then
  pass 'the group envoy-sessions holds the sessions user alone'
else fail "the group is $(grep envoy-sessions "$world/fake/group")"; fi
want_env="$env_before
ENVOY_UID=2101
ENVOY_GID=2101
ENVOY_STATE_DIR=$state
ENVOY_SOCKET_DIR=$state/sessions
DISPATCH_NATS_TOKEN_DIR=$state/private/dispatch-nats"
if [ "$(cat "$world/compose/.env")" = "$want_env" ]; then pass 'the env file gains the installation'"'"'s settings'; else fail "the env file is
$(cat "$world/compose/.env")"; fi
if grep -q 'run --rm --entrypoint id ghcr.io/cybermonklabs/legion/envoy:test-tag -u' "$world/fake/docker.log"; then pass 'the image envoy uid is read from the pinned image'; else fail 'the image was not asked for its envoy uid'; fi

env_after=$(cat "$world/compose/.env")
inodes=$("$real_stat" -c '%i' "$state" "$state/sessions" "$state/private" "$state/private/dispatch-nats")
install --sessions-user alice --state-dir "$state"
if [ "$status" -eq 0 ] && [ "$(cat "$world/compose/.env")" = "$env_after" ] &&
  [ "$("$real_stat" -c '%i' "$state" "$state/sessions" "$state/private" "$state/private/dispatch-nats")" = "$inodes" ]; then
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
    [[ $resolved == *"source: $state/private/dispatch-nats"* && $resolved == *"source: $state/sessions"* && $resolved == *'user: 2101:2101'* ]]; then
    pass "Compose $version resolves the setup with the installed settings"
  else fail "Compose $version: $resolved"; fi
  if unresolved=$(cd "$world/compose" && "$wrapper" compose -f single-node.compose.yml --env-file single-node.env.example config 2>&1); then
    fail "Compose $version resolved the setup with no installation"
  elif [[ $unresolved == *ENVOY_IMAGE_TAG* || $unresolved == *ENVOY_UID* || $unresolved == *ENVOY_MACHINE_ID* ]]; then
    pass "Compose $version refuses the setup before an installation, naming a setting it needs"
  else fail "Compose $version refused the uninstalled setup without naming a setting: $unresolved"; fi
done

new_world conflict
echo "DISPATCH_NATS_TOKEN_DIR=/srv/elsewhere" >>"$world/compose/.env"
installs_as
refused 'an env file naming another token directory' DISPATCH_NATS_TOKEN_DIR
made_nothing 'the token directory conflict'

for filesystem in tmpfs ramfs; do
  new_world "$filesystem"
  FAKE_FS_TYPE=$filesystem install --sessions-user alice --state-dir "$world/disk/state"
  refused "a state directory on a $filesystem" "on a $filesystem"
  made_nothing "the $filesystem refusal"
done
if [ "$("$real_stat" -f -c %T /dev/shm)" != tmpfs ]; then
  fail "UNKNOWN: stat -f -c %T reads /dev/shm as $("$real_stat" -f -c %T /dev/shm), not tmpfs, so the type the script reads is not the one a tmpfs reports here"
fi

for volatile in /run/user/2201/envoy /run/envoy /tmp/envoy /var/tmp/envoy /dev/shm/envoy; do
  new_world "volatile${volatile//\//-}"
  install --sessions-user alice --state-dir "$volatile/state"
  refused "a state directory under ${volatile%/envoy}" "under"
done

new_world symlink
mkdir -p "$world/disk/real"
ln -s "$world/disk/real" "$world/disk/link"
install --sessions-user alice --state-dir "$world/disk/link/state"
refused 'a state directory a symlink reaches' symlink
made_nothing 'the symlink refusal'

new_world open
chmod 0777 "$world/disk"
installs_as
refused 'a state directory under a directory any user can write' 'a user other than root'
made_nothing 'the open parent refusal'
chmod 0755 "$world/disk"
chmod 0666 "$world/compose/.env"
installs_as
refused 'an env file any user can write' 'a user other than root'
chmod 0644 "$world/compose/.env"

new_world clash
install --sessions-user envoyclash --state-dir "$world/disk/state"
refused "a sessions user with the image envoy uid" "uid 999"
made_nothing 'the envoy uid refusal'
install --sessions-user envoy-single-node --state-dir "$world/disk/state"
refused "the setup's user as the sessions user" "setup's user"

new_world engines
for security in '["name=rootless"]' '["name=seccomp,profile=builtin","name=userns"]'; do
  FAKE_SECURITY="$security" install --sessions-user alice --state-dir "$world/disk/state"
  refused "a Docker Engine with $security" 'Docker Engine'
done
made_nothing 'the engine refusals'

new_world notroot
FAKE_RUN_UID=1000 install --sessions-user alice --state-dir "$world/disk/state"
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

new_world dockergroup
sed -i 's/^docker:x:2400:$/docker:x:2400:alice/' "$world/fake/group"
installs_as
if [ "$status" -eq 0 ] && [[ $output == *"warning"*"group docker"* ]]; then pass 'a sessions user in the docker group is warned about and installed'; else fail "the docker group case: exit $status: $output"; fi

new_world reserve
sed -i '/^envoy-single-node:/d' "$world/fake/passwd" "$world/fake/group"
FAKE_SETUP_GID=998 install --sessions-user alice --state-dir "$world/disk/state"
if [ "$status" -eq 0 ] && grep -q -- '--system --uid 998 --user-group' "$world/fake/useradd.log" && grep -q '^ENVOY_UID=998$' "$world/compose/.env"; then
  pass 'the setup uid is reserved below the image envoy uid 999 it must not share'
else fail "the reservation: exit $status: $output; useradd $(cat "$world/fake/useradd.log" 2>/dev/null)"; fi

if [ "$failures" -ne 0 ]; then
  printf 'single-node-install: %d failed\n' "$failures"
  exit 1
fi
printf 'single-node-install: the install, a rerun, Compose 2.40.3 and 2.12.2, and each refusal: PASS\n'
