#!/usr/bin/env bash
set -euo pipefail
# Database capabilities must never appear in inherited shell tracing.
{ set +x; } 2>/dev/null
# The REAL secrets broker e2e/broker-approval.e2e.ts approves requests on, and the issuer it trusts,
# as two harness listeners (e2e/harness-listeners.ts):
#
#   run-broker.sh issuer   cmd/dev-oidc-issuer, always on a port the OS chooses
#   run-broker.sh broker   cmd/cipherd on REAL_BROKER_PORT, or a port the OS chooses with it unset
#
# The issuer stands in for two things: the cluster's ServiceAccount token issuer, whose minted
# tokens the seeding step (packages/envoy/internal/cipher/ciphertest/requestseed) logs a service in
# and enrolls its pods with, and the person's sign-in provider for the broker's own client, signing
# a person in with no page to fill in. Dispatch's server never reaches this broker: it keeps
# relaying e2e/fake-broker.ts, whose pending rows a row points at this broker's records, so only
# the browser and the seeding step speak to it.
#
# The ports follow e2e/harness-ports.ts: a variable left unset means bind port 0 and report the
# port the OS chose, and a set one is bound as given. Each half prints exactly one line
# e2e/harness-listeners.ts matches to read its port from:
#
#   dev-oidc-issuer: issuer listening url=http://127.0.0.1:<port>
#   {"time":…,"severity":"INFO","message":"broker listening","addr":"127.0.0.1:<port>"}
#
# cmd/dev-oidc-issuer has no way to bind a given port, so DEV_OIDC_ISSUER_PORT set is refused for
# the issuer rather than ignored, as e2e/run-signin-issuer.sh refuses its own. The broker half
# reads that variable instead: e2e/harness-start.ts exports it from the issuer's report, and the
# broker takes that URL as its token issuer and its sign-in provider, so a broker started with it
# unset is refused too. The broker's public URL follows the port it binds, since the approval
# page refuses a form post from any other origin: with REAL_BROKER_PORT set both name that port,
# and with it unset both are port 0, which cmd/cipherd resolves from the address it bound
# (packages/envoy/cmd/cipherd/main.go).
#
# DISPATCH_E2E_BROKER_BIN_DIR names a directory holding broker, dev-oidc-issuer and requestseed
# that the caller built, which this run execs instead of building them from this checkout (the
# build below; run-server.sh's DISPATCH_E2E_SERVER_BIN is the precedent). Unset, this script
# builds them, which is what a developer's machine and an issue pod do. Its one caller is CI:
# the shard jobs of .github/workflows/dispatch-browser.yaml run in a container with no Go
# toolchain, and that file's binaries job builds the three for them. The alone jobs run in such a
# container too, but their projects select no row of e2e/broker-approval.e2e.ts, so they start no
# run of this script (e2e/harness-real-broker.ts).
#
# It serves one directory only, packages/envoy/out/dispatch-e2e-broker under this checkout, and
# the check below refuses every other one: e2e/real-broker.ts runs requestseed out of that path
# alone, resolved against its own module and from no variable, so a run handed any other
# directory would exec the two binaries this script runs from it and then fail the first row
# that seeds a request, on a path nobody named. Saying that in this header was not enough - a
# trap written down is still a trap - so the value is refused here, at the start of the run,
# where the name that is wrong is still in hand.
#
# DATABASE_URL is the Dispatch suite's own database, which e2e/seed.ts truncates; the broker never
# touches it, and runs instead in a database of its own on the same server, <that database>_broker,
# dropped and created afresh on every start so each harness begins with no enrollment, request or
# session.
: "${DATABASE_URL:?DATABASE_URL must name an isolated Dispatch e2e database}"
mode="${1:-}"
# The harness Dispatch this broker names in the machine-login link on its page. The broker row
# follows the Dispatch server's in the table, so the harness has exported its port by then; 8777
# is the placeholder for a broker started by hand, which that link alone names.
e2e_port="${DISPATCH_E2E_PORT:-8777}"
broker_port="${REAL_BROKER_PORT:-0}"
e2e_dir="$(cd "$(dirname "$0")" && pwd)"
# psql is given a database URL without its password, and the password in PGPASSWORD, as
# e2e/psql.ts gives it; packages/envoy's scripts and this one share the one shell split.
# shellcheck source-path=SCRIPTDIR source=../../envoy/scripts/lib/pg-url.sh
. "$e2e_dir/../../envoy/scripts/lib/pg-url.sh"

