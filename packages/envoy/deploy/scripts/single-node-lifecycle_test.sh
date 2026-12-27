#!/usr/bin/env bash
# shellcheck disable=SC2016
set -euo pipefail
umask 022

group_names=(fresh-install start-checks image-changes install-refusals named-only named-only-overrides
  earlier-setup interrupted-install adoption adoption-forms
  adoption-approval adoption-refusals adoption-rollback adoption-recovery adoption-interrupted)
if [[ "$*" == --groups ]]; then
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
    printf 'usage: single-node-lifecycle_test.sh <group>, <group> one of these (--groups prints them):\n'
    printf '  %s\n' "${group_names[@]}"
  } >&2
  exit 2
fi

unset DATABASE_URL NATS_URLS ENVOY_IMAGE_TAG ENVOY_DISPATCH_IMAGE_TAG ENVOY_INSTALLATION_STATE ENVOY_URL ENVOY_ACCOUNT_TOKEN_DIR \
  ENVOY_ACCOUNT_TOKEN_FILE ENVOY_ACCOUNT_GOOGLE_AUDIENCE DISPATCH_NATS_TOKEN_DIR DISPATCH_SERVER_URL DISPATCH_AGENT_TOKEN

here=$(cd "$(dirname "$0")" && pwd)
root=$(realpath "$(mktemp -d)")
trap 'chmod -R u+rwx "$root" 2>/dev/null; rm -rf "$root"' EXIT
# shellcheck source=SCRIPTDIR/compose-2.12.2_test.sh
. "$here/compose-2.12.2_test.sh"
make_test_compose "${DOCKER_COMPOSE_2_40_3:-}" 2.40.3 "$root/compose-2.40.3" ||
  { printf 'single-node-lifecycle: UNKNOWN: could not run the declared Compose 2.40.3 binary\n' >&2; exit 1; }
make_test_compose "${DOCKER_COMPOSE_2_12_2:-}" 2.12.2 "$root/compose-2.12.2" ||
  { printf 'single-node-lifecycle: UNKNOWN: could not run the declared Compose 2.12.2 binary\n' >&2; exit 1; }
real_compose=$root/compose-2.40.3
failures=0
output='' status=0
pass() { printf 'PASS: %s\n' "$1"; }
fail() {
  printf 'FAIL: %s\n--- exit %s, output:\n%s\n--- docker:\n%s\n' "$1" "$status" "$output" "$(cat "$world/fake/docker.log" 2>/dev/null)"
  failures=$((failures + 1))
}

real_stat=$(command -v stat) real_cat=$(command -v cat)
operator=$(id -u)
bin=$root/bin
mkdir -p "$bin"

cat >"$bin/docker" <<'EOF'
#!/usr/bin/env python3
import json
import os
from pathlib import Path
import subprocess
import sys

fake = Path(os.environ["DOCKER_FAKE"])
words = sys.argv[1:]
if words[0] == "compose" and ("config" in words or "version" in words):
    os.execv(os.environ["DOCKER_REAL_COMPOSE"], [os.environ["DOCKER_REAL_COMPOSE"], *words])
with open(fake / "docker.log", "a", encoding="utf-8") as log:
    log.write(" ".join(words) + "\n")

def hook(name, image):
    path = fake / name
    if path.exists():
        ran = subprocess.run(["bash", str(path), image], env={**os.environ, "LIFECYCLE": str(os.getppid())}, check=False)
        if ran.returncode:
            sys.exit(ran.returncode)

def start(project, config):
    service = config["services"]["dispatch"]
    hook("hook-up", service["image"])
    mounts = []
    for mount in service.get("volumes") or []:
        if mount["type"] == "volume":
            name = config["volumes"][mount["source"]]["name"]
            mounts.append({"Type": "volume", "Name": name, "Source": "/volumes/" + name, "Destination": mount["target"]})
        else:
            mounts.append({"Type": "bind", "Source": mount["source"], "Destination": mount["target"]})
    environment = {name: str(value or "").replace("$$", "$") for name, value in service["environment"].items()}
    (fake / "containers" / project).write_text(json.dumps({
        "Id": project, "Image": "sha256:" + service["image"], "Mounts": mounts,
        "Config": {"Image": service["image"], "Env": ["PATH=/usr/bin", *(f"{name}={value}" for name, value in environment.items())]},
        "HostConfig": {"NetworkMode": service.get("network_mode") or "bridge"},
    }))

def guard(config, arguments):
    service = config["services"]["dispatch"]
    environment = service["environment"]
    action = arguments[2]
    if action == "record":
        print(json.dumps({"version": 1, "browser_host": environment["DISPATCH_LISTEN_HOST"], "browser_port": int(environment["DISPATCH_PORT"])}))
    if action == "check" and (fake / "fail-check").exists():
        sys.exit("dispatch-guard: refused: " + (fake / "fail-check").read_text().strip())
    if action == "empty-database" and (fake / "database-used").exists():
        sys.exit("dispatch-guard: refused: the Dispatch database holds tables")

def compose(words):
    project, files = "", []
    while words[0].startswith("-"):
        if words[0] == "-p":
            project = words[1]
        if words[0] == "-f":
            files.append(words[1])
        words = words[2:]
    config = json.loads(Path(files[0]).read_text())
    container = fake / "containers" / project
    verb, services = words[0], [word for word in words[1:] if word in config["services"]]
    if verb == "up" and services == ["dispatch"]:
        start(project, config)
    elif verb == "up" and services == ["broker"]:
        if (fake / "fail-init").exists():
            sys.exit("service init didn't complete successfully")
        for volume in config["volumes"].values():
            (fake / "volumes" / volume["name"]).touch()
        (fake / "base" / project).write_text(files[0])
    elif verb == "up" and services == ["role-service"]:
        if (fake / "old-configuration").exists():
            sys.exit("provision: the hub runs an older configuration than init rendered")
        if (fake / "fail-provision").exists():
            sys.exit("provision failed")
        if not (fake / "generation").exists():
            (fake / "generation").write_text("1")
    elif verb == "stop" and services == ["dispatch"]:
        hook("hook-stop", config["services"]["dispatch"]["image"])
        container.unlink(missing_ok=True)
    elif verb == "exec" and services == ["nats"] and "cmp" in words:
        sys.exit((fake / "old-configuration").exists())
    elif verb == "restart" and services == ["nats"]:
        (fake / "old-configuration").unlink(missing_ok=True)
    elif verb == "run" and services == ["dispatch"]:
        guard(config, words[words.index("dispatch") + 1:])
    elif verb == "run" and "advance" in words:
        generation = fake / "generation"
        generation.write_text(str(int(generation.read_text()) + 1) if generation.exists() else words[-1])
    elif verb == "run" and "show" in words:
        print(json.dumps({"generation": int((fake / "generation").read_text())}))

