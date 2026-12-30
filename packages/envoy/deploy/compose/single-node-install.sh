#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
usage: sudo single-node-install.sh --sessions-user <user> --dispatch-user <user> [--state-dir <dir>]
                                   [--env-file <file>]

Run it as root, through sudo, from a copy of the compose directory that only root and the user who
starts Dispatch can write (the release's packages/envoy/deploy/compose copied into, for example,
/opt/envoy-single-node), once before the first `docker compose -f single-node.compose.yml up`
there, and again after you change the machine's users or ports or copy another release. It needs the
env file (.env beside this script unless --env-file names another) to set ENVOY_IMAGE_TAG, the one
release that every Envoy program of the setup runs and that the copy came from.

It reserves the setup's uid, the system user envoy-single-node with a group of its own, other than
the uid of the image's user envoy, which Dispatch's container runs as. It makes the group
envoy-sessions, whose one member is the sessions' OS user (--sessions-user), and the group
envoy-dispatch, whose one member is the user who starts Dispatch (--dispatch-user). It makes the
state directory (--state-dir, /var/lib/envoy-single-node unless given), owner root, mode 0711, which
every user can pass through and none but root can list or write, and, in it:

  sessions/                   the issuer's socket directory: owner the setup's uid, group
                              envoy-sessions with the setgid bit, mode 2750, so only those two
                              enter it
  private/                    owner the setup's uid, group envoy-dispatch, mode 0750: only the
                              setup's uid and the user who starts Dispatch enter it
  private/dispatch-nats/      Dispatch's NATS token directory, DISPATCH_NATS_TOKEN_DIR: owner the
                              setup's uid, mode 0755
  private/dispatch-account/   Dispatch's token directory for the listener, ENVOY_ACCOUNT_TOKEN_DIR:
                              owner the setup's uid, mode 0755

and writes into the env file each of ENVOY_UID, ENVOY_GID, ENVOY_STATE_DIR, ENVOY_SOCKET_DIR,
DISPATCH_NATS_TOKEN_DIR and ENVOY_ACCOUNT_TOKEN_DIR that it does not set yet; a setting the file
holds with another value is refused, naming it.

It refuses, before it changes anything:
  - a run that is not root's;
  - a Docker Engine that runs rootless or with a user-namespace remap (docker info's security
    options), since a container's uid would then be another host uid;
  - an ENVOY_IMAGE_TAG that is neither a release version nor a full commit, such as latest, which can
    move to a release that this copy of the compose directory does not match;
  - a published port (NATS_PORT, ENVOY_BROKER_PORT, ENVOY_LISTENER_PORT, from the env file or
    their defaults 422, 930 and 920) at or above net.ipv4.ip_unprivileged_port_start, where any
    local user could take the port while its service is down;
  - a sessions' user whose uid is the setup's or the image's envoy uid;
  - a user who starts Dispatch who is the sessions' user;
  - a group envoy-sessions or envoy-dispatch with a member other than its one user, or that is
    another user's own group;
  - a state directory that is not absolute, that a symlink reaches, that is under /run, /dev/shm,
    /tmp or /var/tmp, or that is on a tmpfs or a ramfs, since Dispatch's token directories in it
    must last across reboots and logouts;
  - an ENVOY_ACCOUNT_TOKEN_DIR that is the same directory as DISPATCH_NATS_TOKEN_DIR;
  - a state, token or socket directory that a user other than root and the setup's uid can write,
    itself or through a directory above it;
  - a compose directory or env file that a user other than root, the setup's uid and the user who
    starts Dispatch can write, itself or through a directory above it.
It warns, and goes on, where the sessions' user is root or a member of the group docker, since the
setup then separates no principal from that user. A run over an installation checks and sets each
owner, mode and membership again, and never removes or makes again a directory that is there.
EOF
}

fail() {
  printf 'single-node-install: refused: %s\n' "$*" >&2
  exit 1
}