# The one directory this script serves: the build below writes the three binaries into it, a
# handed-over DISPATCH_E2E_BROKER_BIN_DIR must name it, and the memory secrets file is written in
# it. It is resolved to an absolute path here because the check of that variable runs before the
# `cd` to packages/envoy below, and one name for the directory is all the script needs.
work="$(cd "$e2e_dir/../../envoy" && pwd)/out/dispatch-e2e-broker"

# The three binaries the broker's harness needs; the header above says what
# DISPATCH_E2E_BROKER_BIN_DIR holds and who sets it. The check below reads the handed-over value
# above the `cd` to packages/envoy, so a relative value resolves against the directory this
# script is working in when it starts, which under the harness is packages/dispatch -
# e2e/harness-start.ts starts every listener there - and not the directory a caller exported it
# from. A relative value written anywhere else therefore names somewhere this script does not
# serve, and the check below refuses it by the name it was handed rather than letting it stand
# for whatever it happens to resolve to.
# This script execs exactly one of broker and dev-oidc-issuer per invocation and never runs
# requestseed: e2e/real-broker.ts runs that one itself, out of
# packages/envoy/out/dispatch-e2e-broker, the fixed path the build below writes to and the one
# the shard and alone jobs download the binaries into. That is why the check below asks a
# handed-over directory for requestseed too, and why it refuses a directory that is not that
# one.
# Unset, the build below is this checkout's, as it always was: a developer's machine and an
# issue pod set this no more than they set DISPATCH_E2E_SERVER_BIN. The build is skipped only
# when the caller hands the directory over, never on a comparison of what is newer than what: a
# test like that has to be right about every input go list names, and when it is wrong it serves
# a stale broker and the suite tests the wrong build.
prebuilt_bin="${DISPATCH_E2E_BROKER_BIN_DIR:-}"
if [ -n "$prebuilt_bin" ]; then
  # The handed-over value against `$work`, which is resolved the way e2e/real-broker.ts resolves
  # that directory: against this script's own place in the checkout, never against the caller's
  # directory. Both sides go through `cd <dir> && pwd -P`, so a trailing slash, a `..` and a
  # symlinked checkout compare as the one path they name, and a value naming anywhere else is
  # refused here rather than in the first row that seeds a request, minutes later and nowhere
  # near its cause.
  handed=$(cd "$prebuilt_bin" 2>/dev/null && pwd -P) || handed=""
  if [ -z "$handed" ] || [ "$handed" != "$(cd "$work" 2>/dev/null && pwd -P)" ]; then
    echo "run-broker.sh: DISPATCH_E2E_BROKER_BIN_DIR=$DISPATCH_E2E_BROKER_BIN_DIR is not packages/envoy/out/dispatch-e2e-broker of this checkout, the one directory it serves: e2e/real-broker.ts runs requestseed out of that path alone, so a row that seeds a request would fail there whatever this script exec'd from somewhere else" >&2
    exit 2
  fi
  for binary in broker dev-oidc-issuer requestseed; do
    if [ ! -x "$work/$binary" ]; then
      echo "run-broker.sh: DISPATCH_E2E_BROKER_BIN_DIR=$DISPATCH_E2E_BROKER_BIN_DIR holds no executable $binary" >&2
      exit 2
    fi
  done
fi

# The broker's own OpenID Connect client at the issuer, whose secret both processes read from a
# file: a throwaway value committed beside this script, as e2e/fake-broker-account-token is. Every
# signed-in person's hd claim names the domain the broker requires.
signin_client=dispatch-e2e-broker
signin_secret_file="$e2e_dir/broker-signin-client-secret"
signin_domain=example.com

# The accounts the broker lists and the audience it takes their tokens for. requestseed names the
# same launcher service, launcher account, pod account and audience as its own constants.
pod_audience=example-broker-pod
launcher_service=example-launcher
launcher_account=system:serviceaccount:example-system:example-launcher
# The account requestseed's worker pods run as, which BROKER_SERVICES binds to the launcher's
# service below: that binding is the deployment saying the launcher launches those pods, and
# without it the launcher's own token login enrols its own pod alone and every seeded pod is
# refused 403 POD_NOT_LAUNCHED (enroll.Service.podUnderTokenLogin). It is a different account
# from launcher_account because the launcher does not run as it: a BROKER_SERVICE_LOGINS account
# that BROKER_SERVICES also binds for that service's pods is a pod enrolling itself, which
# reaches the one pod whose token made the login and no other, while this stack drives the
# launcher enrolling the worker pods.
pod_account=system:serviceaccount:example:example-worker
dispatch_account=system:serviceaccount:example-ns:example-dispatch

