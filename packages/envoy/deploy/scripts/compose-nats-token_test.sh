#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
umask 022
root=$(mktemp -d)
open_dir=$(mktemp -d /tmp/compose-nats-token.XXXXXX)
trap 'chmod -R u+rwx "$root"; rm -rf "$root" "$open_dir"' EXIT
fail() {
  printf 'compose-nats-token: %s\n' "$1" >&2
  exit 1
}
[[ "$(id -u)" != 0 ]] || fail 'UNKNOWN: this test runs as root, which ignores the modes every row turns on'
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
  local docker=$1 line=$2 from=${3:-$root/deploy/compose} file=${4:-dispatch.compose.yml}
  write_env "$line"
  (cd "$from" && env -u DISPATCH_NATS_TOKEN_DIR -u ENVOY_ACCOUNT_TOKEN_DIR -u ENVOY_ACCOUNT_TOKEN_FILE -u ENVOY_ACCOUNT_GOOGLE_AUDIENCE ENVOY_IMAGE_TAG=local "$docker" compose -f "$file" config --format json) ||
    fail "UNKNOWN: $docker's Compose did not resolve the compose file with $line in compose/.env"
}
up_with() {
  write_env "$1"
  : >"$log"
  env -u DISPATCH_NATS_TOKEN_DIR -u ENVOY_ACCOUNT_TOKEN_DIR -u ENVOY_ACCOUNT_TOKEN_FILE -u ENVOY_ACCOUNT_GOOGLE_AUDIENCE PATH="$root/bin:$PATH" NATS_TOKEN_TEST_LOG="$log" NATS_TOKEN_TEST_REAL_DOCKER="${test_real_docker:-$root/docker-2.40}" \
    bash "$root/deploy/scripts/up-dispatch.sh" 2>&1
}

