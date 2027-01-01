#!/usr/bin/env bash
set -euo pipefail
: "${DATABASE_URL:?DATABASE_URL must name an isolated Dispatch e2e database}"
mode="${1:-}"
e2e_port="${DISPATCH_E2E_PORT:-8777}"
broker_port="${REAL_BROKER_PORT:-0}"
e2e_dir="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source-path=SCRIPTDIR source=../../envoy/scripts/lib/pg-url.sh
. "$e2e_dir/../../envoy/scripts/lib/pg-url.sh"

work="$(cd "$e2e_dir/../../envoy" && pwd)/out/dispatch-e2e-broker"

prebuilt_bin="${DISPATCH_E2E_BROKER_BIN_DIR:-}"
bin_dir=$work
if [ -n "$prebuilt_bin" ]; then
  bin_dir=$prebuilt_bin
  [[ "$bin_dir" == /* ]] || bin_dir="$PWD/$bin_dir"
  for binary in broker dev-oidc-issuer requestseed; do
    if [ ! -x "$bin_dir/$binary" ]; then
      echo "run-broker.sh: DISPATCH_E2E_BROKER_BIN_DIR=$DISPATCH_E2E_BROKER_BIN_DIR holds no executable $binary" >&2
      exit 2
    fi
  done
fi

signin_client=dispatch-e2e-broker
signin_secret_file="$e2e_dir/broker-signin-client-secret"
signin_domain=example.com

pod_audience=example-broker-pod
launcher_service=example-launcher
launcher_account=system:serviceaccount:example-system:example-launcher
pod_account=system:serviceaccount:example:example-worker
dispatch_account=system:serviceaccount:example-ns:example-dispatch

secrets_prefix=example/agent-secrets/

case "$mode" in
  issuer | broker) ;;
  *)
    echo "run-broker.sh: want issuer or broker, not '$mode'" >&2
    exit 2
    ;;
esac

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
mkdir -p "$work"
if [ -z "$prebuilt_bin" ]; then
  flock "$work/.build.lock" go build -o "$work/" ./cmd/dev-oidc-issuer ./internal/cipher/ciphertest/requestseed
  flock "$work/.build.lock" go build -o "$work/broker" ./cmd/cipherd
fi

if [ "$mode" = issuer ]; then
  exec "$bin_dir/dev-oidc-issuer" \
    --code-flow "$signin_client=$signin_secret_file=http://127.0.0.1/signin/callback" \
    --sign-in-as "alice@$signin_domain"
fi

database_url_shape='^(postgres(ql)?://([^][/?[:space:]]|\[[^][/?[:space:]]+\])+)/([A-Za-z0-9_.-]+)(\?([^[:space:]]*))?$'
if ! [[ "$DATABASE_URL" =~ $database_url_shape ]]; then
  echo "run-broker.sh: DATABASE_URL must be postgres://<user>@<host>:<port>/<database> without spaces, with brackets only around a host, and with a database name of letters, digits, '_', '.' and '-'" >&2
  exit 2
fi
broker_server="${BASH_REMATCH[1]}"
broker_database="${BASH_REMATCH[4]}_broker"
broker_database_url="${broker_server}/${broker_database}${BASH_REMATCH[5]}"
IFS='&' read -r -a database_url_params <<<"${BASH_REMATCH[6]}"
for param in "${database_url_params[@]}"; do
  pg_url_decode param_name "${param%%=*}" || param_name=""
  if [ "$param_name" = dbname ]; then
    echo "run-broker.sh: DATABASE_URL must name its database in its path, without a dbname in its query string" >&2
    exit 2
  fi
done
psql_without_hostaddr() { env -u PGHOSTADDR psql "$@"; }
broker_psql() { pg_url_run "$DATABASE_URL" psql_without_hostaddr -X -q -v ON_ERROR_STOP=1 "$@"; }
broker_psql -c "drop database if exists \"$broker_database\" with (force)" \
  -c "create database \"$broker_database\""

memory_secrets_stack="$(printf '%s' "${broker_server##*@}" | tr -c 'A-Za-z0-9_.-' '_')"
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

for _ in $(seq 1 120); do
  curl -sf -o /dev/null "$issuer_url/.well-known/openid-configuration" && break
  sleep 0.5
done
curl -sf -o /dev/null "$issuer_url/.well-known/openid-configuration" || {
  echo "run-broker.sh: the dev issuer at $issuer_url did not answer within 60 s" >&2
  exit 1
}

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    BROKER_*) unset "$name" ;;
  esac
done
exec_broker() {
  export BROKER_DATABASE_URL="$broker_database_url" \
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
  exec "$bin_dir/broker"
}
exec_broker