# The namespace the memory secrets sit under; the broker reads them from the file below
# (BROKER_SECRETS_STORE=memory), and nothing here calls a cloud.
secrets_prefix=example/agent-secrets/

case "$mode" in
  issuer | broker) ;;
  *)
    echo "run-broker.sh: want issuer or broker, not '$mode'" >&2
    exit 2
    ;;
esac

# Both halves name the issuer by DEV_OIDC_ISSUER_PORT, and neither can go on without the right
# answer here, so each is refused before the build rather than after it. cmd/dev-oidc-issuer
# serves on a loopback port the OS chooses, so a port given to the issuer could only be ignored,
# as e2e/run-signin-issuer.sh refuses its own. The broker discovers that issuer before it binds,
# and e2e/harness-start.ts has exported the port from the issuer row's report by the time the
# broker row starts.
if [ "$mode" = issuer ]; then
  if [ -n "${DEV_OIDC_ISSUER_PORT:-}" ]; then
    echo "run-broker.sh: the dev issuer serves on a port the OS chooses; unset DEV_OIDC_ISSUER_PORT" >&2
    exit 2
  fi
else
  : "${DEV_OIDC_ISSUER_PORT:?DEV_OIDC_ISSUER_PORT must name the dev issuer \`run-broker.sh issuer\` reported}"
  issuer_url="http://127.0.0.1:$DEV_OIDC_ISSUER_PORT"
fi

cd "$e2e_dir/../../envoy"
# Build the three binaries once per checkout under a lock. Issuer mode execs its
# listener; broker mode supervises its child so LOGIN cleanup runs after it exits.
# out/ is ignored, so nothing built here is tracked. The work directory is made whether or not
# this run builds: the memory secrets file below is written in it, and with the binaries handed
# over it is the only thing this script still writes there.
mkdir -p "$work"
if [ -z "$prebuilt_bin" ]; then
  flock "$work/.build.lock" go build -o "$work/" ./cmd/dev-oidc-issuer ./internal/cipher/ciphertest/requestseed
  flock "$work/.build.lock" go build -o "$work/broker" ./cmd/cipherd
fi

if [ "$mode" = issuer ]; then
  # One client, the broker's, whose secret the issuer reads from the file once at its start, and
  # whose one callback is the approval page's on loopback, taken at whatever port the broker row
  # binds. An authorization with nobody queued signs alice in, so every sign-in that reaches the
  # issuer ends with a person; her hd claim is signin_domain, the domain the broker requires.
  exec "$work/dev-oidc-issuer" \
    --code-flow "$signin_client=$signin_secret_file=http://127.0.0.1/signin/callback" \
    --sign-in-as "alice@$signin_domain"
fi