token_dir() {
  local dir="$root/token-dirs/$1"
  mkdir -p "$dir"
  chmod 0755 "$dir"
  case $1 in
    good) printf 'a.b.c\n' >"$dir/token" ;;
    kubelet-links)
      mkdir -p "$dir/..2026_12_24_02_50_00.1" && chmod 0755 "$dir/..2026_12_24_02_50_00.1"
      printf 'a.b.c\n' >"$dir/..2026_12_24_02_50_00.1/token" && chmod 0644 "$dir/..2026_12_24_02_50_00.1/token"
      ln -sfn ..2026_12_24_02_50_00.1 "$dir/..data" && ln -sfn ..data/token "$dir/token"
      ;;
    absolute-link-inside) printf 'a.b.c\n' >"$dir/token.7" && chmod 0644 "$dir/token.7" && ln -sfn "$dir/token.7" "$dir/token" ;;
    absolute-data-link)
      mkdir -p "$dir/..2026" && chmod 0755 "$dir/..2026" && printf 'a.b.c\n' >"$dir/..2026/token" && chmod 0644 "$dir/..2026/token"
      ln -sfn "$dir/..2026" "$dir/..data" && ln -sfn ..data/token "$dir/token"
      ;;
    relative-link-out) ln -sfn ../../outside-token "$dir/token" ;;
    dotdot-inside) mkdir -p "$dir/s" && chmod 0755 "$dir/s" && printf 'a.b.c\n' >"$dir/token.1" && chmod 0644 "$dir/token.1" && ln -sfn s/../token.1 "$dir/token" ;;
    self-loop) ln -sfn token "$dir/token" ;;
    stray-dotdot-link) printf 'a.b.c\n' >"$dir/token" && ln -sfn ../elsewhere "$dir/other" ;;
    missing-link-step) ln -sfn nosuch/token "$dir/token" ;;
    file-link-step) printf 'a.b.c\n' >"$dir/token.1" && chmod 0644 "$dir/token.1" && ln -sfn token.1/token "$dir/token" ;;
    closed-link-step) mkdir -p "$dir/s" && chmod 0700 "$dir/s" && printf 'a.b.c\n' >"$dir/s/token" && chmod 0644 "$dir/s/token" && ln -sfn s/token "$dir/token" ;;
    closed-kubelet)
      mkdir -p "$dir/..2026_12_24_05_40_00.1" && printf 'a.b.c\n' >"$dir/..2026_12_24_05_40_00.1/token"
      chmod 0644 "$dir/..2026_12_24_05_40_00.1/token" && chmod 0700 "$dir/..2026_12_24_05_40_00.1"
      ln -sfn ..2026_12_24_05_40_00.1 "$dir/..data" && ln -sfn ..data/token "$dir/token"
      ;;
    missing-step) printf 'a.b.c\n' >"$dir/token.1" && chmod 0644 "$dir/token.1" && ln -sfn nosuch/../token.1 "$dir/token" ;;
    file-step) printf 'a.b.c\n' >"$dir/token.1" && chmod 0644 "$dir/token.1" && ln -sfn token.1/../token.1 "$dir/token" ;;
    closed-step) mkdir -p "$dir/s" && chmod 0700 "$dir/s" && printf 'a.b.c\n' >"$dir/token.1" && chmod 0644 "$dir/token.1" && ln -sfn s/../token.1 "$dir/token" ;;
    dot-leaves) printf 'a.b.c\n' >"$dir/token.1" && chmod 0644 "$dir/token.1" && ln -sfn ./../token.1 "$dir/token" ;;
    leaves-and-returns) printf 'a.b.c\n' >"$dir/token.1" && chmod 0644 "$dir/token.1" && ln -sfn "../${dir##*/}/token.1" "$dir/token" ;;
    absolute-later)
      mkdir -p "$dir/..data" && chmod 0755 "$dir/..data" && printf 'a.b.c\n' >"$dir/..data/t" && chmod 0644 "$dir/..data/t"
      ln -sfn "$dir/..data/t" "$dir/..data/token" && ln -sfn ..data/token "$dir/token"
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
    closed-absolute)
      printf 'a.b.c\n' >"$dir/t1" && chmod 0644 "$dir/t1" && mkdir -p "$dir/s"
      ln -sfn "$dir/t1" "$dir/s/t" && ln -sfn s/t "$dir/token" && chmod 0311 "$dir/s"
      ;;
    closed-stray) printf 'a.b.c\n' >"$dir/token" && mkdir -p "$dir/s" && ln -sfn /etc/hostname "$dir/s/old" && chmod 0311 "$dir/s" ;;
    closed-top-stray) printf 'a.b.c\n' >"$dir/token" && chmod 0644 "$dir/token" && ln -sfn /etc/hostname "$dir/stray" && chmod 0311 "$dir" ;;
    unsearchable-absolute) printf 'a.b.c\n' >"$dir/token" && mkdir -p "$dir/s" && ln -sfn /etc/hostname "$dir/s/old" && chmod 0644 "$dir/s" ;;
    unsearchable-dotdot) printf 'a.b.c\n' >"$dir/token" && mkdir -p "$dir/s" && ln -sfn ../token "$dir/s/up" && chmod 0644 "$dir/s" ;;
    closed-dotdot-path)
      printf 'a.b.c\n' >"$dir/t1" && chmod 0644 "$dir/t1" && mkdir -p "$dir/s"
      ln -sfn "../../${dir##*/}/t1" "$dir/s/t" && ln -sfn s/t "$dir/token" && chmod 0311 "$dir/s"
      ;;
    closed-off-walk)
      mkdir -p "$dir/s" "$dir/u" && printf 'a.b.c\n' >"$dir/u/t1" && chmod 0644 "$dir/u/t1"
      ln -sfn ../u/t1 "$dir/s/t" && ln -sfn s/t "$dir/token" && chmod 0310 "$dir/s"
      ;;
    owner-cannot-list) printf 'a.b.c\n' >"$dir/token" && mkdir -p "$dir/s" && ln -sfn /etc/hostname "$dir/s/old" && chmod 0355 "$dir/s" ;;
    owner-cannot-search) printf 'a.b.c\n' >"$dir/token" && mkdir -p "$dir/s" && ln -sfn /etc/hostname "$dir/s/old" && chmod 0455 "$dir/s" ;;
    unlistable-top) printf 'a.b.c\n' >"$dir/token" && chmod 0711 "$dir" ;;
    unlisted-on-path) mkdir -p "$dir/s" && printf 'a.b.c\n' >"$dir/s/t" && chmod 0644 "$dir/s/t" && ln -sfn s/t "$dir/token" && chmod 0711 "$dir/s" ;;
    unlisted-off-path) printf 'a.b.c\n' >"$dir/token" && mkdir -p "$dir/s" && chmod 0711 "$dir/s" ;;
    owner-unreadable-token) printf 'a.b.c\n' >"$dir/token" && chmod 0044 "$dir/token" ;;
    temporary-beside) printf 'a.b.c\n' >"$dir/token" && printf 'x.y.z\n' >"$dir/.token.tmp" && chmod 0600 "$dir/.token.tmp" ;;
    dot-slash) printf 'a.b.c\n' >"$dir/t1" && chmod 0644 "$dir/t1" && ln -sfn ./t1 "$dir/token" ;;
    nested-links)
      mkdir -p "$dir/s/u" && printf 'a.b.c\n' >"$dir/s/u/t1" && chmod 0644 "$dir/s/u/t1"
      ln -sfn u/t1 "$dir/s/t" && ln -sfn s/t "$dir/token"
      ;;
    dots-name) mkdir -p "$dir/..." && printf 'a.b.c\n' >"$dir/.../t1" && chmod 0644 "$dir/.../t1" && ln -sfn .../t1 "$dir/token" ;;
    owner-cannot-reach-token) mkdir -p "$dir/s" && ln -sfn s/t "$dir/token" && chmod 0455 "$dir/s" ;;
    vanish-scandir) printf 'a.b.c\n' >"$dir/token" && mkdir -p "$dir/gone" ;;
    vanish-lstat) printf 'a.b.c\n' >"$dir/token" && printf 'x\n' >"$dir/gone" ;;
    vanish-readlink) printf 'a.b.c\n' >"$dir/token" && ln -sfn token "$dir/gone" ;;
    no-break-space-token) printf '\xc2\xa0\n' >"$dir/token" ;;
    ideographic-space-token) printf '\xe3\x80\x80\n' >"$dir/token" ;;
    file-separator-token) printf '\x1c\n' >"$dir/token" ;;
    "price\$5" | "y\$\$z") printf 'a.b.c\n' >"$dir/token" ;;
  esac
  [[ ! -f "$dir/token" || -L "$dir/token" || "$1" == *unreadable-token ]] || chmod 0644 "$dir/token"
  printf '%s' "$dir"
}

