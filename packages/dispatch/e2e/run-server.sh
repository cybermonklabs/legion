#!/usr/bin/env bash
set -euo pipefail
case ${BASH_SOURCE[0]} in */*) run_server_dir=${BASH_SOURCE[0]%/*} ;; *) run_server_dir=. ;; esac
unset NATS_NKEY_SEED NATS_NKEY_SEED_FILE

case "${DISPATCH_E2E_PROCESSES:-1}" in
  1)
    own_port_variable=DISPATCH_E2E_PORT
    own_port="${DISPATCH_E2E_PORT:-}"
    dashboard_origin="${DISPATCH_E2E_SERVER_URL:-}"
    ;;
  2)
    if [ -z "${DISPATCH_E2E_SIGNIN:-}" ] && [ "${DISPATCH_E2E_IDENTITY:-cookie}" != iap ]; then
      : "${DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY:?DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY must give both processes of DISPATCH_E2E_PROCESSES=2 one cookie key}"
    fi
    : "${DISPATCH_E2E_NATS_URLS:?DISPATCH_E2E_NATS_URLS must name the bus (e2e/harness-bus.ts) on which both processes of DISPATCH_E2E_PROCESSES=2 tell each other of document changes}"
    : "${DISPATCH_E2E_PORT:?DISPATCH_E2E_PORT must name the round-robin proxy (e2e/round-robin-proxy.ts) both processes of DISPATCH_E2E_PROCESSES=2 serve behind}"
    if [ -n "${DISPATCH_E2E_SERVER_URL:-}" ]; then
      echo "run-server.sh: DISPATCH_E2E_SERVER_URL names one server's front door; both processes of DISPATCH_E2E_PROCESSES=2 serve the round-robin proxy's origin" >&2
      exit 2
    fi
    own_port_variable=DISPATCH_E2E_SERVER_PORT
    own_port="${DISPATCH_E2E_SERVER_PORT:-}"
    dashboard_origin="http://127.0.0.1:$DISPATCH_E2E_PORT"
    ;;
  *)
    echo "DISPATCH_E2E_PROCESSES must be 1, 2 or unset, not '$DISPATCH_E2E_PROCESSES'" >&2
    exit 1
    ;;
esac
: "${DATABASE_URL:?DATABASE_URL must name an isolated Dispatch e2e database}"
: "${FAKE_ENVOY_PORT:?FAKE_ENVOY_PORT must name the fake Envoy (e2e/fake-envoy.ts) this server reads}"
: "${FAKE_GITHUB_PORT:?FAKE_GITHUB_PORT must name the fake GitHub (e2e/fake-github.ts) this server reads}"
database_url="$DATABASE_URL"
if [ -n "${DISPATCH_E2E_PG_RELAY_PORT:-}" ]; then
  case "$DISPATCH_E2E_PG_RELAY_PORT" in
    *[!0-9]*)
      echo "run-server.sh: DISPATCH_E2E_PG_RELAY_PORT must be a port number, not '$DISPATCH_E2E_PG_RELAY_PORT'" >&2
      exit 2
      ;;
  esac
  database_url="$(RELAY_PORT="$DISPATCH_E2E_PG_RELAY_PORT" bun -e '
try {
  const { withTcpAddress } = await import(process.argv.at(-1));
  console.log(withTcpAddress(process.env.DATABASE_URL, "127.0.0.1", Number(process.env.RELAY_PORT)));
} catch (error) {
  console.error("run-server.sh: " + error.message);
  process.exit(2);
}
' "$(cd "$(dirname "$0")" && pwd)/pg-url.ts")"
fi
fake_envoy_port="$FAKE_ENVOY_PORT"
fake_github_port="$FAKE_GITHUB_PORT"
held_port="$(cd "$(dirname "$0")/../../.." && pwd)/scripts/e2e/lib/held-port.py"
if [ -n "$own_port" ] && [ -n "${DISPATCH_E2E_LISTEN_FROM:-}" ]; then
  echo "run-server.sh: set $own_port_variable or DISPATCH_E2E_LISTEN_FROM, not both" >&2
  exit 2
fi
if [ -n "$own_port" ]; then
  listen=()
  port_env=(DISPATCH_PORT="$own_port" DISPATCH_SERVER_URL="${dashboard_origin:-http://127.0.0.1:$own_port}"
    DISPATCH_GITHUB_LINK_CALLBACK_URL="${dashboard_origin:-http://127.0.0.1:$own_port}/auth/github/callback")
else
  listen=(python3 -S "$held_port" exec)
  if [ -n "${DISPATCH_E2E_LISTEN_FROM:-}" ]; then
    listen+=(--from "$DISPATCH_E2E_LISTEN_FROM")
  fi
  own_origin='http://127.0.0.1:{port}'
  listen+=(--fd-env DISPATCH_LISTEN_FD
    --env 'DISPATCH_PORT={port}' --env "DISPATCH_SERVER_URL=${dashboard_origin:-$own_origin}"
    --env "DISPATCH_GITHUB_LINK_CALLBACK_URL=${dashboard_origin:-$own_origin}/auth/github/callback" --)
  port_env=()
fi

web_dist="${DISPATCH_E2E_SERVER_WEB_DIST:-${DISPATCH_E2E_WEB_DIST:-../dispatch/web/dist}}"
dev_embedder=0
signin_secret_env=()
identity="${DISPATCH_E2E_IDENTITY:-cookie}"
iap_env=()
case "$identity" in
  cookie) ;;
  iap)
    if [ "${DISPATCH_E2E_PROCESSES:-1}" != 2 ] || [ -n "${DISPATCH_E2E_SIGNIN:-}" ]; then
      echo "run-server.sh: DISPATCH_E2E_IDENTITY=iap is a pair behind its IAP fixture proxy: it needs DISPATCH_E2E_PROCESSES=2 and no DISPATCH_E2E_SIGNIN" >&2
      exit 2
    fi
    : "${DISPATCH_E2E_IAP_SERVER_BIN:?DISPATCH_E2E_IAP_SERVER_BIN must name the test-only IAP process entry (the cmd/dispatch test binary: the Bazel-built dispatch-iap-e2e, or, in packages/envoy, go test -c -tags testhooks ./cmd/dispatch with the flags scripts/nats-server-stamp.sh prints)}"
    : "${DISPATCH_E2E_IAP_AUDIENCE:?DISPATCH_E2E_IAP_AUDIENCE must name the audience the IAP fixture proxy signs for}"
    : "${DISPATCH_E2E_SIGNING_KEY:?DISPATCH_E2E_SIGNING_KEY must give both processes of the IAP pair one signing key}"
    iap_env=(
      DISPATCH_E2E_IAP_FIXTURE_SERVE=1
      DISPATCH_E2E_IAP_KEY_SET_URL="http://127.0.0.1:$DISPATCH_E2E_PORT/_iap/keys"
      GO_TEST_WRAP=0
    )
    ;;
  *)
    echo "DISPATCH_E2E_IDENTITY must be cookie, iap or unset, not '$identity'" >&2
    exit 1
    ;;
esac
case "$identity:${DISPATCH_E2E_SIGNIN:-}" in
  iap:)
    signin_env=(DISPATCH_IAP_AUDIENCE="$DISPATCH_E2E_IAP_AUDIENCE" DISPATCH_SIGNIN_DOMAIN=example.com)
    signin_secret_env=(DISPATCH_SIGNING_KEY="$DISPATCH_E2E_SIGNING_KEY")
    ;;
  cookie:)
    signin_env=(DISPATCH_DEV_SIGNIN=1)
    if [ "${DISPATCH_E2E_EMBEDDER:-}" = "1" ]; then
      signin_env+=(DISPATCH_DEV_EMBEDDER=1)
      dev_embedder=1
    fi
    if [ -n "${DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY:-}" ]; then
      signin_secret_env+=(DISPATCH_DEV_SIGNIN_SHARED_KEY="$DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY")
    fi
    ;;
  cookie:oidc)
    : "${DISPATCH_E2E_SIGNIN_ISSUER_PORT:?DISPATCH_E2E_SIGNIN_ISSUER_PORT must name the dev OIDC issuer (e2e/run-signin-issuer.sh) DISPATCH_E2E_SIGNIN=oidc signs in at}"
    : "${DISPATCH_E2E_SIGNIN_CLIENT_ID:?DISPATCH_E2E_SIGNIN_CLIENT_ID must name the Dispatch client at the dev OIDC issuer}"
    : "${DISPATCH_E2E_SIGNIN_CLIENT_SECRET:?DISPATCH_E2E_SIGNIN_CLIENT_SECRET must give the secret of that client}"
    : "${DISPATCH_E2E_SIGNIN_GROUP:?DISPATCH_E2E_SIGNIN_GROUP must name the sign-in pool group the server admits}"
    : "${DISPATCH_E2E_SIGNING_KEY:?DISPATCH_E2E_SIGNING_KEY must give every process of DISPATCH_E2E_SIGNIN=oidc one cookie key}"
    signin_env=(
      DISPATCH_SIGNIN_ISSUER="http://127.0.0.1:$DISPATCH_E2E_SIGNIN_ISSUER_PORT"
      DISPATCH_SIGNIN_CLIENT_ID="$DISPATCH_E2E_SIGNIN_CLIENT_ID"
      DISPATCH_SIGNIN_GROUP="$DISPATCH_E2E_SIGNIN_GROUP"
    )
    signin_secret_env=(
      DISPATCH_SIGNIN_CLIENT_SECRET="$DISPATCH_E2E_SIGNIN_CLIENT_SECRET"
      DISPATCH_SIGNING_KEY="$DISPATCH_E2E_SIGNING_KEY"
    )
    ;;
  *)
    echo "DISPATCH_E2E_SIGNIN must be oidc or unset, not '$DISPATCH_E2E_SIGNIN'" >&2
    exit 1
    ;;
esac

rum_env=()
rum_application_id=''
rum_client_token=''
if [ "${DISPATCH_E2E_RUM_FIXTURE:-}" = "1" ] && [ "${DISPATCH_E2E_PROCESSES:-1}" = "2" ] && [ -z "${DISPATCH_E2E_SIGNIN:-}" ]; then
  rum_application_id=$(bun -e 'process.stdout.write(crypto.randomUUID())')
  rum_client_token="pub$(openssl rand -hex 16)"
  rum_env=(
    DISPATCH_RUM_SITE=us3.datadoghq.com
    DISPATCH_RUM_ENV=rolling-release-e2e
    DISPATCH_TEST_RUM_INTAKE_ORIGIN="$dashboard_origin"
  )
fi

broker_env=()
if [ -z "${DISPATCH_E2E_AGENT_SECRETS_URL+set}" ]; then
  : "${FAKE_BROKER_PORT:?FAKE_BROKER_PORT must name the fake secrets broker (e2e/fake-broker.ts) this server reads}"
  broker_env=(
    DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$(cd "$(dirname "$0")" && pwd)/fake-broker-account-token"
    DISPATCH_AGENT_SECRETS_URL="http://127.0.0.1:$FAKE_BROKER_PORT"
  )
elif [ -n "$DISPATCH_E2E_AGENT_SECRETS_URL" ]; then
  : "${DISPATCH_E2E_AGENT_SECRETS_ACCOUNT_TOKEN_FILE:?DISPATCH_E2E_AGENT_SECRETS_ACCOUNT_TOKEN_FILE must accompany DISPATCH_E2E_AGENT_SECRETS_URL}"
  token_file="$DISPATCH_E2E_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"
  [[ "$token_file" == /* ]] || token_file="$PWD/$token_file"
  broker_env=(
    DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$token_file"
    DISPATCH_AGENT_SECRETS_URL="$DISPATCH_E2E_AGENT_SECRETS_URL"
  )
fi

file_store_env=()
if [ -n "${DISPATCH_E2E_FILE_STORE_ENDPOINT:-}" ]; then
  : "${DISPATCH_E2E_FILE_STORE_BUCKET:?DISPATCH_E2E_FILE_STORE_BUCKET must accompany DISPATCH_E2E_FILE_STORE_ENDPOINT}"
  file_store_env=(
    DISPATCH_FILE_STORE_BUCKET="$DISPATCH_E2E_FILE_STORE_BUCKET"
    AWS_ENDPOINT_URL_S3="$DISPATCH_E2E_FILE_STORE_ENDPOINT"
    AWS_REGION=us-east-1
    AWS_ACCESS_KEY_ID=e2e
    AWS_SECRET_ACCESS_KEY=e2e
    AWS_EC2_METADATA_DISABLED=true
  )
fi

fake_embedder=0
fake_embedder_env=()
if [ "${DISPATCH_E2E_EMBEDDER:-}" = "fake" ]; then
  : "${FAKE_EMBEDDER_PORT:?FAKE_EMBEDDER_PORT must name the fake embedder (e2e/fake-embedder.ts) that DISPATCH_E2E_EMBEDDER=fake embeds at}"
  fake_embedder=1
  fake_embedder_env=(
    AWS_ENDPOINT_URL_BEDROCK_RUNTIME="http://127.0.0.1:$FAKE_EMBEDDER_PORT"
    AWS_REGION=us-east-1
    AWS_ACCESS_KEY_ID=e2e
    AWS_SECRET_ACCESS_KEY=e2e
    AWS_EC2_METADATA_DISABLED=true
  )
fi

model_env=()
generated_model_env=()
if [ -n "${DISPATCH_REWRITE_DEFINE_MODEL_KIND:-}" ]; then
  mapfile -t model_names < <(compgen -e DISPATCH_REWRITE_DEFINE_MODEL_)
  for name in "${model_names[@]}"; do
    value="${!name}"
    if [ "$name" = DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE ] && [ -n "$value" ] && [[ "$value" != /* ]]; then
      value="$PWD/$value"
    fi
    model_env+=("$name=$value")
  done
elif [[ -n "${FAKE_MODEL_PORT:-}" && "${DISPATCH_E2E_MODELS:-}" != real ]]; then
  generated_model_env=(
    DISPATCH_TEST_MODEL_URL="http://127.0.0.1:$FAKE_MODEL_PORT"
    DISPATCH_REWRITE_DEFINE_MODEL_KIND=anthropic
    DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT=stand-in-rewrite-define
    DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE=1000000
    DISPATCH_TEST_DEFINE_BOUND="${DISPATCH_TEST_DEFINE_BOUND:-150s}"
  )
fi

case "${DISPATCH_E2E_MODELS:-}" in
  "") ;;
  fake)
    : "${FAKE_MODEL_PORT:?fake command bar needs the stand-in model}"
    generated_model_env+=(
      DISPATCH_TEST_MODEL_URL="http://127.0.0.1:$FAKE_MODEL_PORT"
      DISPATCH_COMMAND_BAR_MODEL_KIND=anthropic
      DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT=stand-in-command-bar
      DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE=1000000
    )
    ;;
  real)
    : "${DISPATCH_COMMAND_BAR_MODEL_KIND:?real command bar needs a model kind}"
    : "${DISPATCH_COMMAND_BAR_MODEL_ENDPOINT:?real command bar needs a model endpoint}"
    : "${DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT:?real command bar needs a model deployment}"
    : "${DISPATCH_COMMAND_BAR_MODEL_KEY_FILE:?real command bar needs a model key file}"
    : "${DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE:?real command bar needs a token quota}"
    mapfile -t model_names < <(compgen -e DISPATCH_COMMAND_BAR_MODEL_)
    for name in "${model_names[@]}"; do
      value="${!name}"
      if [ "$name" = DISPATCH_COMMAND_BAR_MODEL_KEY_FILE ] && [[ "$value" != /* ]]; then
        value="$PWD/$value"
      fi
      model_env+=("$name=$value")
    done
    ;;
  *) printf 'DISPATCH_E2E_MODELS must be fake, real, or unset\n' >&2; exit 2 ;;
esac

decision_env=()
case "${DISPATCH_E2E_DECISIONS:-}" in
  fake)
    : "${FAKE_DECIDER_PORT:?FAKE_DECIDER_PORT must name the stand-in decision model (e2e/fake-decider.ts) that DISPATCH_E2E_DECISIONS=fake decides with}"
    decider_dir="$(bun -e '
const { fakeDeciderFiles } = await import(process.argv.at(-1));
console.log(fakeDeciderFiles(Number(process.env.FAKE_DECIDER_PORT)).dir);
' "$(cd "$(dirname "$0")" && pwd)/harness-decisions.ts")"
    decision_env=(
      DISPATCH_DECISION_MODEL=jev-latest
      DISPATCH_DECISION_MODEL_ENDPOINT="https://127.0.0.1:$FAKE_DECIDER_PORT"
      DISPATCH_DECISION_MODEL_TOKEN_FILE="$decider_dir/token"
      SSL_CERT_FILE="$decider_dir/cert.pem"
    )
    ;;
  real)
    : "${DISPATCH_DECISION_MODEL:?real decisions need a decision model}"
    : "${DISPATCH_DECISION_MODEL_ENDPOINT:?real decisions need a decision model endpoint}"
    : "${DISPATCH_DECISION_MODEL_TOKEN_FILE:?real decisions need a decision model token file}"
    [[ "$DISPATCH_DECISION_MODEL_TOKEN_FILE" == /* ]] ||
      DISPATCH_DECISION_MODEL_TOKEN_FILE="$PWD/$DISPATCH_DECISION_MODEL_TOKEN_FILE"
    decision_env=(
      DISPATCH_DECISION_MODEL="$DISPATCH_DECISION_MODEL"
      DISPATCH_DECISION_MODEL_ENDPOINT="$DISPATCH_DECISION_MODEL_ENDPOINT"
      DISPATCH_DECISION_MODEL_TOKEN_FILE="$DISPATCH_DECISION_MODEL_TOKEN_FILE"
    )
    ;;
  '') ;;
  *) printf 'DISPATCH_E2E_DECISIONS must be fake, real, or unset\n' >&2; exit 2 ;;
esac

server_variable=DISPATCH_E2E_SERVER_BIN
server_bin="${DISPATCH_E2E_SERVER_BIN:-}"
if [ "$identity" = iap ]; then
  server_variable=DISPATCH_E2E_IAP_SERVER_BIN
  server_bin="$DISPATCH_E2E_IAP_SERVER_BIN"
fi
if [ -n "$server_bin" ]; then
  [[ "$server_bin" == /* ]] || server_bin="$PWD/$server_bin"
  if [ ! -x "$server_bin" ]; then
    echo "run-server.sh: $server_variable=$server_bin is not an executable file" >&2
    exit 2
  fi
fi

migrate_step="${DISPATCH_E2E_MIGRATE_STEP:-}"
covered_migrations_build="${DISPATCH_E2E_COVERED_MIGRATIONS_BUILD:-}"

spec_roots="${DISPATCH_E2E_SPEC_ROOTS-STE-1}"

settle_delay="${DISPATCH_TEST_SETTLE_DELAY:-250ms}"

mark_wait="${DISPATCH_TEST_MARK_WAIT:-250ms}"
unrecorded_mark_ttl="${DISPATCH_TEST_UNRECORDED_MARK_TTL:-4s}"

listener_takeover_window="${DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW:-500ms}"

pool_idle="${DISPATCH_TEST_POOL_IDLE-15s}"

pool_budget="${DISPATCH_TEST_POOL_BUDGET-38}"

delivery_reconcile_env=()
if [ -n "${DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL:-}" ]; then
  delivery_reconcile_env=(DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL="$DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL")
fi
if [ -n "${DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY:-}" ]; then
  delivery_reconcile_env+=(DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY="$DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY")
fi
if [ -n "${DISPATCH_TEST_DELIVERY_SHORT_HOLDS:-}" ]; then
  delivery_reconcile_env+=(DISPATCH_TEST_DELIVERY_SHORT_HOLDS="$DISPATCH_TEST_DELIVERY_SHORT_HOLDS")
fi

block_index_wake_env=()
if [ -n "${DISPATCH_TEST_BLOCK_INDEX_WAKE:-}" ]; then
  block_index_wake_env=(DISPATCH_TEST_BLOCK_INDEX_WAKE="$DISPATCH_TEST_BLOCK_INDEX_WAKE")
fi

process_heartbeat_env=()
if [ -n "${DISPATCH_TEST_PROCESS_HEARTBEAT:-}" ]; then
  process_heartbeat_env=(DISPATCH_TEST_PROCESS_HEARTBEAT="$DISPATCH_TEST_PROCESS_HEARTBEAT")
fi

parent_status_rule_env=()
if [ -n "${DISPATCH_PARENT_STATUS_RULE_PROJECTS+set}" ]; then
  parent_status_rule_env=(DISPATCH_PARENT_STATUS_RULE_PROJECTS="$DISPATCH_PARENT_STATUS_RULE_PROJECTS")
fi

served_origins_env=()
for name in DISPATCH_SERVED_ORIGINS DISPATCH_FORMER_ORIGINS; do
  if [ -n "${!name+set}" ]; then
    served_origins_env+=("$name=${!name}")
  fi
done

github_link_env=(DISPATCH_GITHUB_WEB_ORIGIN="http://localhost:$fake_github_port")
github_link_secret_env=()
if [ -n "${DISPATCH_E2E_GITHUB_LINK_CLIENT_SECRET:-}" ]; then
  github_link_secret_env=(DISPATCH_GITHUB_LINK_CLIENT_SECRET="$DISPATCH_E2E_GITHUB_LINK_CLIENT_SECRET")
fi
if [ "${#served_origins_env[@]}" -eq 0 ] && [ "${DISPATCH_E2E_PROCESSES:-1}" = 2 ] &&
  { [ "${DISPATCH_E2E_SIGNIN:-}" = oidc ] || [ "$identity" = iap ]; }; then
  served_origins_env=(DISPATCH_SERVED_ORIGINS="http://localhost:$DISPATCH_E2E_PORT")
fi
server_log=""
if [ -n "${DISPATCH_E2E_SERVER_LOG_DIR:-}" ]; then
  server_log="$DISPATCH_E2E_SERVER_LOG_DIR/dispatch-${DISPATCH_E2E_PROCESS_NAME:-server}.log"
fi

if [ "$dev_embedder" = "1" ] || [ "$fake_embedder" = "1" ]; then
  embedder_off="${DISPATCH_TEST_EMBEDDER_OFF:-0}"
else
  embedder_off="${DISPATCH_TEST_EMBEDDER_OFF:-1}"
fi

stacks="${DISPATCH_E2E_STACK_COUNT:-1}"
cpu_budget="${DISPATCH_E2E_CPU_BUDGET:-}"
if [[ -n "$cpu_budget" && ! "$cpu_budget" =~ ^[1-9][0-9]*$ ]]; then
  echo "run-server.sh: DISPATCH_E2E_CPU_BUDGET must be a positive CPU reservation" >&2
  exit 2
fi
gomaxprocs_env=()
if [[ "$stacks" -gt 1 || -n "$cpu_budget" ]]; then
  available=$(nproc)
  if [[ -n "$cpu_budget" ]] && (( cpu_budget < available )); then
    available=$cpu_budget
  fi
  gomaxprocs=$(( available / stacks ))
  [ "$gomaxprocs" -ge 1 ] || gomaxprocs=1
  gomaxprocs_env=(GOMAXPROCS="$gomaxprocs")
fi

nats_urls="${DISPATCH_E2E_NATS_URLS:-}"
if [ -n "$nats_urls" ]; then
  nats_env=(NATS_URLS="$nats_urls" ENVOY_MACHINE_ID=dispatch-local)
else
  nats_env=(DISPATCH_NATS_DISABLED=1)
fi

push_key="${DISPATCH_E2E_PUSH_VAPID_KEY:-}"
push_origins="${DISPATCH_E2E_PUSH_ENDPOINT_ORIGINS:-}"
hooks_reset="${DISPATCH_E2E_NO_TEST_HOOKS-}"
roles_env=()
if [ -n "${DISPATCH_E2E_SERVER_ROLES:-}" ]; then
  roles_env=(DISPATCH_ROLES="$DISPATCH_E2E_SERVER_ROLES")
fi

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_*) unset "$name" ;;
  esac
done

app_pem="$(openssl genrsa 2048 2>/dev/null)"

envoy_dir="$(cd "$(dirname "$0")/../../envoy" && pwd -P)"
if [ -z "$server_bin" ]; then
  (cd "$envoy_dir" && flock ./.dispatch-e2e.lock go build -tags testhooks -o ./dispatch-e2e ./cmd/dispatch)
  server_bin=$envoy_dir/dispatch-e2e
fi
probed=0
listed_names=''
if [ "$identity" != iap ]; then
  probe_exit=0
  listed_settings=$(env -i "$server_bin" settings 2>&1) || probe_exit=$?
  if [ "$probe_exit" -eq 0 ]; then
    probed=1
    listed_names=$(printf '%s\n' "$listed_settings" | { grep -o '"DISPATCH_TEST_[A-Z0-9_]*"' || [[ $? == 1 ]]; })
  elif [ "$probe_exit" -ne 2 ] ||
    [[ $listed_settings != 'envoy-dispatch: unknown subcommand "settings"; the subcommands are '*', and envoy-dispatch with no argument serves' ]]; then
    printf 'run-server.sh: %s settings failed (exit %s): %s\n' "$server_bin" "$probe_exit" "$listed_settings" >&2
    exit 2
  fi
fi
listed() { [ "$probed" = 0 ] || [[ $listed_names == *"\"$1\""* ]]; }
if [ "$hooks_reset" = 0 ] && [ "$probed" = 1 ] && [ -z "$listed_names" ]; then
  printf 'run-server.sh: %s lists no test-hook settings; set DISPATCH_E2E_NO_TEST_HOOKS=1 so managed resets stop and restart it instead of calling quiesce\n' "$server_bin" >&2
  exit 2
fi
if ! listed DISPATCH_TEST_EMBEDDER_OFF && [ "$dev_embedder" != 1 ] && [ "$fake_embedder" != 1 ]; then
  printf 'run-server.sh: %s cannot disable its embedder; use DISPATCH_E2E_EMBEDDER=1 with dev sign-in, or DISPATCH_E2E_EMBEDDER=fake with FAKE_EMBEDDER_PORT, before serving\n' "$server_bin" >&2
  exit 2
fi
without_group() {
  local what=$1
  shift
  [ "$#" -eq 0 ] || printf 'run-server.sh: the server lists no setting for %s, so it is started without: %s\n' "$what" "${*%%=*}" >&2
}
if ! listed DISPATCH_TEST_RUM_INTAKE_ORIGIN; then
  without_group 'the RUM fixture' "${rum_env[@]}"
  rum_env=()
  rum_application_id=''
fi
if ! listed DISPATCH_TEST_MODEL_URL; then
  without_group 'the fake model' "${generated_model_env[@]}"
  generated_model_env=()
fi
only_listed=()
if [ "$probed" = 1 ]; then
  # shellcheck disable=SC2016 # the child bash expands these after env sets the final environment
  only_listed=(bash -c 'left_out=()
  for name in $(compgen -e); do
    [[ $name != DISPATCH_TEST_* || $1 == *"\"$name\""* ]] || { left_out+=("$name"); unset "$name"; }
  done
  [ "${#left_out[@]}" -eq 0 ] || printf "run-server.sh: the server lists no such setting, so it is started without: %s\n" "${left_out[*]}" >&2
  shift
  exec "$@"' only-listed "$listed_names")
fi

migrate_env=()
if [ "$migrate_step" = "1" ]; then
  if ! (
    cd "$envoy_dir" &&
      env -i "$server_bin" migrate --help >/dev/null
  ); then
    echo "run-server.sh: the mixed-build candidate does not support migrate" >&2
    exit 1
  fi
  if [ -n "$covered_migrations_build" ]; then
    DISPATCH_E2E_MIGRATION_CWD="$envoy_dir" \
      bash "$run_server_dir/migrate-database.sh" \
        "$covered_migrations_build/envoy-dispatch" "$database_url" "$covered_migrations_build/web"
  fi
  DISPATCH_E2E_MIGRATION_CWD="$envoy_dir" \
    bash "$run_server_dir/migrate-database.sh" \
      "$server_bin" "$database_url" "$web_dist" "${parent_status_rule_env[@]}"
  migrate_env=(DISPATCH_MIGRATE_STEP=on)
fi
cd "$envoy_dir"

export DATABASE_URL="$database_url" DISPATCH_APP_PEM_B64="$app_pem"
[ "${#signin_secret_env[@]}" -eq 0 ] || export "${signin_secret_env[@]}"
[ "${#github_link_secret_env[@]}" -eq 0 ] || export "${github_link_secret_env[@]}"
if [ -n "$push_key" ]; then
  export DISPATCH_PUSH_VAPID_KEY="$push_key"
  export DISPATCH_PUSH_ENDPOINT_ORIGINS="$push_origins"
fi
if [ -n "$rum_application_id" ]; then
  export DISPATCH_RUM_APPLICATION_ID="$rum_application_id"
  export DISPATCH_RUM_CLIENT_TOKEN="$rum_client_token"
fi
if [ -n "$server_log" ]; then
  exec 2> >(tee -a "$server_log" >&2)
fi
exec "${listen[@]}" env \
  "${broker_env[@]}" \
  "${file_store_env[@]}" \
  "${fake_embedder_env[@]}" \
  "${model_env[@]}" \
  "${decision_env[@]}" \
  "${generated_model_env[@]}" \
  "${signin_env[@]}" \
  "${rum_env[@]}" \
  DISPATCH_AGENT_TOKEN=e2e-token \
  DISPATCH_APP_CLIENT_ID=Iv1.e2efake \
  DISPATCH_GITHUB_API_BASE="http://127.0.0.1:$fake_github_port" \
  "${github_link_env[@]}" \
  "${iap_env[@]}" \
  DISPATCH_IDENTITY="$identity" \
  DISPATCH_INSECURE_COOKIE=1 \
  DISPATCH_LISTEN_HOST=127.0.0.1 \
  "${nats_env[@]}" \
  "${port_env[@]}" \
  "${delivery_reconcile_env[@]}" \
  "${block_index_wake_env[@]}" \
  "${process_heartbeat_env[@]}" \
  "${parent_status_rule_env[@]}" \
  "${served_origins_env[@]}" \
  "${migrate_env[@]}" \
  "${roles_env[@]}" \
  DISPATCH_SPEC_ROOTS="$spec_roots" \
  DISPATCH_TEST_EMBEDDER_OFF="$embedder_off" \
  DISPATCH_TEST_HOOKS=1 \
  DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW="$listener_takeover_window" \
  DISPATCH_TEST_MARK_WAIT="$mark_wait" \
  DISPATCH_TEST_POOL_IDLE="$pool_idle" \
  DISPATCH_TEST_POOL_BUDGET="$pool_budget" \
  DISPATCH_TEST_ROSTER_UNCACHED=1 \
  DISPATCH_TEST_SETTLE_DELAY="$settle_delay" \
  DISPATCH_TEST_UNRECORDED_MARK_TTL="$unrecorded_mark_ttl" \
  DISPATCH_WEB_DIST="$web_dist" \
  ENVOY_URL="http://127.0.0.1:$fake_envoy_port" \
  ENVOY_ACCOUNT_TOKEN_FILE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fake-listener-account-token" \
  "${gomaxprocs_env[@]}" \
  HOME=/nonexistent \
  XDG_CACHE_HOME=/nonexistent \
  XDG_CONFIG_HOME=/nonexistent \
  XDG_DATA_HOME=/nonexistent \
  "${only_listed[@]}" \
  "$server_bin"