def client(command):
    if "pg_dump" in command:
        print("a dump")
    elif "server_version_num" in command:
        print("160004")
    elif (fake / "schema-unreadable").exists():
        sys.exit(2)
    else:
        print("t\n" + (fake / "schema").read_text(), end="")

if words[0] == "compose":
    compose(words[1:])
elif words[0] == "run":
    client(words[-1])
elif words[0] == "ps":
    project = next(word for word in words if "compose.project=" in word).rsplit("=", 1)[1]
    if "-a" in words:
        if (fake / "base" / project).exists():
            print("hub " + (fake / "base" / project).read_text())
        if (fake / "old-containers").exists() and project == "envoy-single-node":
            print("old-hub /srv/earlier/single-node.compose.yml")
    elif (fake / "containers" / project).exists():
        print(project)
elif words[0] == "inspect":
    print("[" + (fake / "containers" / words[1]).read_text() + "]")
elif words[:2] == ["image", "inspect"]:
    image = words[-1] if words[-1].startswith("sha256:") else "sha256:" + words[-1]
    print(image if "--format" in words else json.dumps([{"Id": image, "Config": {"Env": ["PATH=/usr/bin"]}}]))
elif words[:2] == ["volume", "ls"]:
    print("\n".join(path.name for path in (fake / "volumes").iterdir()))
elif words[:2] == ["volume", "inspect"]:
    sys.exit(not (fake / "volumes" / words[2]).exists())
elif words[:2] == ["volume", "create"]:
    (fake / "volumes" / words[2]).touch()
else:
    sys.exit("unexpected docker " + " ".join(words))
EOF
cat >"$bin/curl" <<'EOF'
#!/usr/bin/env python3
import json
import os
from pathlib import Path
import sys
import urllib.parse

fake = Path(os.environ["DOCKER_FAKE"])
running = [json.loads(path.read_text()) for path in (fake / "containers").iterdir()]

def fails(name):
    return (fake / name).exists() and any((fake / name).read_text().strip() in container["Config"]["Image"] for container in running)

if not running or fails("fail-health"):
    sys.exit(7)
if sys.argv[-1].endswith("/healthz"):
    print('{"ok":true,"nats":true}')
else:
    environment = dict(pair.split("=", 1) for pair in running[0]["Config"]["Env"])
    origin = "https://wrong.example" if fails("fail-sign-in") else environment["DISPATCH_SERVER_URL"]
    print("https://signin.example/authorize?redirect_uri=" + urllib.parse.quote(origin + "/auth/callback", safe=""), end="")
EOF
cat >"$bin/stat" <<EOF
#!/usr/bin/env bash
if [ "\$1" = -f ]; then echo ext2/ext3; exit 0; fi
[ "\$1 \$2" = '-c %u %g %a %F' ] || exec '$real_stat' "\$@"
world=\${DOCKER_FAKE%/fake}
shift 3
for path; do
  read -r mode kind < <('$real_stat' -c '%a %F' -- "\$path") || exit 1
  owner='0 0'
  case \$path in
    "\$world/state/sessions") owner='2101 2301' ;;
    "\$world/state/private") owner='2101 2302' ;;
    "\$world/state/private/"*) owner='2101 2101' ;;
    "\$world/state/project-authority") owner='999 2303' ;;
    "\$world/state/issuer-public") owner='2101 2304' ;;
    "\$world/state/installation") owner='$operator 2302' ;;
    "\$world/state/installation/guard") owner='$operator 999' ;;
    "\$world"/*) ;;
    *) mode=755 ;;
  esac
  [ "\$path" != "\$('$real_cat' "\$DOCKER_FAKE/user-owned" 2>/dev/null)" ] || owner='2203 2203'
  printf '%s %s %s\n' "\$owner" "\$mode" "\$kind"
done
EOF
cat >"$bin/cat" <<EOF
#!/usr/bin/env bash
if [ "\$*" = /proc/sys/net/ipv4/ip_unprivileged_port_start ]; then echo 1024; exit 0; fi
exec '$real_cat' "\$@"
EOF
cat >"$bin/systemctl" <<'EOF'
#!/usr/bin/env bash
world=${DOCKER_FAKE%/fake}
case $2 in
  show)
    [ "$1 $3" = '--user envoy-autodeploy.service' ] || { echo LoadState=not-found; exit 0; }
    printf 'LoadState=loaded\nActiveState=%s\nUnitFileState=enabled\nMainPID=0\n' "$(<"$DOCKER_FAKE/unit")"
    printf 'ExecStart={ path=/usr/bin/bash ; argv[]=/usr/bin/bash %s/release/scripts/autodeploy.sh ; ignore_errors=no ; }\n' "$world"
    printf 'Environment=COMPOSE_DIR=%s\n' "$(<"$DOCKER_FAKE/unit-directory")"
    ;;
  stop) echo inactive >"$DOCKER_FAKE/unit" ;;
  start) echo active >"$DOCKER_FAKE/unit" ;;
esac
EOF
printf '#!/usr/bin/env bash\nexit 1\n' >"$bin/pgrep"
printf '#!/usr/bin/env bash\n' >"$bin/sleep"
chmod +x "$bin"/*

canary=s%40cret-canary
database=postgres://dispatch:$canary@db.example:5432/dispatch?sslmode=require

new_world() {
  world=$root/world-$1
  setup_env=$world/release/compose/.env
  host_env=$world/host/.env
  state=$world/state/installation/state.json
  mkdir -p "$world/release/compose" "$world/release/scripts" "$world/host" "$world/approvals" "$world/fake/containers" "$world/fake/volumes" "$world/fake/base" \
    "$world/state/sessions" "$world/state/private/dispatch-nats" "$world/state/private/dispatch-account" \
    "$world/state/project-authority" "$world/state/issuer-public" "$world/state/installation/guard"
  cp "$here/../compose/"*.yml "$here/../compose/"*.example "$here/../compose/"*.sh "$here/../compose/"*.py "$world/release/compose/"
  cp "$here/autodeploy.sh" "$here/compose-refusal.sh" "$here/installed-dispatch.sh" "$world/release/scripts/"
  printf 'a.token\n' | tee "$world/state/private/dispatch-nats/token" >"$world/state/private/dispatch-account/token"
  chmod 0644 "$world/state/private"/*/token
  chmod 0755 "$world/state/private/dispatch-nats" "$world/state/private/dispatch-account"
  chmod 0750 "$world/state/private"
  chmod 2750 "$world/state/sessions" "$world/state/project-authority" "$world/state/issuer-public" "$world/state/installation/guard"
  chmod 0700 "$world/state/installation"
  chmod 0711 "$world/state"
  seq 1 112 >"$world/fake/schema"
  echo active >"$world/fake/unit"
  echo "$world/host" >"$world/fake/unit-directory"
  : >"$world/fake/docker.log"
  cat >"$setup_env" <<EOF