warn() { printf 'single-node-install: warning: %s\n' "$*" >&2; }

here=$(cd "$(dirname "$0")" && pwd)
setup_user=envoy-single-node sessions_group=envoy-sessions dispatch_group=envoy-dispatch
sessions_user='' dispatch_user='' state_dir=/var/lib/envoy-single-node env_file=$here/.env
while [ "$#" -gt 0 ]; do
  case $1 in
    --sessions-user | --dispatch-user | --state-dir | --env-file)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then
        usage >&2
        exit 2
      fi
      case $1 in
        --sessions-user) sessions_user=$2 ;;
        --dispatch-user) dispatch_user=$2 ;;
        --state-dir) state_dir=$2 ;;
        --env-file) env_file=$2 ;;
      esac
      shift 2
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    *)
      usage >&2
      exit 2
      ;;
  esac
done
if [ -z "$sessions_user" ] || [ -z "$dispatch_user" ]; then
  usage >&2
  exit 2
fi

[ "$(id -u)" = 0 ] || fail "run it as root, through sudo: it makes a user, a group and the owners of the setup's directories"

security=$(docker info --format '{{json .SecurityOptions}}') || fail "docker info did not answer; the setup runs on a rootful Docker Engine this user can reach"
case $security in
  *name=rootless*) fail "the Docker Engine runs rootless, where a container's uid is another host uid, which cannot write the directories the setup's uid owns; run the setup on a rootful Docker Engine" ;;
  *name=userns*) fail "the Docker Engine remaps user namespaces, where a container's uid is another host uid, which cannot write the directories the setup's uid owns; run the setup on a Docker Engine with no remap" ;;
esac

