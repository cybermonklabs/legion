#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
Usage: start-issuer.sh <new work directory>

Start Keycloak, a released OpenID Connect server, as a plain process on 127.0.0.1, with a
Java runtime of its own, and print one line of JSON for enrol-person.sh and the stack:
{"issuer", "client_id", "client_secret_file", "group", "provider", "base", "pid", "dir", "log", ...}.

The realm dispatch-test holds Dispatch's client "dispatch" and a second client "elsewhere-app";
the realm dispatch-elsewhere holds a client "dispatch" of its own. Both realms sign with one RSA
key made for this run, so a token of either realm or client is signed by a key that the
issuer Dispatch trusts publishes; token-relay.py uses this to test the issuer and audience alone.

Both archives are pinned by SHA-256. TEST_PERSON_ARCHIVES names a directory that holds them
(default: $XDG_CACHE_HOME/dispatch-test-person, else ~/.cache/dispatch-test-person); an archive
missing there is downloaded into it first, and any archive whose SHA-256 differs is refused.

TEST_PERSON_GROUP (default dispatch-people) is the group Dispatch's DISPATCH_SIGNIN_GROUP names.
TEST_PERSON_CALLBACKS is a comma-separated list of the redirect addresses the client takes
(default: any port on 127.0.0.1 and localhost).
TEST_PERSON_PORT is the port (default: one the kernel picks).

Stop the server with: kill <pid>.
EOF
}