ENVOY_IMAGE_TAG=1.2.3
ENVOY_MACHINE_ID=test-machine
ENVOY_UID=2101
ENVOY_GID=2101
ENVOY_STATE_DIR=$world/state
ENVOY_SOCKET_DIR=$world/state/sessions
DISPATCH_NATS_TOKEN_DIR=$world/state/private/dispatch-nats
ENVOY_ACCOUNT_TOKEN_DIR=$world/state/private/dispatch-account
ENVOY_DISPATCH_UID=999
ENVOY_DISPATCH_GID=999
ENVOY_DISPATCH_OPERATOR_UID=$operator
ENVOY_PROJECT_AUTHORITY_GID=2303
ENVOY_ISSUER_PUBLIC_GID=2304
DISPATCH_PROJECT_VISIBILITY_SOCKET_DIR=$world/state/project-authority
ENVOY_ISSUER_PUBLIC_SOCKET_DIR=$world/state/issuer-public
EOF
}

set_line() {
  grep -v "^$2=" "$1" >"$1.new" || true
  [ "$#" -lt 3 ] || printf '%s=%s\n' "$2" "$3" >>"$1.new"
  mv "$1.new" "$1"
}

new_public_world() {
  new_world "$1"
  cat >>"$setup_env" <<EOF
DATABASE_URL=$database
ENVOY_DISPATCH_DATA_VOLUME=envoy-dispatch-data
DISPATCH_SERVER_URL=http://127.0.0.1:910
DISPATCH_AGENT_TOKEN=agent-token-cret-canary
DISPATCH_SIGNIN_ISSUER=https://signin.example
EOF
}

in_world() {
  env PATH="$bin:$PATH" DOCKER_FAKE="$world/fake" DOCKER_REAL_COMPOSE="$real_compose" "$@"
}
single_node() {
  status=0
  output=$(in_world bash "$world/release/compose/single-node.sh" "$@" 2>&1) || status=$?
  [[ $output != *cret-canary* ]] || fail "single-node.sh $1 printed a secret"
}
env_value() { sed -n "s/^$2=//p" "$1"; }
state_value() { python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))[sys.argv[2]])' "$state" "$1"; }
phase() { python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["phase"])' "$world/state/installation/journal.json"; }
running() {
  python3 - "$world/fake/containers/$1" <<'EOF'
import json, sys
try:
    container = json.load(open(sys.argv[1]))
except FileNotFoundError:
    sys.exit("nothing")
print(container["Config"]["Image"].rsplit(":", 1)[1])
EOF
}
container_env() {
  python3 -c 'import json, sys; print(dict(pair.split("=", 1) for pair in json.load(open(sys.argv[1]))["Config"]["Env"]).get(sys.argv[2], "<absent>"))' "$world/fake/containers/$1" "$2"
}
line_of() { grep -n -m1 -- "$1" "$world/fake/docker.log" | cut -d: -f1; }
started_nothing() { ! grep -qE ' (up|stop|restart)( |$)' "$world/fake/docker.log"; }
succeeded() { if [ "$status" -eq 0 ] && "${@:2}"; then pass "$1"; else fail "$1"; fi; }
refused() {
  if [ "$status" -eq 1 ] && [[ $output == *"single-node: refused: "*"$2"* ]]; then pass "$1"; else fail "$1: want a refusal naming '$2'"; fi
}
unchanged_start_refused() {
  : >"$world/fake/docker.log"
  single_node start
  refused "$1" "$2"
  started_nothing || fail "$1: the refused start started or stopped a service"
}

role_project_access() {
  python3 -c '
import json, sys
services = json.load(open(sys.argv[1]))["services"]
want = json.loads(sys.argv[2])
found_role = False
for name, service in services.items():
    found = {k: v for k, v in (service.get("environment") or {}).items() if k.startswith("ENVOY_ROLE_PROJECT_ACCESS_")}
    if name == "role-service":
        found_role = True
        if found != want:
            sys.exit(1)
    elif found:
        sys.exit(1)
sys.exit(not found_role)
' "$world/state/installation/base.compose.json" "$1"
}

fresh_installed() {
  [ "$(state_value topology)" = integrated ] && [ "$(state_value release)" = 1.2.3 ] && [ -z "$(state_value dispatch_pin)" ] &&
    [ "$(running envoy-single-node)" = 1.2.3 ] && [ -e "$world/fake/volumes/envoy-dispatch-data" ] &&
    [ "$(env_value "$setup_env" ENVOY_INSTALLATION_STATE)" = "$state" ] && [ -z "$(env_value "$setup_env" ENVOY_DISPATCH_IMAGE_TAG)" ] &&
    [ "$(container_env envoy-single-node DISPATCH_PROJECT_VISIBILITY_READERS)" = system:serviceaccount:envoy:role-service=machine ] &&
    role_project_access '{"ENVOY_ROLE_PROJECT_ACCESS_URL":"http://dispatch:8766","ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE":"/run/envoy/token/dispatch"}'
}
installed_world() {
  new_public_world "$1"
  single_node install
  succeeded "the installation that the group $group starts from" fresh_installed
  [ "$failures" -eq 0 ] || exit 1
}