cat >"$root/envoy-dispatch-stub" <<'EOF'
#!/bin/sh
env
EOF
chmod +x "$root/envoy-dispatch-stub"
process_sees() {
  local docker=$1 directory=$2 line=$3 variable=${4:-NATS_SERVICE_TOKEN_FILE}
  render "$docker" "$line" >"$root/config.json"
  STUB="$root/envoy-dispatch-stub" DIRECTORY="$directory" TARGET="${target:-}" VARIABLE="$variable" python3 -c '
import json, os, subprocess, sys
service = json.load(sys.stdin)["services"]["dispatch"]
entrypoint = [part.replace("$$", "$").replace("/usr/local/bin/envoy-dispatch", os.environ["STUB"]) for part in service["entrypoint"]]
environment = {name: value.replace("$$", "$") for name, value in service["environment"].items() if value is not None}
printed = subprocess.run(entrypoint, env=environment, capture_output=True, text=True, check=True).stdout.splitlines()
variable = os.environ["VARIABLE"]
seen = [line.split("=", 1)[1] for line in printed if line.startswith(variable + "=")]
directory = os.environ["DIRECTORY"]
binds = [v for v in service["volumes"] if v.get("type") == "bind" and v.get("source") == directory]
if not directory:
    sources = [v.get("source") for v in service["volumes"] if v.get("target") == os.environ["TARGET"]]
    print(variable + "=" + seen[0] if seen else "no " + variable, "and", os.environ["TARGET"], "bound from", sources)
elif len(binds) != 1:
    print("binds the directory", len(binds), "times, and the process sees", seen)
elif not binds[0].get("read_only"):
    print("binds the directory writable")
elif seen != [binds[0]["target"] + "/token"]:
    print("binds the directory at", binds[0]["target"], "and the process sees", seen)
elif any(v["target"].startswith(binds[0]["target"] + "/") for v in service["volumes"]):
    print("shadows the token directory with a child mount")
else:
    print("token in the read-only directory", binds[0]["target"])
' <"$root/config.json" || fail "UNKNOWN: could not run the entrypoint of $docker's resolution of the compose file with $line in compose/.env"
}