[ -f "$env_file" ] || fail "there is no env file $env_file; copy single-node.env.example to it and set ENVOY_IMAGE_TAG and ENVOY_MACHINE_ID first"
env_text=$(cat -- "$env_file") || fail "could not read $env_file"
lines=()
[ -z "$env_text" ] || mapfile -t lines <<<"$env_text"
setting_of() {
  local line value='' at
  for at in "${!lines[@]}"; do
    line=${lines[$at]#"${lines[$at]%%[![:space:]]*}"}
    line=${line#export }
    [ "${line%%=*}" = "$1" ] && [ "$line" != "$1" ] || continue
    value=${line#*=}
    case $value in
      \"*\") value=${value:1:${#value}-2} ;;
      \'*\') value=${value:1:${#value}-2} ;;
    esac
  done
  printf '%s' "$value"
}
image_tag=$(setting_of ENVOY_IMAGE_TAG)
[ -n "$image_tag" ] || fail "$env_file sets no ENVOY_IMAGE_TAG, and the image's envoy uid is read from that image"
[[ $image_tag =~ ^([0-9a-f]{40}|[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?)(@sha256:[0-9a-f]{64})?$ ]] ||
  fail "$env_file sets ENVOY_IMAGE_TAG to $image_tag, which names no release: set the release version or the full commit that this copy of the compose directory came from"
envoy_uid=$(docker run --rm --entrypoint id "ghcr.io/cybermonklabs/legion/envoy:$image_tag" -u) ||
  fail "could not read the uid of the user envoy in ghcr.io/cybermonklabs/legion/envoy:$image_tag"

unprivileged=$(docker run --rm --network host --entrypoint cat "ghcr.io/cybermonklabs/legion/envoy:$image_tag" /proc/sys/net/ipv4/ip_unprivileged_port_start) ||
  fail "could not read the host's net.ipv4.ip_unprivileged_port_start, below which only root binds a port, through ghcr.io/cybermonklabs/legion/envoy:$image_tag on the host's network"
[[ $unprivileged =~ ^[0-9]+$ ]] || fail "net.ipv4.ip_unprivileged_port_start is $unprivileged, which is no port"
for published in NATS_PORT:422 ENVOY_BROKER_PORT:930 ENVOY_LISTENER_PORT:920; do
  name=${published%%:*}
  port=$(setting_of "$name")
  told="$env_file sets $name to $port"
  if [ -z "$port" ]; then
    port=${published#*:}
    told="$name is $port by default"
  fi
  [[ $port =~ ^[1-9][0-9]{0,4}$ ]] && [ "$port" -le 65535 ] || fail "$told, which is no port"
  [ "$port" -lt "$unprivileged" ] ||
    fail "$told, at or above net.ipv4.ip_unprivileged_port_start ($unprivileged), so any local user could take that port while its service is down and read what a client sends it; set $name below $unprivileged in $env_file"
done

id -u -- "$sessions_user" >/dev/null 2>&1 || fail "there is no user $sessions_user"
sessions_uid=$(id -u -- "$sessions_user")
[ "$sessions_uid" != "$envoy_uid" ] || fail "the sessions' user $sessions_user has the uid $sessions_uid of the image's user envoy, which reads Dispatch's token"
if [ "$sessions_uid" = 0 ]; then
  warn "the sessions' user is root, which reads every token on the machine: the setup separates no principal from its sessions"
fi
case " $(id -Gn -- "$sessions_user") " in
  *" docker "*) warn "the sessions' user $sessions_user is in the group docker, which reads every volume: the setup separates no principal from its sessions" ;;
esac
id -u -- "$dispatch_user" >/dev/null 2>&1 || fail "there is no user $dispatch_user"
dispatch_uid=$(id -u -- "$dispatch_user")
[ "$dispatch_uid" != "$sessions_uid" ] || fail "the user who starts Dispatch, $dispatch_user, is the sessions' user $sessions_user (uid $sessions_uid), whose sessions would then read Dispatch's token"

setup_uid='' setup_gid='' reserve=''
if id -u -- "$setup_user" >/dev/null 2>&1; then
  setup_uid=$(id -u -- "$setup_user")
  setup_gid=$(id -g -- "$setup_user")
  [ "$setup_uid" != "$envoy_uid" ] || fail "the setup's user $setup_user has the uid $setup_uid of the image's user envoy, which Dispatch's container runs as"
  [ "$sessions_uid" != "$setup_uid" ] || fail "the sessions' user $sessions_user is the setup's user $setup_user, whose files hold every service's token"
else
  reserve=999
  while [ "$reserve" = "$envoy_uid" ] || [ "$reserve" = "$sessions_uid" ] || getent passwd "$reserve" >/dev/null || getent group "$reserve" >/dev/null; do
    reserve=$((reserve - 1))
    [ "$reserve" -ge 100 ] || fail "no free system uid and gid from 100 to 999 for $setup_user"
  done
  setup_uid=$reserve setup_gid=$reserve
fi
lone_member() {
  local group=$1 user=$2 entered=$3 members member line gid primary
  members=$(getent group "$group" | cut -d: -f4) || members=''
  for member in ${members//,/ }; do
    [ "$member" = "$user" ] || fail "the group $group has the member $member beside $user; remove it (gpasswd -d $member $group)"
  done
  if line=$(getent group "$group"); then
    gid=$(printf '%s' "$line" | cut -d: -f3)
    primary=$(getent passwd | awk -F: -v gid="$gid" -v user="$user" '$4 == gid && $1 != user { print $1; exit }')
    [ -z "$primary" ] || fail "the user $primary has the group $group as its own group, which lets it into $entered"
  fi
}
lone_member "$sessions_group" "$sessions_user" "the issuer's socket directory"
lone_member "$dispatch_group" "$dispatch_user" "the directory above Dispatch's token directory"

case $state_dir in
  /*) ;;
  *) fail "the state directory $state_dir is not an absolute path" ;;
esac
state=$(realpath -m -- "$state_dir")
[ "$state" = "${state_dir%/}" ] || fail "the state directory $state_dir is reached through a symlink or is not written plainly ($state); name the directory itself"
for volatile in /run /dev/shm /tmp /var/tmp; do
  case $state/ in
    "$volatile"/*) fail "the state directory $state is under $volatile, which the system empties; Dispatch's token directory must last across reboots and logouts" ;;
  esac
done
existing=$state
until [ -e "$existing" ]; do existing=$(dirname -- "$existing"); done
filesystem=$(stat -f -c %T -- "$existing") || fail "could not read the file system of $existing"
case $filesystem in
  tmpfs | ramfs) fail "the state directory $state is on a $filesystem ($existing), which a reboot empties; Dispatch's token directory must be on the machine's disk" ;;
esac
socket_dir=$state/sessions private=$state/private token_dir=$state/private/dispatch-nats account_dir=$state/private/dispatch-account
for dir in "$socket_dir" "$private" "$token_dir" "$account_dir"; do
  if [ -L "$dir" ]; then fail "$dir is a symlink; the install makes and names the directory itself"; fi
done

writer_other_than_setup() {
  local uid gid mode name
  read -r uid gid mode < <(stat -c '%u %g %a' -- "$1") || {
    printf 'a user it could not read'
    return 0
  }
  mode=$((8#$mode))
  if [ "$uid" != 0 ] && [ "$uid" != "$2" ] && [ "$uid" != "${4:-0}" ] && ((mode & 8#200)); then
    name=$(getent passwd "$uid" | cut -d: -f1) || name=$uid
    printf 'the user %s' "${name:-$uid}"
    return 0
  fi
  if [ "$gid" != "$3" ] && ((mode & 8#020)); then
    name=$(getent group "$gid" | cut -d: -f1) || name=$gid
    printf 'the group %s' "${name:-$gid}"
    return 0
  fi
  if ((mode & 8#002)); then
    printf 'every user'
    return 0
  fi
  return 1
}
check_writers() {
  local path writer advice="choose a state directory whose every parent only root can write"
  case $1 in
    "$here" | "$env_file") advice="copy the compose directory into a directory only root, the setup's uid and the user who starts Dispatch can write (sudo install -d -m 0755 /opt/envoy-single-node, then sudo cp <checkout>/packages/envoy/deploy/compose/* /opt/envoy-single-node/) and run this script and docker compose from there" ;;
  esac
  path=$(realpath -m -- "$1")
  while :; do
    if [ -e "$path" ] && writer=$(writer_other_than_setup "$path" "$2" "$3" "${4:-}"); then
      fail "$path, which holds $1, can be written by $writer ($(stat -c '%U:%G %a' -- "$path")), who could move Dispatch's token directory or choose the next image; $advice"
    fi
    [ "$path" != / ] || break
    path=$(dirname -- "$path")
  done
}
check_writers "$state" "$setup_uid" "$setup_gid"
for path in "$here" "$env_file"; do
  check_writers "$path" "$setup_uid" "$setup_gid" "$dispatch_uid"
done

held_nats=$(setting_of DISPATCH_NATS_TOKEN_DIR) held_account=$(setting_of ENVOY_ACCOUNT_TOKEN_DIR)
same=$(realpath -m -- "${held_nats:-$token_dir}")
[ "$(realpath -m -- "${held_account:-$account_dir}")" != "$same" ] ||
  fail "ENVOY_ACCOUNT_TOKEN_DIR and DISPATCH_NATS_TOKEN_DIR name one directory, $same; Dispatch's NATS token and its token for the listener each need a directory of their own"

held_conflict() {
  local held
  held=$(setting_of "$1")
  [ -z "$held" ] || [ "$held" = "$2" ] || fail "$env_file sets $1 to $held, and this installation's is $2; correct or remove that line"
}
held_conflict ENVOY_STATE_DIR "$state"
held_conflict ENVOY_SOCKET_DIR "$socket_dir"
held_conflict DISPATCH_NATS_TOKEN_DIR "$token_dir"
held_conflict ENVOY_ACCOUNT_TOKEN_DIR "$account_dir"
if [ -z "$reserve" ]; then
  held_conflict ENVOY_UID "$setup_uid"
  held_conflict ENVOY_GID "$setup_gid"
elif [ -n "$(setting_of ENVOY_UID)$(setting_of ENVOY_GID)" ]; then
  fail "$env_file sets ENVOY_UID or ENVOY_GID, and there is no user $setup_user that they name; remove those lines"
fi

if [ -n "$reserve" ]; then
  useradd --system --uid "$reserve" --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin -- "$setup_user" ||
    fail "could not make the setup's user $setup_user"
  setup_uid=$(id -u -- "$setup_user")
  setup_gid=$(id -g -- "$setup_user")
fi
join_group() {
  getent group "$1" >/dev/null || groupadd --system -- "$1" || fail "could not make the group $1"
  case ",$(getent group "$1" | cut -d: -f4)," in
    *",$2,"*) ;;
    *) gpasswd -a "$2" "$1" >/dev/null || fail "could not add $2 to $1" ;;
  esac
}
join_group "$sessions_group" "$sessions_user"
join_group "$dispatch_group" "$dispatch_user"
sessions_gid=$(getent group "$sessions_group" | cut -d: -f3)
dispatch_gid=$(getent group "$dispatch_group" | cut -d: -f3)

desired=("ENVOY_UID=$setup_uid" "ENVOY_GID=$setup_gid" "ENVOY_STATE_DIR=$state" "ENVOY_SOCKET_DIR=$socket_dir" "DISPATCH_NATS_TOKEN_DIR=$token_dir" "ENVOY_ACCOUNT_TOKEN_DIR=$account_dir")

[ -d "$state" ] || mkdir -p -- "$state"
[ -d "$socket_dir" ] || mkdir -- "$socket_dir"
[ -d "$private" ] || mkdir -- "$private"
[ -d "$token_dir" ] || mkdir -- "$token_dir"
[ -d "$account_dir" ] || mkdir -- "$account_dir"
chown -- 0:0 "$state"
chmod 0711 -- "$state"
chown -- "$setup_uid:$sessions_gid" "$socket_dir"
chmod 2750 -- "$socket_dir"
chown -- "$setup_uid:$setup_gid" "$token_dir"
chmod 0755 -- "$token_dir"
chown -- "$setup_uid:$setup_gid" "$account_dir"
chmod 0755 -- "$account_dir"
chown -- "$setup_uid:$dispatch_gid" "$private"
chmod 0750 -- "$private"
for path in "$state" "$socket_dir" "$private" "$token_dir" "$account_dir"; do
  check_writers "$path" "$setup_uid" "$setup_gid"
done
for path in "$here" "$env_file"; do
  check_writers "$path" "$setup_uid" "$setup_gid" "$dispatch_uid"
done

for setting in "${desired[@]}"; do
  name=${setting%%=*} placed=''
  for at in "${!lines[@]}"; do
    line=${lines[$at]#"${lines[$at]%%[![:space:]]*}"}
    line=${line#export }
    [ "${line%%=*}" = "$name" ] && [ "$line" != "$name" ] || continue
    [ -n "${line#*=}" ] || lines[at]=$setting
    placed=1
  done
  [ -n "$placed" ] || lines+=("$setting")
done
updated=$(printf '%s\n' "${lines[@]}")
[ "$updated" = "$env_text" ] || printf '%s\n' "$updated" >"$env_file"
printf 'single-node-install: the setup runs as %s (%s:%s); its sessions run as %s, the one member of %s; Dispatch starts as %s, the one member of %s; %s holds %s\n' \
  "$setup_user" "$setup_uid" "$setup_gid" "$sessions_user" "$sessions_group" "$dispatch_user" "$dispatch_group" "$env_file" "${desired[*]}"