upgraded_together() {
  [ "$(running envoy-single-node)" = 1.3.0 ] && [ "$(env_value "$setup_env" ENVOY_IMAGE_TAG)" = 1.3.0 ] &&
    [ -z "$(env_value "$setup_env" ENVOY_DISPATCH_IMAGE_TAG)" ] && [ -z "$(state_value dispatch_pin)" ]
}
pinned_alone() {
  [ "$(running envoy-single-node)" = 1.4.0 ] && [ "$(env_value "$setup_env" ENVOY_IMAGE_TAG)" = "$1" ] &&
    [ "$(env_value "$setup_env" ENVOY_DISPATCH_IMAGE_TAG)" = 1.4.0 ] && [[ $(env_value "$setup_env" ENVOY_DISPATCH_IMAGE_SCHEMA) == 1.4.0:112-112-* ]] &&
    [ "$(state_value release)" = "$1" ]
}
fresh_refused() {
  single_node install
  refused "$1" "$2"
  if started_nothing && [ ! -e "$state" ]; then :; else fail "$1: the refused install started a service or recorded an installation"; fi
}
named_only() {
  [ "$(state_value topology)" = named-only ] && [ -z "$(ls "$world/fake/containers")" ] &&
    ! grep -qE 'cret-canary|"DATABASE_URL"' "$world/state/installation/base.compose.json" &&
    role_project_access '{"ENVOY_ROLE_PROJECT_ACCESS_MODE":"named-only"}'
}
approve() {
  printf '{"installation":"envoy-dispatch","browser_host":"%s","browser_port":%s,"image":"%s"}\n' "$1" "$2" "$3" >"$world/approvals/approval.json"
}
serve_original() {
  in_world docker compose -p envoy-dispatch --env-file "$host_env" -f "$world/host/dispatch.compose.yml" -f "$world/host/site.yml" config --format json >"$world/fake/original.json"
  in_world docker compose -p envoy-dispatch -f "$world/fake/original.json" up -d dispatch
  : >"$world/fake/docker.log"
  host_env_before=$(<"$host_env")
}
site() {
  printf 'services:\n  dispatch:\n    environment:\n' >"$world/host/site.yml"
  printf '      %s\n' "$@" >>"$world/host/site.yml"
}
host_world() {
  new_world "$1"
  cp "$here/../compose/dispatch.compose.yml" "$world/host/"
  cat >"$host_env" <<EOF
ENVOY_IMAGE_TAG=1.2.3
DATABASE_URL=${database/db.example/127.0.0.1}
DISPATCH_SERVER_URL=http://127.0.0.1:8766
DISPATCH_AGENT_TOKEN=agent-token-cret-canary
DISPATCH_SIGNIN_ISSUER=https://signin.example
NATS_URLS=nats://127.0.0.1:422
ENVOY_URL=http://127.0.0.1:920
DISPATCH_NATS_TOKEN_DIR=$world/state/private/dispatch-nats
ENVOY_ACCOUNT_TOKEN_DIR=$world/state/private/dispatch-account
EOF
  site 'DISPATCH_TRUSTED_PROXY_RANGES: 100.64.7.0/24'
  approve 127.0.0.1 8766 1.3.0
}
adoption=(adopt --dispatch-project envoy-dispatch --image-tag 1.3.0 --updater-unit envoy-autodeploy.service --retained-generation 0)
adopt() {
  single_node "${adoption[@]}" --dispatch-env-file "$host_env" --dispatch-file "$world/host/dispatch.compose.yml" --dispatch-file "$world/host/site.yml" \
    --approval-file "$world/approvals/approval.json"
}
adopted() {
  [ "$(state_value topology)" = host ] && [ "$(running envoy-dispatch)" = 1.3.0 ] && [ "$(phase)" = resumed ] &&
    [ "$(env_value "$host_env" ENVOY_IMAGE_TAG)" = 1.2.3 ] && [ "$(env_value "$host_env" ENVOY_DISPATCH_IMAGE_TAG)" = 1.3.0 ] &&
    [ "$(env_value "$host_env" ENVOY_INSTALLATION_STATE)" = "$state" ] &&
    role_project_access '{"ENVOY_ROLE_PROJECT_ACCESS_URL":"http://dispatch","ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE":"/run/envoy/token/dispatch","ENVOY_ROLE_PROJECT_ACCESS_SOCKET":"/run/envoy/project-authority/dispatch.sock"}'
}
kept_settings() {
  [ "$(container_env envoy-dispatch DISPATCH_TRUSTED_PROXY_RANGES)" = 100.64.7.0/24 ] &&
    [ "$(container_env envoy-dispatch DISPATCH_LISTEN_HOST):$(container_env envoy-dispatch DISPATCH_PORT)" = 127.0.0.1:8766 ] &&
    [ "$(container_env envoy-dispatch DATABASE_URL)" = "${database/db.example/127.0.0.1}" ] &&
    grep -q '"NetworkMode": "host"' "$world/fake/containers/envoy-dispatch" && grep -q '"envoy-dispatch_dispatch-data"' "$world/fake/containers/envoy-dispatch"
}
still_serving() {
  [ "$(running envoy-dispatch)" = 1.2.3 ] && [ "$(<"$host_env")" = "$host_env_before" ] && [ "$(<"$world/fake/unit")" = active ] &&
    [ ! -e "$state" ] && started_nothing
}
adoption_refused() {
  adopt
  refused "$1" "$2"
  still_serving || fail "$1: the refused adoption touched the running Dispatch, the setup's services, the env file or the updater"
}
rolled_back() {
  [ "$status" -eq 1 ] && [ "$(phase)" = rolled-back ] && [ "$(running envoy-dispatch)" = 1.2.3 ] && [ "$(<"$host_env")" = "$host_env_before" ] &&
    [ "$(<"$world/fake/unit")" = active ] && [ ! -e "$state" ] && [ "$(cat "$world/state/installation"/pre-*.dump)" = 'a dump' ]
}
needs_forward_recovery() {
  [ "$status" -eq 1 ] && [ "$(phase)" = forward-recovery ] && [ -z "$(ls "$world/fake/containers")" ] && [ "$(<"$world/fake/unit")" = inactive ]
}
forward() { [ "$(running envoy-dispatch)" = 1.4.0 ] && [ "$(phase)" = resumed ] && [ "$(<"$world/fake/unit")" = active ] && [[ $(state_value dispatch_schema) == 113-113-* ]]; }
recovered() { [ "$(phase)" = "$1" ] && [ "$(running envoy-dispatch)" = 1.2.3 ] && [ "$(<"$world/fake/unit")" = active ] && [ "$(<"$host_env")" = "$host_env_before" ]; }
after_deployment() { [ "$(running envoy-dispatch)" = 1.3.0 ] && [[ $(state_value dispatch_schema) == 113-113-* ]]; }