[[ $# -eq 1 && $1 != -* ]] || {
  usage
  exit 2
}

keycloak_version=26.8.4
keycloak_archive=keycloak-$keycloak_version.tar.gz
keycloak_url=https://github.com/keycloak/keycloak/releases/download/$keycloak_version/$keycloak_archive
keycloak_sha256=2668ac3b86df262d3ee1356ab90610606d2648ef7f0cce7b718d62be52e9f9cd
jre_archive=OpenJDK21U-jre_x64_linux_hotspot_21.0.13.1_2.tar.gz
jre_url=https://github.com/adoptium/temurin21-binaries/releases/download/jdk-21.0.13.1%2B2/$jre_archive
jre_sha256=18f44fab9065217f3ba61d0eef8a7b5f3c3713aa7293001b0d4ac10ede3850f0

realm=dispatch-test
other_realm=dispatch-elsewhere
client_id=dispatch
other_client_id=elsewhere-app
provider=testpool
group="${TEST_PERSON_GROUP:-dispatch-people}"
callbacks="${TEST_PERSON_CALLBACKS:-http://127.0.0.1:*,http://localhost:*}"
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

for tool in curl jq openssl python3 sha256sum tar setsid; do
  command -v "$tool" >/dev/null || {
    echo "start-issuer.sh: $tool is required on PATH" >&2
    exit 2
  }
done

if [[ -e $1 ]] && [[ -n "$(ls -A "$1" 2>/dev/null)" ]]; then
  echo "start-issuer.sh: $1 is not empty; name a new directory" >&2
  exit 2
fi
mkdir -p "$1"
chmod 700 "$1"
dir="$(cd "$1" && pwd -P)"
archives="${TEST_PERSON_ARCHIVES:-${XDG_CACHE_HOME:-$HOME/.cache}/dispatch-test-person}"
mkdir -p "$archives"

fetch() {
  local name=$1 url=$2 sum=$3
  if [[ ! -f $archives/$name ]]; then
    echo "start-issuer.sh: downloading $url" >&2
    curl -fsSL --retry 3 -o "$archives/$name.part" "$url"
    mv -f "$archives/$name.part" "$archives/$name"
  fi
  if ! printf '%s  %s\n' "$sum" "$archives/$name" | sha256sum -c --status; then
    echo "start-issuer.sh: $archives/$name is not the pinned archive (SHA-256 $sum)" >&2
    exit 1
  fi
}
fetch "$keycloak_archive" "$keycloak_url" "$keycloak_sha256"
fetch "$jre_archive" "$jre_url" "$jre_sha256"

mkdir -p "$dir/keycloak" "$dir/jre" "$dir/people"
tar -xzf "$archives/$keycloak_archive" -C "$dir/keycloak" --strip-components=1
tar -xzf "$archives/$jre_archive" -C "$dir/jre" --strip-components=1

secret() { (umask 077 && od -An -N32 -tx1 /dev/urandom | tr -d ' \n' >"$1"); }
secret "$dir/client-secret"
secret "$dir/other-client-secret"
secret "$dir/admin-password"
(umask 077 && openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$dir/signing-key.pem" 2>/dev/null)

free_port() {
  python3 -c 'import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()'
}
port="${TEST_PERSON_PORT:-$(free_port)}"
management_port="$(free_port)"
base="http://127.0.0.1:$port"
issuer="$base/realms/$realm"

mkdir -p "$dir/keycloak/data/import"
for which in main other; do
  name=$realm
  [[ $which == main ]] || name=$other_realm
  (umask 077 && jq -n --arg which "$which" --arg realm "$realm" --arg other_realm "$other_realm" \
    --arg client_id "$client_id" --arg other_client_id "$other_client_id" --arg provider "$provider" \
    --arg group "$group" --arg callbacks "$callbacks" \
    --rawfile client_secret "$dir/client-secret" --rawfile other_client_secret "$dir/other-client-secret" \
    --rawfile signing_key "$dir/signing-key.pem" \
    -f "$here/realm.jq" >"$dir/keycloak/data/import/$name-realm.json")
done

log="$dir/keycloak.log"
(
  cd "$dir/keycloak"
  export JAVA_HOME="$dir/jre" PATH="$dir/jre/bin:$PATH"
  export JAVA_OPTS_KC_HEAP="-Xms128m -Xmx1g"
  export KC_BOOTSTRAP_ADMIN_USERNAME=admin
  KC_BOOTSTRAP_ADMIN_PASSWORD="$(<"$dir/admin-password")"
  export KC_BOOTSTRAP_ADMIN_PASSWORD
  exec setsid bin/kc.sh start-dev --import-realm --http-host=127.0.0.1 --http-port="$port" \
    --http-management-port="$management_port" --hostname-strict=false </dev/null >"$log" 2>&1
) &
pid=$!

deadline=$((SECONDS + ${TEST_PERSON_START_SECONDS:-300}))
until curl -fsS --max-time 5 -o /dev/null "$issuer/.well-known/openid-configuration" 2>/dev/null; do
  if ! kill -0 "$pid" 2>/dev/null; then
    echo "start-issuer.sh: Keycloak stopped before it served $issuer; the end of $log:" >&2
    tail -n 40 "$log" >&2
    exit 1
  fi
  if ((SECONDS > deadline)); then
    echo "start-issuer.sh: Keycloak did not serve $issuer in time; the end of $log:" >&2
    tail -n 40 "$log" >&2
    kill "$pid" 2>/dev/null || true
    exit 1
  fi
  sleep 1
done

jq -cn --arg issuer "$issuer" --arg client_id "$client_id" --arg client_secret_file "$dir/client-secret" \
  --arg group "$group" --arg provider "$provider" --arg base "$base" --argjson pid "$pid" --arg dir "$dir" \
  --arg log "$log" --arg realm "$realm" --arg other_realm "$other_realm" --arg other_client_id "$other_client_id" \
  --arg other_client_secret_file "$dir/other-client-secret" --arg keycloak "$keycloak_version" \
  '{issuer: $issuer, client_id: $client_id, client_secret_file: $client_secret_file, group: $group,
    provider: $provider, base: $base, pid: $pid, dir: $dir, log: $log, realm: $realm, keycloak: $keycloak,
    other_issuer: ($base + "/realms/" + $other_realm), other_client_id: $other_client_id,
    other_client_secret_file: $other_client_secret_file}'
