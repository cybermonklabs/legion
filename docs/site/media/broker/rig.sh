#!/usr/bin/env bash
set -euo pipefail

unset PGHOSTADDR PGHOST PGSERVICE PLAYWRIGHT_BASE_URL PLAYWRIGHT_DATABASE_URL E2E_AGENT_TOKEN
unset DISPATCH_E2E_PORT FAKE_ENVOY_PORT FAKE_GITHUB_PORT FAKE_BROKER_PORT FAKE_MODEL_PORT

local_database() {
  local url=$1 rest hosts param key host
  local -a params=() list=()
  case "$url" in postgres://* | postgresql://*) ;; *) return 1 ;; esac
  rest=${url#*://}
  rest=${rest%%[/?]*}
  hosts=${rest##*@}
  if [[ $url == *\?* ]]; then
    IFS='&' read -ra params <<<"${url#*\?}"
    for param in "${params[@]}"; do
      key=${param%%=*}
      key=$(printf '%b' "${key//%/\\x}")
      case "$key" in
        host) hosts=${param#*=} ;;
        hostaddr | service) return 1 ;;
      esac
    done
  fi
  hosts=$(printf '%b' "${hosts//%/\\x}")
  IFS=, read -ra list <<<"$hosts"
  for host in "${list[@]}"; do
    [[ $host =~ ^(\[[^]]*\]|[^:]*)(:[0-9]*)?$ ]] || return 1
    host=${BASH_REMATCH[1],,}
    [[ $host == /* || $host == localhost || $host == "[::1]" || $host =~ ^127(\.[0-9]{1,3}){3}$ ]] ||
      return 1
  done
}

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$SCRIPT_DIR/../../../.." && pwd)"
OPERATOR="alice@example.com"
AGENT_HOST="example-host-build"

if [ "${1:-}" = "--" ]; then
  shift
elif [ "$#" -gt 0 ]; then
  echo "rig: unexpected argument $1 (usage: rig.sh [-- <command...>])" >&2
  exit 2
fi
: "${DATABASE_URL:?DATABASE_URL must name a Postgres database this run may empty}"
local_database "$DATABASE_URL" || {
  echo "rig: DATABASE_URL must be a postgres:// URL naming a database on this machine (a loopback host or a unix socket directory)" >&2
  exit 1
}
for tool in go bun python3 psql curl openssl sudo unshare setpriv; do
  command -v "$tool" >/dev/null || { echo "rig: $tool is required on PATH" >&2; exit 1; }
done
sudo -n true 2>/dev/null || { echo "rig: the agent machine's helper needs passwordless sudo" >&2; exit 1; }

work="$(mktemp -d /tmp/legion-docs-broker.XXXXXX)"
evidence=$work
timeout_hook=
note() { printf 'rig: %s\n' "$*" >&2; }
fail() {
  note "$*"
  exit 1
}
# shellcheck source-path=SCRIPTDIR/../../../.. source=scripts/e2e/lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR/../../../.. source=packages/envoy/scripts/lib/pg-url.sh
. "$root/packages/envoy/scripts/lib/pg-url.sh"
# shellcheck source-path=SCRIPTDIR/../../../.. source=packages/envoy/scripts/lib/exec-env.sh
. "$root/packages/envoy/scripts/lib/exec-env.sh"
mkdir -p "$work/logs" "$work/bin" "$work/agent"

broker_pid='' issuer_pid='' fake_envoy_pid='' fake_github_pid='' fake_model_pid='' dispatch_pid='' helper_pid='' dispatch_keeper_pid=''
broker_database='' admin_url='' dispatch_port='' fake_envoy_port='' fake_github_port='' fake_model_port=''
cleanup() {
  local status=$? pid
  [ -n "$helper_pid" ] || record_pid_file "$work/agent/helper.pid" helper_pid || true
  stop_pid "$helper_pid"
  for pid in "$dispatch_pid" "$fake_model_pid" "$fake_github_pid" "$fake_envoy_pid" "$broker_pid" "$issuer_pid"; do
    [ -z "$pid" ] || signal_group "$pid" TERM
    stop_pid "$pid"
  done
  stop_pid "$dispatch_keeper_pid"
  if [ -n "$broker_database" ]; then
    PGOPTIONS="-c client_min_messages=warning" pg_url_run "$admin_url" psql -q \
      -c "drop database if exists ${broker_database} with (force)" >/dev/null 2>&1 || true
  fi
  note "stopped; logs kept in $work/logs"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

note "building the broker, dev-oidc-issuer, agent-secrets and agent-secrets-helper"
(cd "$root/packages/envoy" && CGO_ENABLED=0 go build -o "$work/bin/" ./cmd/dev-oidc-issuer &&
  CGO_ENABLED=0 go build -o "$work/bin/broker" ./cmd/cipherd &&
  CGO_ENABLED=0 go build -o "$work/bin/agent-secrets" ./cmd/cipher &&
  CGO_ENABLED=0 go build -o "$work/bin/agent-secrets-helper" ./cmd/cipher-helper)

url_base="${DATABASE_URL%%\?*}"
url_query="${DATABASE_URL#"$url_base"}"
admin_url="${url_base%/*}/postgres${url_query}"
run_database="docs_broker_$(printf '%s' "${work##*.}" | tr '[:upper:]' '[:lower:]')"
broker_database_url="${url_base%/*}/${run_database}${url_query}"
PGOPTIONS="-c client_min_messages=warning" pg_url_run "$admin_url" psql -v ON_ERROR_STOP=1 -q \
  -c "create database ${run_database}"
broker_database=$run_database

secrets_prefix="example/agent-secrets/"
cat >"$work/memory-secrets.json" <<EOF
{"secrets": [{"name": "${secrets_prefix}demo-api-key",
  "tags": {"owner": "${OPERATOR}", "tier": "human"}, "value": "demo-key-not-a-real-secret-7f3a"}]}
EOF
chmod 600 "$work/memory-secrets.json"
dispatch_account="system:serviceaccount:example-ns:example-dispatch"
broker_audience="legion-broker-pod"
signin_client="docs-broker"
signin_secret_file="$work/signin-client-secret"
signin_domain="${OPERATOR#*@}"
(umask 077 && openssl rand -hex 32 >"$signin_secret_file")
note "starting dev-oidc-issuer"
start_process issuer "$work/bin/dev-oidc-issuer" \
  --token "$broker_audience=$dispatch_account=$work/dispatch-account-token" \
  --code-flow "$signin_client=$signin_secret_file=http://127.0.0.1/signin/callback" \
  --sign-in-as "$OPERATOR"
await_start issuer "$issuer_pid" 60 "dev-oidc-issuer to report its URL" \
  grep -q 'issuer listening url=' "$work/logs/issuer.log"
issuer_url="$(sed -n 's/.*issuer listening url=\([^ ]*\).*/\1/p' "$work/logs/issuer.log" | head -n1)"
keep_port dispatch_keeper dispatch_port
dispatch_url="http://127.0.0.1:${dispatch_port}"

note "starting the broker"
start_process broker exec_with_env PATH="$PATH" \
  BROKER_DATABASE_URL="$broker_database_url" \
  BROKER_LISTEN_ADDR=127.0.0.1:0 \
  BROKER_PUBLIC_URL=http://127.0.0.1:0 \
  BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0 \
  BROKER_MACHINE_LOGIN_URL="$dispatch_url/credentials/machine" \
  BROKER_K8S_OIDC_ISSUER="$issuer_url" \
  BROKER_K8S_OIDC_AUDIENCE="$broker_audience" \
  BROKER_API_ACCOUNTS="dispatch=$dispatch_account" \
  BROKER_SECRETS_PREFIX="$secrets_prefix" \
  BROKER_SECRETS_STORE=memory \
  BROKER_MEMORY_SECRETS_FILE="$work/memory-secrets.json" \
  BROKER_SIGNIN_ISSUER="$issuer_url" \
  BROKER_SIGNIN_CLIENT_ID="$signin_client" \
  BROKER_SIGNIN_CLIENT_SECRET_FILE="$signin_secret_file" \
  BROKER_SIGNIN_DOMAIN="$signin_domain" \
  -- "$work/bin/broker"
await_start broker "$broker_pid" 60 "the broker to report its address" \
  grep -q '"message":"broker listening","addr":"[^"]*"' "$work/logs/broker.log"
broker_url="http://$(sed -n 's/.*"message":"broker listening","addr":"\([^"]*\)".*/\1/p' "$work/logs/broker.log" | head -n1)"
until_true 30 "the broker's health check" curl -sf "$broker_url/healthz"

if [ ! -f "$root/packages/dispatch/web/dist/index.html" ]; then
  note "building the Dispatch dashboard"
  (cd "$root" && bun install --frozen-lockfile >/dev/null)
  (cd "$root/packages/dispatch" && bun run build:web >/dev/null)
fi
start_process fake_envoy bun "$root/packages/dispatch/e2e/fake-envoy.ts"
start_process fake_github bun "$root/packages/dispatch/e2e/fake-github.ts"
start_process fake_model bun "$root/packages/dispatch/e2e/fake-model.ts"
await_start fake_envoy "$fake_envoy_pid" 60 "the fake Envoy to report its port" \
  report_port "$work/logs/fake_envoy.log" 'fake envoy listener on 127\.0\.0\.1:'
fake_envoy_port=$(report_port "$work/logs/fake_envoy.log" 'fake envoy listener on 127\.0\.0\.1:')
await_start fake_github "$fake_github_pid" 60 "the fake GitHub to report its port" \
  report_port "$work/logs/fake_github.log" 'fake github listener on 127\.0\.0\.1:'
fake_github_port=$(report_port "$work/logs/fake_github.log" 'fake github listener on 127\.0\.0\.1:')
await_start fake_model "$fake_model_pid" 60 "the fake model to report its port" \
  report_port "$work/logs/fake_model.log" 'fake model listener on 127\.0\.0\.1:'
fake_model_port=$(report_port "$work/logs/fake_model.log" 'fake model listener on 127\.0\.0\.1:')
export FAKE_ENVOY_PORT=$fake_envoy_port FAKE_GITHUB_PORT=$fake_github_port FAKE_MODEL_PORT=$fake_model_port
export DISPATCH_E2E_AGENT_SECRETS_URL="$broker_url" DISPATCH_E2E_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$work/dispatch-account-token"
note "starting Dispatch at $dispatch_url"
DISPATCH_E2E_LISTEN_FROM="${rig_keeper_socket[dispatch_keeper]}" start_process dispatch bash "$root/packages/dispatch/e2e/run-server.sh"
await_start dispatch "$dispatch_pid" 600 "Dispatch" curl -sf --max-time 5 "$dispatch_url/"
export DISPATCH_E2E_PORT=$dispatch_port
note "emptying the Dispatch database"
bun "$SCRIPT_DIR/seed.ts"

printf '%s\n' "$OPERATOR" >"$work/agent/operator"
home="$work/agent/home"
mkdir -p "$home"
cp "$SCRIPT_DIR/agent/bashrc" "$home/.bashrc"
touch "$home/.hushlogin"
cp -r "$SCRIPT_DIR/agent/demo" "$home/demo"
note "starting the agent machine $AGENT_HOST"
# shellcheck disable=SC2016,SC2154 # the inner sh expands its own positional parameters; record_pid_sh is lib/process-tree.sh's
start_process agent sudo -n unshare --uts --fork -- env -i PATH="$work/bin:/usr/bin:/bin" \
  AGENT_SECRETS_URL="$broker_url" \
  AGENT_SECRETS_HELPER_SOCK="$work/agent/helper.sock" \
  AGENT_SECRETS_OPERATOR_FILE="$work/agent/operator" \
  AGENT_SECRETS_MACHINE_FILE="$work/agent/machine.json" \
  sh -c 'hostname "$1" || exit; record=$2; shift 2; exec sh -c "$record" record-pid "$@"' \
  helper "$AGENT_HOST" "$record_pid_sh" "$work/agent/helper.pid" \
  setpriv --reuid="$(id -u)" --regid="$(id -g)" --init-groups agent-secrets-helper serve
until_true 30 "the helper's pid" record_pid_file "$work/agent/helper.pid" helper_pid
await_start agent "$helper_pid" 600 "agent-secrets-helper" \
  grep -q 'agent-secrets-helper listening' "$work/logs/agent.log"
agent_exec="$work/agent-exec"
cat >"$agent_exec" <<EOF
#!/usr/bin/env bash
cd "$home/demo"
exec env -i PATH="$work/bin:/usr/bin:/bin" HOME="$home" TERM="\${TERM:-xterm-256color}" LANG=C.UTF-8 \\
  AGENT_SECRETS_URL="$broker_url" AGENT_SECRETS_HELPER_SOCK="$work/agent/helper.sock" \\
  AGENT_SECRETS_APPROVE_URL="$dispatch_url" "\$@"
EOF
chmod +x "$agent_exec"

cat >&2 <<EOF

rig: ready.

  Dispatch    $dispatch_url  (sign in as $OPERATOR at $dispatch_url/auth/_dev/signin?login=$OPERATOR)
  broker      $broker_url  (its approval page signs $OPERATOR in at dev-oidc-issuer, client $signin_client)
  agent       $agent_exec bash   (hostname $AGENT_HOST; agent-secrets-helper for $OPERATOR)
  logs        $work/logs

  On the agent machine: agent-secrets machine login, type its code at $dispatch_url/credentials/machine,
  then agent-secrets register --wait 10 --exec -- bash, then
  agent-secrets DEMO_API_KEY --reason "<why>" -- ./check-demo-key.sh, and approve that request
  at the approve_url it prints, $broker_url/approve/<record>.
EOF

if [ "$#" -gt 0 ]; then
  BROKER_RIG_DISPATCH_URL="$dispatch_url" BROKER_RIG_AGENT_EXEC="$agent_exec" "$@"
else
  wait "$broker_pid"
fi