group_fresh_install() {
  for version in 2.12.2 2.40.3; do
    real_compose=$root/compose-$version
    new_public_world "fresh-$version"
    single_node install
    succeeded "a new public installation runs one Dispatch of its release (Compose $version)" fresh_installed
    if [ "$(line_of 'dispatch-guard empty-database')" -lt "$(line_of 'volume create envoy-dispatch-data')" ] &&
      [ "$(line_of 'volume create envoy-dispatch-data')" -lt "$(line_of ' up .* broker')" ] &&
      [ "$(line_of ' up .* role-service$')" -lt "$(line_of ' up .* listener$')" ] &&
      [ "$(line_of ' up .* listener$')" -lt "$(line_of ' up .* dispatch$')" ]; then
      pass "it proves the database empty before it makes anything, starts role-service before listener, and starts Dispatch last (Compose $version)"
    else fail "the fresh installation's order (Compose $version)"; fi
    single_node stop
    single_node start
    succeeded "a stopped installation starts again (Compose $version)" [ "$(running envoy-single-node)" = 1.2.3 ]
  done

  single_node install
  refused 'a second install' 'records an installation'
}

group_start_checks() {
  installed_world start-checks

  : >"$world/fake/docker.log"
  single_node start
  if [ "$status" -eq 0 ] && ! grep -q ' restart ' "$world/fake/docker.log"; then
    pass 'a start whose configuration did not change leaves the running hub alone'
  else fail 'the start over an unchanged configuration'; fi
  touch "$world/fake/old-configuration"
  single_node start
  succeeded 'a start restarts a hub on an older configuration before it provisions' [ ! -e "$world/fake/old-configuration" ]
  touch "$world/fake/old-configuration" "$world/fake/fail-init"
  single_node start
  refused 'a start whose init fails' 'starting the auth service, the hub and the issuer failed'
  [ -e "$world/fake/old-configuration" ] || fail 'the start whose init failed restarted the running hub'
  rm "$world/fake/fail-init"
  single_node start --retained-generation 9
  refused 'a start whose authority stays below the retained generation' 'below the retained generation 9'
  [ -e "$world/fake/old-configuration" ] || fail 'the start that refused the generation restarted the running hub'

  cat >"$world/release/compose/mixed.yml" <<'EOF'
services:
  provision:
    image: ghcr.io/cybermonklabs/legion/envoy:9.9.9
EOF
  : >"$world/fake/docker.log"
  single_node start --override-file "$world/release/compose/mixed.yml"
  refused 'a broker and a provisioning job of two releases' 'broker and provisioning resolve to different release images'
  started_nothing || fail 'the mixed releases started a service'

  kept=$(<"$setup_env")
  set_line "$setup_env" ENVOY_MACHINE_ID another-machine
  unchanged_start_refused 'a start with a changed setting' 'another ENVOY_MACHINE_ID'
  printf '%s\n' "$kept" >"$setup_env"
  set_line "$setup_env" DISPATCH_SIGNIN_ISSUER https://other.example
  unchanged_start_refused "a start with a changed Dispatch setting that no input list names" "dispatch's setting DISPATCH_SIGNIN_ISSUER"
  printf '%s\n' "$kept" >"$setup_env"
  echo 'the database holds a migration that the image lacks' >"$world/fake/fail-check"
  unchanged_start_refused 'a start whose image lacks an applied migration' 'migration that the image lacks'
  rm "$world/fake/fail-check"
  chmod 2770 "$world/state/project-authority"
  unchanged_start_refused 'a start after a socket directory became writable to a group' "$world/state/project-authority"
  chmod 2750 "$world/state/project-authority"
  rm "$world/state/private/dispatch-nats/token"
  unchanged_start_refused 'a start with no NATS credential' DISPATCH_NATS_TOKEN_DIR
  printf 'a.token\n' >"$world/state/private/dispatch-nats/token"

  rm "$world/fake/volumes/envoy-single-node_postgres-data" "$world/fake/generation"
  unchanged_start_refused 'a start after down -v' 'give --retained-generation'
  single_node start --retained-generation 7
  succeeded 'a start with the retained generation makes the authority above it' [ "$(<"$world/fake/generation")" = 8 ]
}

group_image_changes() {
  installed_world image-changes

  touch "$world/fake/old-configuration"
  single_node upgrade --image-tag 1.3.0
  succeeded 'an upgrade moves a Dispatch that nothing pins, and pins nothing' upgraded_together
  single_node update --image-tag 1.4.0
  succeeded 'an update moves Dispatch alone and pins it' pinned_alone 1.3.0
  touch "$world/fake/old-configuration"
  single_node upgrade --image-tag 1.5.0
  succeeded 'a later upgrade leaves the pinned Dispatch' pinned_alone 1.5.0
  single_node update --image-tag latest
  refused 'an update to a tag that can move' 'neither a release version nor a full commit'
  echo active >"$world/fake/unit"
  single_node update --state-file "$state" --image-tag 1.6.0 --from-updater
  succeeded 'the updater moves an installation through its state file' [ "$(running envoy-single-node)" = 1.6.0 ]
}

group_install_refusals() {
  new_public_world used-database
  touch "$world/fake/database-used"
  fresh_refused 'a new installation over a database in use' 'the Dispatch database holds tables'
  [ ! -e "$world/fake/volumes/envoy-dispatch-data" ] || fail 'the used database left a new identity volume'
  new_public_world used-volume
  touch "$world/fake/volumes/envoy-dispatch-data"
  fresh_refused 'a new installation over an identity that exists' 'envoy-dispatch-data exists'
  new_public_world moving-tag
  set_line "$setup_env" ENVOY_IMAGE_TAG latest
  fresh_refused 'a new installation of a tag that can move' 'the image tag latest'
  new_public_world host-database
  set_line "$setup_env" DATABASE_URL "${database/db.example/127.0.0.1}"
  fresh_refused "a new Dispatch with a database on the host's loopback" 'DATABASE_URL names 127.0.0.1'
  new_public_world high-port
  set_line "$setup_env" ENVOY_DISPATCH_PORT 8766
  fresh_refused 'a new Dispatch on a port that a local user can take' '127.0.0.1:8766'
  new_public_world partial
  set_line "$setup_env" DATABASE_URL
  fresh_refused 'a public installation with no database' DATABASE_URL
  for value in '' private; do
    new_public_world "mode-${value:-empty}"
    set_line "$setup_env" ENVOY_PROJECT_ACCESS_MODE "$value"
    fresh_refused "ENVOY_PROJECT_ACCESS_MODE=${value:-nothing}" 'it is public or named-only'
  done
}