entrypoint_refuses() {
  STUB="$root/envoy-dispatch-stub" EXPECTED_REASON="$1" python3 -c '
import json, os, subprocess, sys
service = json.load(sys.stdin)["services"]["dispatch"]
entrypoint = [part.replace("$$", "$").replace("/usr/local/bin/envoy-dispatch", os.environ["STUB"]) for part in service["entrypoint"]]
environment = {name: value.replace("$$", "$") for name, value in service["environment"].items() if value is not None}
result = subprocess.run(entrypoint, env=environment, capture_output=True, text=True)
assert result.returncode == 78, (result.returncode, result.stdout, result.stderr)
assert not result.stdout and result.stderr
assert "CANARY" not in result.stderr
assert os.environ["EXPECTED_REASON"] in result.stderr
assert "ENVOY_ACCOUNT_TOKEN_DIR" in result.stderr and "ENVOY_ACCOUNT_TOKEN_FILE" in result.stderr
' <"$root/config.json" || fail "the actual entrypoint did not refuse before executing Dispatch"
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
copy_reads() {
  local parent path mode content status=1
  local -a paths
  parent=$(mktemp -d)
  if cp -a "$1" "$parent/d" 2>/dev/null; then
    mapfile -d '' paths < <(find "$parent/d" -depth ! -type l -print0)
    for path in "${paths[@]}"; do
      mode=$(stat -c %a "$path")
      chmod "$(printf %o $(((8#$mode & 7) * 73)))" "$path"
    done
    content=$(cat "$parent/d/token" 2>/dev/null) && [[ "$content" =~ [^[:space:]] ]] && status=0
  fi
  chmod -R u+rwx "$parent"
  rm -rf "$parent"
  return "$status"
}
token_canary='pasted.token.TOKEN-DIR-CANARY'
: >"$root/a-file"
mkdir -p "$root/sealed/inner"
chmod 0000 "$root/sealed"
listing='holds a directory that not every user can list and enter'
refusal_cases="$token_canary|rule|is not an existing directory
$root/a-file|rule|is not an existing directory
$root/no-such-directory|rule|is not an existing directory
$root/a-file/inner|rule|is not an existing directory
$root/sealed/inner|rule|cannot be reached by the user who runs this script
$(token_dir no-token)|noread|holds no token, or a token link that leads to nothing
$(token_dir empty-token)|noread|holds an empty token
$(token_dir blank-token)|noread|holds an empty token
$(token_dir token-a-directory)|noread|holds a token that is not a regular file
$(token_dir token-outside)|rule|holds a link with an absolute target
$(token_dir absolute-link-inside)|rule|holds a link with an absolute target
$(token_dir absolute-data-link)|rule|holds a link with an absolute target
$(token_dir relative-link-out)|rule|holds a link whose target has a .. component
$(token_dir self-loop)|noread|holds a token link that loops
$(token_dir dotdot-inside)|rule|holds a link whose target has a .. component
$(token_dir stray-dotdot-link)|rule|holds a link whose target has a .. component
$(token_dir missing-link-step)|noread|holds no token, or a token link that leads to nothing
$(token_dir file-link-step)|noread|holds a token link that runs through a file
$(token_dir closed-link-step)|noread|$listing
$(token_dir closed-kubelet)|noread|$listing
$(token_dir missing-step)|rule|holds a link whose target has a .. component
$(token_dir file-step)|rule|holds a link whose target has a .. component
$(token_dir closed-step)|rule|$listing
$(token_dir dot-leaves)|rule|holds a link whose target has a .. component
$(token_dir leaves-and-returns)|rule|holds a link whose target has a .. component
$(token_dir absolute-later)|rule|holds a link with an absolute target
$(token_dir closed-directory)|noread|is not open to every user
$(token_dir closed-link-directory)|noread|$listing
$(token_dir unreadable-token)|noread|holds a token that not every user can read
$(token_dir closed-absolute)|rule|$listing
$(token_dir closed-stray)|rule|$listing
$(token_dir closed-top-stray)|rule|is not open to every user
$(token_dir unsearchable-absolute)|rule|$listing
$(token_dir unsearchable-dotdot)|rule|$listing
$(token_dir closed-dotdot-path)|rule|$listing
$(token_dir closed-off-walk)|noread|$listing
$(token_dir owner-cannot-reach-token)|rule|holds a token the user who runs this script cannot reach
$(token_dir owner-cannot-list)|rule|cannot be listed in full by the user who runs this script
$(token_dir owner-cannot-search)|rule|holds an entry the user who runs this script cannot stat or read
$(token_dir unlistable-top)|rule|is not open to every user
$(token_dir unlisted-on-path)|rule|$listing
$(token_dir unlisted-off-path)|rule|$listing
$(token_dir owner-unreadable-token)|rule|could not be checked
$open_dir|rule|has no directory above it closed to other users
$good|accept|
$(token_dir kubelet-links)|accept|
$(token_dir temporary-beside)|accept|
$(token_dir dot-slash)|accept|
$(token_dir nested-links)|accept|
$(token_dir dots-name)|accept|
$(token_dir file-separator-token)|accept|
$(token_dir no-break-space-token)|rule|holds an empty token
$(token_dir ideographic-space-token)|rule|holds an empty token
|accept|"
token_dir "y\$\$z" >/dev/null
judged=0
for docker in "$root/docker-2.40" "$root/docker-2.12"; do
  target=
  got=$(process_sees "$docker" "$good" "DISPATCH_NATS_TOKEN_DIR=$good")
  [[ "$got" == "token in the read-only directory /"* ]] ||
    fail "Compose ($docker) with compose/.env holding DISPATCH_NATS_TOKEN_DIR=$good: Dispatch's process reads '$got', want the token in the read-only directory"
  target=${got#token in the read-only directory }
  for line in 'DISPATCH_NATS_TOKEN_DIR=' '# no DISPATCH_NATS_TOKEN_DIR'; do
    got=$(process_sees "$docker" '' "$line")
    [[ "$got" == "no NATS_SERVICE_TOKEN_FILE and $target bound from ['/dev/null']" ]] ||
      fail "Compose ($docker) with compose/.env holding $line: Dispatch's process reads '$got', want no NATS_SERVICE_TOKEN_FILE and $target bound from /dev/null, which every Linux host has"
  done
  judged=$((judged + 3))
  while IFS='|' read -r value kind why; do
    render "$docker" "DISPATCH_NATS_TOKEN_DIR=$value" >"$root/config.json"
    # shellcheck disable=SC2016 # the inner bash expands $1 and $2
    refusal=$(timeout 45 bash -c '. "$1" && nats_token_dir_refusal <"$2"' _ "$here/compose-refusal.sh" "$root/config.json" 2>"$root/stderr") ||
      fail "Compose ($docker): the check of DISPATCH_NATS_TOKEN_DIR=$value did not answer within 45 s (exit $?): its own time bound did not end it"
    if [[ -n "$value" && ("$refusal" == *"$value"* || "$(<"$root/stderr")" == *"$value"*) ]] ||
      [[ "$refusal$(<"$root/stderr")" == *CANARY* || "$refusal$(<"$root/stderr")" == *outside.token* ]]; then
      fail "Compose ($docker): the check of a DISPATCH_NATS_TOKEN_DIR that ${why:-is taken} prints the value or a token: '$refusal', stderr '$(<"$root/stderr")'"
    fi
    if [[ "$kind" == accept ]]; then
      [[ -z "$refusal" ]] || fail "Compose ($docker): DISPATCH_NATS_TOKEN_DIR=$value is refused: $refusal"
      [[ -z "$value" ]] || { [[ -s "$value/token" ]] && cat "$value/token" >/dev/null && { [[ "$docker" != "$root/docker-2.40" ]] || copy_reads "$value"; }; } ||
        fail "Compose ($docker): DISPATCH_NATS_TOKEN_DIR=$value is taken, but the kernel reads no token through it, or other users read none through a copy of it at another path"
    elif [[ "$refusal" != *DISPATCH_NATS_TOKEN_DIR*"$why"* ]]; then
      fail "Compose ($docker): a DISPATCH_NATS_TOKEN_DIR that $why is answered '$refusal'"
    elif [[ "$kind" == noread && "$docker" == "$root/docker-2.40" ]] && copy_reads "$value"; then
      fail "Compose ($docker): a DISPATCH_NATS_TOKEN_DIR refused because it $why reads its token as other users would through a copy at another path"
    fi
    judged=$((judged + 1))
  done <<<"$refusal_cases"
  render "$docker" "DISPATCH_NATS_TOKEN_DIR=$good" | jq '.services.dispatch.volumes |= map(select(.target != "/run/dispatch-nats"))' >"$root/config.json"
  refusal=$(nats_token_dir_refusal <"$root/config.json")
  [[ "$refusal" == *DISPATCH_NATS_TOKEN_DIR*"bound nowhere"*"/run/dispatch-nats"* ]] ||
    fail "Compose ($docker): a compose file that sets NATS_SERVICE_TOKEN_FILE with no bind at /run/dispatch-nats is answered '$refusal'"
  judged=$((judged + 1))
  for row in "$(token_dir "price\$5")|" "$root/token-dirs/y\$z|is not an existing directory"; do
    IFS='|' read -r value why <<<"$row"
    render "$docker" "DISPATCH_NATS_TOKEN_DIR='$value'" >"$root/config.json"
    refusal=$(nats_token_dir_refusal <"$root/config.json")
    if [[ -z "$why" && -n "$refusal" ]] || [[ -n "$why" && "$refusal" != *DISPATCH_NATS_TOKEN_DIR*"$why"* ]]; then
      fail "Compose ($docker): DISPATCH_NATS_TOKEN_DIR='$value', whose \$ Compose's config writes as \$\$, is answered '$refusal', want ${why:-no refusal}"
    fi
    judged=$((judged + 1))
  done
  for row in "../../token-dirs/good|$root/token-dirs/good|" "token-dirs/good|$root/deploy/compose/token-dirs/good|is not an existing directory"; do
    IFS='|' read -r value source why <<<"$row"
    json=$(render "$docker" "DISPATCH_NATS_TOKEN_DIR=$value" "$root" deploy/compose/dispatch.compose.yml)
    got=$(jq -r '.services.dispatch.volumes[] | select(.target == "/run/dispatch-nats") | .source' <<<"$json")
    [[ "$got" == "$source" ]] ||
      fail "Compose ($docker), run from $root: the relative DISPATCH_NATS_TOKEN_DIR=$value is bound from '$got', want '$source', resolved from the compose file's directory"
    refusal=$(nats_token_dir_refusal <<<"$json")
    if [[ -z "$why" && -n "$refusal" ]] || [[ -n "$why" && "$refusal" != *DISPATCH_NATS_TOKEN_DIR*"$why"* ]]; then
      fail "Compose ($docker), run from $root: the relative DISPATCH_NATS_TOKEN_DIR=$value is answered '$refusal', want ${why:-no refusal}"
    fi
    judged=$((judged + 1))
  done
done
[[ "$judged" == 124 ]] || fail "UNKNOWN: judged $judged cases, want 124"
render "$root/docker-2.40" "DISPATCH_NATS_TOKEN_DIR=$good" >"$root/config.json"
mkdir -p "$root/expired"
for status in 124 137; do
  printf '#!/bin/sh\nexit %s\n' "$status" >"$root/expired/timeout"
  chmod +x "$root/expired/timeout"
  refusal=$(PATH="$root/expired:$PATH" nats_token_dir_refusal <"$root/config.json")
  [[ "$refusal" == *DISPATCH_NATS_TOKEN_DIR*"could not be checked"* ]] ||
    fail "a check that its time bound ends with exit $status is answered '$refusal', want the fixed reason that it could not be checked"
done
refusal=$(nats_token_dir_refusal <<<'not json' 2>"$root/stderr")
[[ "$refusal" == *"could not read"*"volumes"*"docker compose config"*"python3 exited 1"* && ! -s "$root/stderr" ]] ||
  fail "a docker compose config answer that is not JSON is answered '$refusal' with stderr '$(<"$root/stderr")', want the refusal that names the read and no traceback"
mkdir -p "$root/vanish"
cat >"$root/vanish/sitecustomize.py" <<'EOF'
import os, stat
call = os.environ.get("NATS_TOKEN_TEST_VANISH_CALL", "")
name = os.environ.get("NATS_TOKEN_TEST_VANISH_NAME", "")
marker = os.environ.get("NATS_TOKEN_TEST_VANISH_MARKER", "")
if call in ("lstat", "readlink", "scandir") and name and marker:
    real = getattr(os, call)
    real_lstat = os.lstat
    def vanishing(path, *args, **kwargs):
        if os.path.basename(os.fspath(path)) == name and not os.path.exists(marker):
            (os.rmdir if stat.S_ISDIR(real_lstat(path).st_mode) else os.unlink)(path)
            open(marker, "w").close()
        return real(path, *args, **kwargs)
    setattr(os, call, vanishing)
EOF
for call in scandir lstat readlink; do
  dir=$(token_dir "vanish-$call")
  render "$root/docker-2.40" "DISPATCH_NATS_TOKEN_DIR=$dir" >"$root/config.json"
  refusal=$(PYTHONPATH="$root/vanish" NATS_TOKEN_TEST_VANISH_CALL=$call NATS_TOKEN_TEST_VANISH_NAME=gone \
    NATS_TOKEN_TEST_VANISH_MARKER="$root/vanished-$call" nats_token_dir_refusal <"$root/config.json")
  [[ -e "$root/vanished-$call" ]] || fail "UNKNOWN: the check's Python did not load the hook that removes an entry at its $call"
  [[ -z "$refusal" && -s "$dir/token" ]] ||
    fail "an entry that a writer removes as the check reaches its $call is answered '$refusal', where the check skips what is gone and takes the token"
done

if output=$(up_with "DISPATCH_NATS_TOKEN_DIR=$token_canary"); then
  fail 'up-dispatch.sh started Dispatch with a pasted token in DISPATCH_NATS_TOKEN_DIR'
fi
[[ "$output" == *DISPATCH_NATS_TOKEN_DIR*"is not an existing directory"* && "$output" != *CANARY* && ! -s "$log" ]] ||
  fail "up-dispatch.sh did not refuse a pasted token in DISPATCH_NATS_TOKEN_DIR by its name alone, before starting anything: $output"
for line in "DISPATCH_NATS_TOKEN_DIR=$good" 'DISPATCH_NATS_TOKEN_DIR=../../token-dirs/good' 'DISPATCH_NATS_TOKEN_DIR=' '# no DISPATCH_NATS_TOKEN_DIR'; do
  output=$(up_with "$line") || fail "up-dispatch.sh refused to start Dispatch with $line in compose/.env: $output"
  [[ -s "$log" ]] || fail "up-dispatch.sh did not start Dispatch with $line in compose/.env"
done

account=$(token_dir account)
printf 'listener.token.CANARY\n' >"$account/token"
chmod 0644 "$account/token"
ln -s "$good" "$root/nats-alias"
account_bad_cases="$token_canary|is not an existing directory
$root/no-such-directory|is not an existing directory
$(token_dir empty-token)|holds an empty token
$(token_dir blank-token)|holds an empty token
$(token_dir unreadable-token)|holds a token that not every user can read
$(token_dir closed-directory)|is not open to every user
$(token_dir absolute-link-inside)|holds a link with an absolute target
$(token_dir dotdot-inside)|holds a link whose target has a .. component
$open_dir|has no directory above it closed to other users"
for docker in "$root/docker-2.40" "$root/docker-2.12"; do
  target=/run/envoy-listener
  got=$(process_sees "$docker" "$account" $'ENVOY_ACCOUNT_GOOGLE_AUDIENCE=\n'"ENVOY_ACCOUNT_TOKEN_DIR=$account" ENVOY_ACCOUNT_TOKEN_FILE)
  [[ "$got" == "token in the read-only directory /run/envoy-listener" ]] ||
    fail "directory-only identity did not reach Dispatch without a shadowing child mount: $got"
  for line in 'ENVOY_ACCOUNT_TOKEN_DIR=' '# no ENVOY_ACCOUNT_TOKEN_DIR'; do
    got=$(process_sees "$docker" '' "$line" ENVOY_ACCOUNT_TOKEN_FILE)
    [[ "$got" == "ENVOY_ACCOUNT_TOKEN_FILE= and /run/envoy-listener bound from ['/dev/null']" ||
      "$got" == "no ENVOY_ACCOUNT_TOKEN_FILE and /run/envoy-listener bound from ['/dev/null']" ]] ||
      fail "an empty or unset account directory selected a token or did not bind /dev/null: $got"
  done
  got=$(render "$docker" "ENVOY_ACCOUNT_TOKEN_FILE=$account/token")
  STUB="$root/envoy-dispatch-stub" python3 -c '
import json, os, subprocess, sys
service = json.load(sys.stdin)["services"]["dispatch"]
entrypoint = [part.replace("$$", "$").replace("/usr/local/bin/envoy-dispatch", os.environ["STUB"]) for part in service["entrypoint"]]
environment = {name: value.replace("$$", "$") for name, value in service["environment"].items() if value is not None}
result = subprocess.run(entrypoint, env=environment, capture_output=True, text=True, check=True)
assert "ENVOY_ACCOUNT_TOKEN_FILE=/run/envoy-listener-file/token" in result.stdout.splitlines()
bind = next(v for v in service["volumes"] if v["target"] == "/run/envoy-listener-file/token")
assert bind["read_only"] and bind["source"].endswith("/account/token")
' <<<"$got" || fail 'legacy file identity did not reach Dispatch through its separate read-only bind'

  render "$docker" $'ENVOY_ACCOUNT_GOOGLE_AUDIENCE=\nENVOY_ACCOUNT_TOKEN_DIR=\nENVOY_ACCOUNT_TOKEN_FILE=' >"$root/config.json"
  entrypoint_refuses 'identity at the Envoy listener'
  render "$docker" $'ENVOY_ACCOUNT_GOOGLE_AUDIENCE=\n'"ENVOY_ACCOUNT_TOKEN_DIR=$account"$'\nENVOY_ACCOUNT_TOKEN_FILE=pasted.file.CANARY' >"$root/config.json"
  entrypoint_refuses 'cannot both be set'
  while IFS='|' read -r value why; do
    render "$docker" "ENVOY_ACCOUNT_TOKEN_DIR=$value" >"$root/config.json"
    refusal=$(dispatch_token_refusal <"$root/config.json")
    [[ "$refusal" == *ENVOY_ACCOUNT_TOKEN_DIR*"$why"* && "$refusal" != *"$value"* && "$refusal" != *CANARY* ]] ||
      fail "account directory that $why was not refused by name without its value: $refusal"
    if output=$(test_real_docker="$docker" up_with "ENVOY_ACCOUNT_TOKEN_DIR=$value"); then
      fail "up-dispatch.sh started with an account directory that $why"
    fi
    [[ ! -s "$log" && "$output" == *ENVOY_ACCOUNT_TOKEN_DIR*"$why"* && "$output" != *"$value"* && "$output" != *CANARY* ]] ||
      fail 'invalid account directory reached start or exposed its value'
  done <<<"$account_bad_cases"
  for value in "$account" "$(token_dir kubelet-links)" "$(token_dir temporary-beside)"; do
    render "$docker" "ENVOY_ACCOUNT_TOKEN_DIR=$value" >"$root/config.json"
    refusal=$(dispatch_token_refusal <"$root/config.json")
    [[ -z "$refusal" ]] || fail "valid account directory was refused: $refusal"
    copy_reads "$value" || fail 'accepted account directory did not resolve token after relocation'
  done
  render "$docker" "ENVOY_ACCOUNT_TOKEN_DIR=$account" | jq '.services.dispatch.volumes |= map(select(.target != "/run/envoy-listener"))' >"$root/config.json"
  refusal=$(dispatch_token_refusal <"$root/config.json")
  [[ "$refusal" == *ENVOY_ACCOUNT_TOKEN_DIR*"bound nowhere"*"/run/envoy-listener"* ]] ||
    fail 'account directory without its mount was accepted'
  for value in "$good/../good" "$root/nats-alias"; do
    lines="DISPATCH_NATS_TOKEN_DIR=$good"$'\n'"ENVOY_ACCOUNT_TOKEN_DIR=$value"
    render "$docker" "$lines" >"$root/config.json"
    refusal=$(dispatch_token_refusal <"$root/config.json")
    [[ "$refusal" == *ENVOY_ACCOUNT_TOKEN_DIR*"same directory"*DISPATCH_NATS_TOKEN_DIR* && "$refusal" != *"$good"* && "$refusal" != *"$value"* ]] ||
      fail 'same-inode directories were not refused without exposing either spelling'
    if output=$(test_real_docker="$docker" up_with "$lines"); then
      fail 'up-dispatch.sh started with same-inode token directories'
    fi
    [[ ! -s "$log" && "$output" == *ENVOY_ACCOUNT_TOKEN_DIR*"same directory"*DISPATCH_NATS_TOKEN_DIR* && "$output" != *"$root"* ]] ||
      fail 'same-inode refusal started a service or exposed a path'
  done
  lines="ENVOY_ACCOUNT_TOKEN_DIR=$account"$'\nENVOY_ACCOUNT_TOKEN_FILE=pasted.file.CANARY'
  if output=$(test_real_docker="$docker" up_with "$lines"); then
    fail 'up-dispatch.sh started with both account host inputs'
  fi
  [[ ! -s "$log" && "$output" == *ENVOY_ACCOUNT_TOKEN_DIR*"conflicts with"*ENVOY_ACCOUNT_TOKEN_FILE* && "$output" != *CANARY* && "$output" != *"$account"* ]] ||
    fail 'account input conflict did not refuse before start without values'
  for lines in $'ENVOY_ACCOUNT_GOOGLE_AUDIENCE=\n'"ENVOY_ACCOUNT_TOKEN_DIR=$account" \
    "ENVOY_ACCOUNT_TOKEN_DIR=$account"$'\nENVOY_ACCOUNT_TOKEN_FILE=' \
    "ENVOY_ACCOUNT_TOKEN_DIR=$account"$'\n'"DISPATCH_NATS_TOKEN_DIR=$good"; do
    output=$(test_real_docker="$docker" up_with "$lines") ||
      fail "up-dispatch.sh refused a valid account identity: $output"
    [[ -s "$log" ]] || fail 'up-dispatch.sh did not start with a valid account directory'
  done
done

printf 'compose-nats-token: both token directory binds, runtime token-file selection, empty inputs, filesystem refusals, distinct directories and same-inode aliases, on Compose 2.40.3 and 2.12.2: PASS\n'