# The broker's database, beside DATABASE_URL's on the same server. psql runs as e2e/psql.ts runs
# it: the URL without its password and the password in PGPASSWORD (pg_url_run), and without
# PGHOSTADDR, since libpq would otherwise connect to that address instead of the URL's host.
if ! [[ "$DATABASE_URL" =~ ^(postgres(ql)?://[^/?]+)/([^/?]+)(\?.*)?$ ]]; then
  echo "run-broker.sh: DATABASE_URL must be postgres://<user>@<host>:<port>/<database>" >&2
  exit 2
fi
broker_server="${BASH_REMATCH[1]}"
broker_database="${BASH_REMATCH[3]}_broker"
broker_database_url="${broker_server}/${broker_database}${BASH_REMATCH[4]}"
# psql_without_hostaddr ARGS...: psql with PGHOSTADDR left out of its environment. broker_psql
# ARGS...: that psql on DATABASE_URL's database, its password in PGPASSWORD alone.
psql_without_hostaddr() { env -u PGHOSTADDR psql "$@"; }
broker_psql() { pg_url_run "$DATABASE_URL" psql_without_hostaddr -X -q -v ON_ERROR_STOP=1 "$@"; }

# These files belong to this invocation, not the binary directory shared by stacks. The helper
# publishes capabilities only on success, and cleanup_broker runs its cleanup.sql whenever that
# file is there.
cipher_roles_dir=""
broker_child=""
cleanup_broker() {
  local status=$?
  trap - EXIT
  trap '' HUP INT TERM PIPE
  if [ -n "$broker_child" ]; then
    kill -TERM "$broker_child" 2>/dev/null || true
    wait "$broker_child" 2>/dev/null || true
  fi
  if [ -n "$cipher_roles_dir" ] && [ -f "$cipher_roles_dir/capabilities/cleanup.sql" ]; then
    pg_url_run "$broker_database_url" psql_without_hostaddr -X -q -v ON_ERROR_STOP=1 \
      -f "$cipher_roles_dir/capabilities/cleanup.sql" >/dev/null 2>&1 ||
      echo "run-broker.sh: could not remove this invocation's database LOGINs" >&2
  fi
  [ -z "$cipher_roles_dir" ] || rm -rf -- "$cipher_roles_dir"
  exit "$status"
}
trap cleanup_broker EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
# From template0: an extension the server's template1 carries would refuse the roles bootstrap's
# fresh public schema.
broker_psql -c "drop database if exists \"$broker_database\" with (force)" \
  -c "create database \"$broker_database\" template template0"

cipher_roles_dir="$(mktemp -d "${TMPDIR:-/tmp}/dispatch-e2e-cipher-roles.XXXXXX")"
mkdir -m 700 "$cipher_roles_dir/capabilities"
(umask 077; "$work/broker" database-rights >"$cipher_roles_dir/rights.json")
CIPHER_FIXTURE_ADMIN_URL="$broker_database_url" \
  env -u PGHOSTADDR bash "$e2e_dir/../../envoy/scripts/bootstrap-cipher-roles-fixture.sh" \
    --admin-dsn-env CIPHER_FIXTURE_ADMIN_URL --inventory "$cipher_roles_dir/rights.json" \
    --out "$cipher_roles_dir/capabilities"
migration_database_url="$(cat "$cipher_roles_dir/capabilities/migration-url")"
serving_database_url="$(cat "$cipher_roles_dir/capabilities/serving-url")"

# The memory store: a human-tier secret each of the suite's people owns, which a pod's
# request waits on that person to approve, and a shared one anyone signed in may approve.
#
# The file is renamed into place rather than written in place, which is what keeps it safe. Each
# stack runs a Postgres of its own and names the database in it the same as every other stack
# does (databaseName, e2e/harness-postgres.ts), so the database alone named one path for every
# stack of a run while the directory they write it in is shared. A plain redirect truncates
# first, so a broker that read between one stack's truncate and its write got an empty file,
# which is what one of four brokers died of on run 42403409126, job 128496236572.
#
# The name carries this stack's server as the URL spells it, which told the stacks apart while
# each served on a TCP port of its own. Every stack now serves on a unix socket, and its URL's
# authority is `postgres://postgres@` for all of them (the socket's directory is in the URL's
# `host=` parameter, which the regex at :187 does not read), so every stack of a run writes and
# reads one shared file again. The atomic rename is what makes that safe: a reader sees one
# whole file or another, never a truncated one, and every stack writes the same constants, so
# which write lands last does not matter.
memory_secrets_stack="$(printf '%s' "$broker_server" | tr -c 'A-Za-z0-9_.-' '_')"
memory_secrets_file="$work/memory-secrets-$broker_database-$memory_secrets_stack.json"
(
  umask 077
  cat >"$memory_secrets_file.$$.tmp" <<EOF
{"secrets": [
  {"name": "${secrets_prefix}alice-deploy-key",
   "tags": {"owner": "alice@${signin_domain}", "tier": "human"}, "value": "alice-deploy-value"},
  {"name": "${secrets_prefix}bob-deploy-key",
   "tags": {"owner": "bob@${signin_domain}", "tier": "human"}, "value": "bob-deploy-value"},
  {"name": "${secrets_prefix}shared-deploy-key",
   "tags": {"owner": "shared", "tier": "human"}, "value": "shared-deploy-value"}
]}
EOF
  mv -f "$memory_secrets_file.$$.tmp" "$memory_secrets_file"
)

# The broker discovers its token issuer before it listens and refuses to boot without it. The
# harness has it serving already, since the issuer row reported before this row started, so this
# wait is for a broker started by hand beside an issuer still building.
for _ in $(seq 1 120); do
  curl -sf -o /dev/null "$issuer_url/.well-known/openid-configuration" && break
  sleep 0.5
done
curl -sf -o /dev/null "$issuer_url/.well-known/openid-configuration" || {
  echo "run-broker.sh: the dev issuer at $issuer_url did not answer within 60 s" >&2
  exit 1
}

# The broker is a test fixture: it inherits no BROKER_* setting from the shell that starts
# Playwright, and no home directory. BROKER_DRAIN_SECONDS=0 stops it at once, with no load
# balancer to drain from. BROKER_MACHINE_LOGIN_URL is the harness Dispatch's machine-login page.
# BROKER_METRICS_LISTEN_ADDR is a port the kernel picks, since each stack of the harness runs a
# broker of its own and nothing here scrapes it. Settings reach the child through its
# environment, never through a process's arguments. The supervising shell reaps it
# before removing its LOGINs; the harness retains the database for fixture inspection.
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    BROKER_*) unset "$name" ;;
  esac
done

# A signal may interrupt wait before its child exits. Forward it and keep waiting
# until the child has been reaped, returning the child's own final exit status.
broker_wait_interrupted=false
broker_pending_signal=""
broker_stop_status=0
forward_broker_signal() {
  broker_wait_interrupted=true
  broker_pending_signal="$1"
  case "$1" in
    HUP) broker_stop_status=129 ;;
    INT) broker_stop_status=130 ;;
    TERM) broker_stop_status=143 ;;
  esac
  [ -z "$broker_child" ] || kill -s "$1" "$broker_child" 2>/dev/null || true
}
wait_broker_child() {
  local status
  [ -z "$broker_pending_signal" ] || forward_broker_signal "$broker_pending_signal"
  while :; do
    broker_wait_interrupted=false
    status=0
    wait "$broker_child" || status=$?
    [ "$broker_wait_interrupted" = true ] || break
  done
  broker_child=""
  return "$status"
}
exec_broker() {
  trap 'forward_broker_signal HUP' HUP
  trap 'forward_broker_signal INT' INT
  trap 'forward_broker_signal TERM' TERM
  BROKER_DATABASE_URL="$migration_database_url" "$work/broker" migrate &
  broker_child=$!
  wait_broker_child || return $?
  [ "$broker_stop_status" = 0 ] || return "$broker_stop_status"
  # End broker migration
  export BROKER_DATABASE_URL="$serving_database_url" \
    BROKER_DATABASE_SERVING_ROLE=cipher_serving \
    BROKER_LISTEN_ADDR="127.0.0.1:$broker_port" \
    BROKER_PUBLIC_URL="http://127.0.0.1:$broker_port" \
    BROKER_METRICS_LISTEN_ADDR="127.0.0.1:0" \
    BROKER_MACHINE_LOGIN_URL="http://127.0.0.1:$e2e_port/credentials/machine" \
    BROKER_SECRETS_PREFIX="$secrets_prefix" \
    BROKER_SECRETS_STORE=memory \
    BROKER_MEMORY_SECRETS_FILE="$memory_secrets_file" \
    BROKER_DRAIN_SECONDS=0 \
    BROKER_K8S_OIDC_ISSUER="$issuer_url" \
    BROKER_K8S_OIDC_AUDIENCE="$pod_audience" \
    BROKER_SERVICE_LOGINS="$launcher_service=$launcher_account" \
    BROKER_SERVICES="$launcher_service=$pod_account" \
    BROKER_API_ACCOUNTS="dispatch=$dispatch_account" \
    BROKER_SIGNIN_ISSUER="$issuer_url" \
    BROKER_SIGNIN_CLIENT_ID="$signin_client" \
    BROKER_SIGNIN_CLIENT_SECRET_FILE="$signin_secret_file" \
    BROKER_SIGNIN_DOMAIN="$signin_domain" \
    HOME=/nonexistent \
    XDG_CACHE_HOME=/nonexistent \
    XDG_CONFIG_HOME=/nonexistent \
    XDG_DATA_HOME=/nonexistent
  "$work/broker" &
  broker_child=$!
  wait_broker_child
}
exec_broker