group_named_only() {
  new_world named-only
  set_line "$setup_env" ENVOY_PROJECT_ACCESS_MODE named-only
  set_line "$setup_env" DATABASE_URL "$database"
  single_node install
  succeeded "a named-only installation runs no Dispatch and gives a standalone one's DATABASE_URL to no service" named_only
  single_node start
  succeeded 'a named-only start preserves the explicit runtime mode' named_only
  single_node upgrade --image-tag 1.3.0
  succeeded 'a named-only upgrade preserves the explicit runtime mode' named_only
  for setting in ENVOY_DISPATCH_DATA_VOLUME=envoy-dispatch-data ENVOY_DISPATCH_IMAGE_TAG=1.2.3 ENVOY_ROLE_PROJECT_ACCESS_URL=http://dispatch:8766 \
    ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE=/run/envoy/token/dispatch ENVOY_ROLE_PROJECT_ACCESS_SOCKET=/run/dispatch.sock \
    ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL=socks5h://127.0.0.1:1055 DISPATCH_PROJECT_VISIBILITY_SOCKET=/run/dispatch.sock; do
    new_world "named-only-${setting%%=*}"
    set_line "$setup_env" ENVOY_PROJECT_ACCESS_MODE named-only
    set_line "$setup_env" "${setting%%=*}" "${setting#*=}"
    fresh_refused "a named-only installation with ${setting%%=*}" "${setting%%=*}"
  done
}

group_named_only_overrides() {
  for setting in ENVOY_ROLE_PROJECT_ACCESS_URL=http://dispatch:8766 ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE=/run/envoy/token/dispatch \
    ENVOY_ROLE_PROJECT_ACCESS_SOCKET=/run/envoy/project-authority/dispatch.sock ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL=socks5h://127.0.0.1:1055 \
    ENVOY_ROLE_PROJECT_ACCESS_OTHER=forbidden 'ENVOY_ROLE_PROJECT_ACCESS_URL=""' 'ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE=""' \
    'ENVOY_ROLE_PROJECT_ACCESS_SOCKET=""' 'ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL=""' 'ENVOY_ROLE_PROJECT_ACCESS_OTHER=""' \
    ENVOY_ROLE_PROJECT_ACCESS_MODE=public 'ENVOY_ROLE_PROJECT_ACCESS_MODE=""' ENVOY_ROLE_PROJECT_ACCESS_MODE=null; do
    key=${setting%%=*}
    value=${setting#*=}
    new_world "named-only-override-$key-${value//[^[:alnum:]]/}"
    set_line "$setup_env" ENVOY_PROJECT_ACCESS_MODE named-only
    cat >"$world/release/compose/authority.yml" <<EOF
services:
  role-service:
    environment:
      $key: $value
EOF
    single_node install --override-file "$world/release/compose/authority.yml"
    refused "a named-only installation whose override changes $key to $value" "$key"
    if started_nothing && [ ! -e "$state" ]; then :; else fail "the refused named-only override $key started a service or recorded an installation"; fi
  done
}

group_earlier_setup() {
  for mode in public named-only; do
    new_public_world "earlier-setup-$mode"
    if [ "$mode" = named-only ]; then
      set_line "$setup_env" ENVOY_PROJECT_ACCESS_MODE named-only
      set_line "$setup_env" ENVOY_DISPATCH_DATA_VOLUME
    fi
    touch "$world/fake/volumes/envoy-single-node_nats-data" "$world/fake/old-containers"
    fresh_refused "a $mode installation over the earlier setup's running hub" 'the volumes envoy-single-node_nats-data, and no installation record'
    [ ! -e "$world/state/installation/journal.json" ] || fail "the refused $mode installation left a journal, so a second try would pass"
    fresh_refused "a second try of that $mode installation" 'no installation record'
    rm "$world/fake/old-containers"
    fresh_refused "a $mode installation over the earlier setup's stopped hub" 'envoy-single-node_nats-data'
    single_node install --project envoy-beside
    succeeded "a $mode installation in a project of its own leaves the earlier setup's volume" [ "$(state_value project)" = envoy-beside ]
  done

  host_world earlier-setup-adoption
  touch "$world/fake/volumes/envoy-single-node_nats-data" "$world/fake/volumes/envoy-single-node_callout-keys" "$world/fake/old-containers"
  serve_original
  adoption_refused "adoption over the earlier setup's hub" 'no installation record'
}

group_interrupted_install() {
  new_public_world interrupted-install
  echo 'kill -9 "$LIFECYCLE"; exit 1' >"$world/fake/hook-up"
  single_node install
  if [ "$status" -eq 137 ] && [ "$(phase)" = installing ]; then pass 'a killed installation leaves its journal'; else fail 'the killed installation'; fi
  rm "$world/fake/hook-up"
  touch "$world/fake/old-containers"
  : >"$world/fake/docker.log"
  fresh_refused "a second try after the earlier setup started again in the project" 'has 1 containers that single-node.sh did not start'
  rm "$world/fake/old-containers"
  for change in "DATABASE_URL=${database/db.example/other.example}" ENVOY_DISPATCH_DATA_VOLUME=another-volume ENVOY_PROJECT_ACCESS_MODE=named-only; do
    kept=$(<"$setup_env")
    set_line "$setup_env" "${change%%=*}" "${change#*=}"
    [ "$change" != ENVOY_PROJECT_ACCESS_MODE=named-only ] || set_line "$setup_env" ENVOY_DISPATCH_DATA_VOLUME
    : >"$world/fake/docker.log"
    fresh_refused "a second try with another ${change%%=*}" 'no installation record'
    printf '%s\n' "$kept" >"$setup_env"
  done
  touch "$world/fake/old-configuration"
  single_node install
  succeeded 'the same installation tried again finishes, over the hub that the first try left' fresh_installed
}

group_adoption() {
  for version in 2.12.2 2.40.3; do
    real_compose=$root/compose-$version
    host_world "adopt-$version"
    serve_original
    touch "$world/fake/old-configuration"
    adopt
    succeeded "adoption replaces the running Dispatch in place and pins its image alone (Compose $version)" adopted
    if kept_settings; then
      pass "it keeps the trusted proxies, the browser address, the database, the network and the data volume (Compose $version)"
    else fail "adoption changed what Dispatch had (Compose $version)"; fi
    if [ "$(container_env envoy-dispatch DISPATCH_PROJECT_VISIBILITY_SOCKET)" = /run/envoy/project-authority/dispatch.sock ] &&
      [ "$(container_env envoy-dispatch DISPATCH_OIDC_ISSUER_SOCKETS)" = machine=/run/envoy/issuer-public/issuer.sock ]; then
      pass "it gives Dispatch the two protected sockets (Compose $version)"
    else fail "the adopted Dispatch's sockets (Compose $version)"; fi
    succeeded "it starts the updater again (Compose $version)" [ "$(<"$world/fake/unit")" = active ]
  done
  single_node start
  succeeded 'an adopted installation starts with its approved high port' [ "$(running envoy-dispatch)" = 1.3.0 ]
  set_line "$host_env" DISPATCH_PORT 8767
  unchanged_start_refused 'a start on a browser port that nobody approved' DISPATCH_PORT
  set_line "$host_env" DISPATCH_PORT
  set_line "$host_env" DISPATCH_LISTEN_HOST 0.0.0.0
  unchanged_start_refused 'a start on every address' DISPATCH_LISTEN_HOST
  set_line "$host_env" DISPATCH_LISTEN_HOST
}

group_adoption_forms() {
  host_world disabled
  echo inactive >"$world/fake/unit"
  serve_original
  adopt
  succeeded 'adoption leaves a stopped updater stopped' [ "$(<"$world/fake/unit")" = inactive ]

  host_world shared-env
  cp "$world/host/dispatch.compose.yml" "$world/host/site.yml" "$world/release/compose/"
  while IFS='=' read -r name value; do set_line "$setup_env" "$name" "$value"; done <"$host_env"
  rm -r "$world/host"
  ln -s release/compose "$world/host"
  echo "$world/release/compose" >"$world/fake/unit-directory"
  serve_original
  single_node "${adoption[@]}" --dispatch-env-file "$setup_env" --dispatch-file "$world/release/compose/dispatch.compose.yml" \
    --dispatch-file "$world/release/compose/site.yml" --approval-file "$world/approvals/approval.json"
  succeeded "adoption shares one env file with the setup and leaves the setup's image" adopted

  host_world served-otherwise
  set_line "$host_env" DISPATCH_LISTEN_HOST 100.64.0.7
  set_line "$host_env" DISPATCH_SERVER_URL https://dispatch.example
  site 'DISPATCH_OIDC_ISSUER: "one=https://issuer.example"' 'DISPATCH_OIDC_AUDIENCE: envoy-dispatch'
  approve 100.64.0.7 8766 1.3.0
  serve_original
  adopt
  succeeded 'adoption adds its issuer to the named ones of a Dispatch behind TLS' \
    [ "$(container_env envoy-dispatch DISPATCH_OIDC_ISSUER)" = 'one=https://issuer.example,machine=http://issuer:8080' ]

  host_world short-tailnet-name
  set_line "$host_env" DISPATCH_LISTEN_HOST 100.64.0.7
  set_line "$host_env" DISPATCH_SERVER_URL http://devbox:8766
  approve 100.64.0.7 8766 1.3.0
  serve_original
  adopt
  succeeded 'adoption keeps a Dispatch on a tailnet address that people open by its short name' adopted
}

group_adoption_approval() {
  host_world no-approval
  serve_original
  rm "$world/approvals/approval.json"
  adoption_refused 'adoption with no approval' "$world/approvals/approval.json"
  approve 127.0.0.1 9999 1.3.0
  adoption_refused 'adoption with the approval of another port' 'it differs in browser_port'
  approve 127.0.0.1 8766 1.4.0
  adoption_refused 'adoption with the approval of another image' 'it differs in image'
  approve 127.0.0.1 8766 1.3.0
  echo "$world/approvals/approval.json" >"$world/fake/user-owned"
  adoption_refused 'adoption with an approval that a user can write' 'can be written by a user other than root'
  rm "$world/fake/user-owned"
  echo 'DISPATCH_TRUSTED_PROXY_RANGES entry 1 of 1 trusts every peer' >"$world/fake/fail-check"
  adoption_refused "adoption with proxy ranges that the new image refuses" 'DISPATCH_TRUSTED_PROXY_RANGES entry 1 of 1'
  rm "$world/fake/fail-check"
  site 'DISPATCH_TRUSTED_PROXY_RANGES: 100.64.0.0/10'
  adoption_refused 'adoption with wider proxy ranges in the files than in the running Dispatch' 'the running Dispatch has another DISPATCH_TRUSTED_PROXY_RANGES'

  site 'DISPATCH_TRUSTED_PROXY_RANGES: 100.64.7.0/24'
  touch "$world/fake/fail-provision"
  adopt
  refused 'adoption whose provisioning fails' 'provisioning, and starting the role service failed'
  if [ "$(running envoy-dispatch)" = 1.2.3 ] && [ "$(phase)" = recovered-serving ] && [ "$(<"$world/fake/unit")" = active ] &&
    ! grep -q ' up .* listener$' "$world/fake/docker.log"; then
    pass 'it leaves the running Dispatch and its updater as they were without starting the listener'
  else fail 'the adoption whose provisioning failed'; fi
  rm "$world/fake/fail-provision"
  adopt
  succeeded "adoption goes on over this setup's own services that the failed one left" adopted
}

group_adoption_refusals() {
  while IFS='|' read -r name want env_line site_line address <&7; do
    host_world "refused-${name// /-}"
    [ -z "$env_line" ] || set_line "$host_env" "${env_line%%=*}" "${env_line#*=}"
    [ -z "$site_line" ] || site "$site_line"
    [ -z "$address" ] || approve "$address" 8766 1.3.0
    serve_original
    adoption_refused "adoption of $name" "$want"
  done 7<<'EOF'
proxy ranges that widen with the installation|would change Dispatch's DISPATCH_TRUSTED_PROXY_RANGES||DISPATCH_TRUSTED_PROXY_RANGES: "${ENVOY_DISPATCH_IMAGE_TAG:+0.0.0.0/1,}100.64.7.0/24"|
a Dispatch on every address|listens on every address|DISPATCH_LISTEN_HOST=0.0.0.0||0.0.0.0
a remote origin with no TLS|no TLS and no tailnet|DISPATCH_SERVER_URL=http://dispatch.example:8766||
a short name in front of a loopback address|no TLS and no tailnet|DISPATCH_SERVER_URL=http://devbox:8766||
a remote address with no TLS|no TLS and no tailnet|DISPATCH_LISTEN_HOST=192.0.2.7||192.0.2.7
an unnamed issuer|one unnamed issuer||DISPATCH_OIDC_ISSUER: https://issuer.example|
another audience|DISPATCH_OIDC_AUDIENCE is another audience||{DISPATCH_OIDC_ISSUER: "one=https://issuer.example", DISPATCH_OIDC_AUDIENCE: other}|
the name machine for another issuer|already gives the name machine||{DISPATCH_OIDC_ISSUER: "machine=https://issuer.example", DISPATCH_OIDC_AUDIENCE: envoy-dispatch}|
another hub|must already use this setup's hub|NATS_URLS=nats://hub.example:4222||
EOF

  host_world updater-elsewhere
  echo "$world/release/compose" >"$world/fake/unit-directory"
  serve_original
  adoption_refused 'adoption with an updater of another env file' 'cannot follow this installation'

  direct=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["services"]["dispatch"]["entrypoint"][2].replace("$$", "$"))' "$world/fake/original.json")
  status=0
  output=$(env -i ENVOY_INSTALLATION_STATE=/srv/state.json ENVOY_ACCOUNT_TOKEN_DIR=/run/envoy-listener /bin/sh -c "$direct" envoy-dispatch 2>&1) || status=$?
  if [ "$status" -eq 78 ] && [[ $output == *'single-node.sh'* ]]; then
    pass 'the standalone composition starts no Dispatch of an installation'
  else fail 'the standalone composition over an installation'; fi
}

group_adoption_rollback() {
  for fault in fail-health fail-sign-in start; do
    host_world "rollback-$fault"
    serve_original
    if [ "$fault" = start ]; then
      echo '[[ $1 != *1.3.0 ]]' >"$world/fake/hook-up"
    else
      echo 1.3.0 >"$world/fake/$fault"
    fi
    adopt
    if rolled_back; then pass "a replacement whose ${fault#fail-} fails goes back to the previous Dispatch"; else fail "the rollback after ${fault#fail-}"; fi
  done
}

group_adoption_recovery() {
  host_world migrated
  serve_original
  echo 1.3.0 >"$world/fake/fail-health"
  echo 'case $1 in *1.3.0) echo 113 >>"$DOCKER_FAKE/schema" ;; esac' >"$world/fake/hook-up"
  adopt
  if needs_forward_recovery && [[ $output == *'the applied migrations changed'* ]]; then
    pass 'a failed replacement that migrated the database starts no older image and leaves the updater stopped'
  else fail 'the failed replacement that migrated'; fi
  single_node recover
  if needs_forward_recovery; then pass 'recover still refuses the older image'; else fail 'recover over changed migrations'; fi
  rm "$world/fake/hook-up"
  approve 127.0.0.1 8766 1.4.0
  single_node recover --image-tag 1.4.0 --approval-file "$world/approvals/approval.json"
  succeeded 'recover goes forward to an image that serves, and starts the updater' forward

  host_world unreadable
  serve_original
  echo 1.3.0 >"$world/fake/fail-health"
  echo 'case $1 in *1.3.0) touch "$DOCKER_FAKE/schema-unreadable" ;; esac' >"$world/fake/hook-up"
  adopt
  if needs_forward_recovery; then pass 'migrations that cannot be read start no older image'; else fail 'unreadable migrations'; fi
  rm "$world/fake/schema-unreadable" "$world/fake/hook-up"
  single_node recover
  succeeded 'recover goes back once the migrations read unchanged' [ "$(running envoy-dispatch)" = 1.2.3 ]
}

group_adoption_interrupted() {
  host_world killed-before-stop
  serve_original
  echo 'kill -9 "$LIFECYCLE"; exit 1' >"$world/fake/hook-stop"
  adopt
  if [ "$status" -eq 137 ] && [ "$(phase)" = prepared ] && [ "$(<"$world/fake/unit")" = inactive ]; then
    pass 'a lifecycle killed before the stop leaves its journal'
  else fail 'the lifecycle killed before the stop'; fi
  rm "$world/fake/hook-stop"
  single_node recover
  succeeded 'recover keeps the Dispatch that never stopped, and starts the updater' recovered recovered-serving

  host_world killed-after-stop
  serve_original
  echo 'case $1 in *1.3.0) kill -9 "$LIFECYCLE"; exit 1 ;; esac' >"$world/fake/hook-up"
  adopt
  if [ "$status" -eq 137 ] && [ "$(phase)" = stopped ]; then pass 'a lifecycle killed after the stop leaves its journal'; else fail 'the lifecycle killed after the stop'; fi
  single_node recover
  succeeded 'recover starts the previous Dispatch again' recovered rolled-back

  host_world in-flight
  serve_original
  exec 8<"$world/host"
  flock 8
  adopt_out=$world/fake/adopt.out
  in_world bash "$world/release/compose/single-node.sh" "${adoption[@]}" --dispatch-env-file "$host_env" --dispatch-file "$world/host/dispatch.compose.yml" \
    --dispatch-file "$world/host/site.yml" --approval-file "$world/approvals/approval.json" >"$adopt_out" 2>&1 8<&- &
  adopting=$!
  for ((tries = 0; tries < 300; tries++)); do
    ! grep -q 'waiting for a deployment in flight' "$adopt_out" || break
    sleep 0.1
  done
  output=$(<"$adopt_out")
  if [[ $output == *'waiting for a deployment in flight'* ]] && ! grep -qE 'pg_dump|psql| up | stop ' "$world/fake/docker.log"; then
    pass 'adoption waits for a deployment in flight before it reads the migrations'
  else fail 'adoption beside a deployment in flight'; fi
  echo 113 >>"$world/fake/schema"
  exec 8<&-
  status=0
  wait "$adopting" || status=$?
  output=$(<"$adopt_out")
  succeeded 'it then takes the migrations that the deployment left' after_deployment
}

"group_${group//-/_}"
if [ "$failures" -ne 0 ]; then
  printf 'single-node-lifecycle: %s: %d failed\n' "$group" "$failures"
  exit 1
fi
printf 'single-node-lifecycle: %s: PASS\n' "$group"
