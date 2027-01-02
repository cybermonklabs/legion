#!/usr/bin/env bash


















set -euo pipefail



# shellcheck source-path=SCRIPTDIR source=../../../../../scripts/e2e/lib/subreaper.sh
. "$(dirname "$0")/../../../../../scripts/e2e/lib/subreaper.sh"
unset NATS_NKEY_SEED NATS_NKEY_SEED_FILE NATS_DAEMON_NKEY_SEED NATS_DAEMON_NKEY_SEED_FILE

check=setup
note() { echo "   $*"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }
for tool in go docker jq curl python3 tmux bun mise jj asciinema; do command -v "$tool" >/dev/null || fail "$tool is required"; done



real_gh() {
  local dir gh first
  if [ -n "${LEGION_GH_PATH:-}" ]; then
    [[ $LEGION_GH_PATH == /* ]] || fail "LEGION_GH_PATH $LEGION_GH_PATH is not an absolute path"
    if [ ! -f "$LEGION_GH_PATH" ] || [ ! -x "$LEGION_GH_PATH" ]; then
      fail "LEGION_GH_PATH $LEGION_GH_PATH is not an executable file"
    fi
    printf '%s\n' "$LEGION_GH_PATH"
    return
  fi
  local IFS=:
  for dir in $PATH; do
    [[ $dir == /* ]] || continue
    gh=$dir/gh
    if [ ! -f "$gh" ] || [ ! -x "$gh" ]; then continue; fi
    first=
    IFS= read -r -n 2 first <"$gh" || true
    [ "$first" != '#!' ] ||
      fail "the first gh on PATH, $gh, is a script, not the real gh, which legion controller start refuses: set LEGION_GH_PATH to the real gh's install path (mise which gh)"
    printf '%s\n' "$gh"
    return
  done
  fail "gh is not on PATH: legion controller start's gh wrapper runs it; install gh or set LEGION_GH_PATH"
}
legion_gh_path=$(real_gh)

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../../../../.." && pwd)
casts=("$@")
[ ${#casts[@]} -gt 0 ] || casts=(state controller)
for cast in "${casts[@]}"; do
  case $cast in state | controller) ;; *) echo "unknown cast $cast: state or controller" >&2 && exit 2 ;; esac
done

work=$(mktemp -d /tmp/legion-docs-casts.XXXXXX)
evidence=$(mktemp -d /tmp/legion-docs-casts-evidence.XXXXXX)
mkdir -p "$evidence/logs" "$work/bin" "$work/xdg" "$work/tmux"







export LEGION_E2E_RUN=$work
timeout_hook=
pg_container=legion-docs-casts-pg-$$
nats_container=legion-docs-casts-nats-$$
daemon_pid=
daemon_keeper_pid=
listener_pid=
model_pid=
daemon_port=
envoy_port=
model_port=
# shellcheck source-path=SCRIPTDIR source=../../../../../scripts/e2e/lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=../../../../../scripts/e2e/lib/omp-home.sh
. "$root/scripts/e2e/lib/omp-home.sh"
# shellcheck source-path=SCRIPTDIR source=../../../../../packages/envoy/scripts/lib/nats-host.sh
. "$root/packages/envoy/scripts/lib/nats-host.sh"


cleanup() {
  local status=$? swept=0
  set +e
  TMUX_TMPDIR=$work/tmux tmux -L cast kill-server >/dev/null 2>&1
  stop_pid "$daemon_pid"
  TMUX_TMPDIR=$work/tmux tmux -L legion-shop kill-server >/dev/null 2>&1
  stop_pid "${daemon_needs_pid:-}"
  stop_pid "$listener_pid"
  stop_pid "$model_pid"
  stop_pid "$daemon_keeper_pid"


  stop_marked_processes "$work" || {
    swept=$?
    echo "FAIL process-sweep: stop_marked_processes exited $swept, so a process of the run may still be running" >&2
  }
  docker rm -f "$pg_container" "$nats_container" >/dev/null 2>&1
  release_nats_host
  rm -rf "$work"
  echo "evidence: $evidence (logs/daemon.log, logs/listener.log, logs/model.log)"
  [ "$swept" = 0 ] || exit "$((status == 0 ? 1 : status))"
  return 0
}
trap cleanup EXIT
trap 'echo "FAIL $check: line $LINENO exited $?: $BASH_COMMAND" >&2' ERR
trap 'exit 130' INT
trap 'exit 143' TERM

check=build
omp_home=$work/home
make_omp_home "$omp_home"
operator=$omp_home/shop
mkdir -p "$operator"
export XDG_STATE_HOME=$work/xdg TMUX_TMPDIR=$work/tmux
pin=$(<"$root/.omp-pin")
mise where "$pin" >/dev/null 2>&1 || mise install "$pin" >&2


printf '#!/bin/sh\nexec %q "$@"\n' "$(mise where "$pin")/bin/omp" >"$work/bin/omp"
chmod +x "$work/bin/omp"
(cd "$root/packages/daemon" && nice -n 19 go build -o "$work/bin/legion" ./cmd/legion)
(cd "$root/packages/daemon" && nice -n 19 go build -o "$work/bin/legiond" ./cmd/legiond)
(cd "$root/packages/daemon" && nice -n 19 go build -o "$work/daemonneeds" ./internal/daemonneeds/cmd/daemonneeds)
(cd "$root/packages/envoy" && nice -n 19 go build -o "$work/envoy-listener" ./cmd/listener &&
  nice -n 19 go build $(scripts/nats-server-stamp.sh) -o "$work/fixturebuckets" ./internal/testnats/cmd/fixturebuckets)




keep_port daemon_keeper daemon_port

check=services
docker run -d --name "$pg_container" --cpus 0.5 --memory 2g --shm-size 1g --mount type=tmpfs,destination=/var/lib/postgresql \
  -e POSTGRES_USER=legion -e POSTGRES_PASSWORD=legion -e POSTGRES_DB=legion -p 127.0.0.1::5432 mirror.gcr.io/library/postgres@sha256:979bccfde35445db618c65107d27d08c6c21339d8dc3ad4c830c6633947be0e4 >/dev/null
pg_port=$(docker port "$pg_container" 5432/tcp | head -1 | sed 's/.*://')
until_true 60 "Postgres" docker exec "$pg_container" pg_isready -h 127.0.0.1 -U legion -d legion
# shellcheck source-path=SCRIPTDIR source=../../../../../scripts/e2e/lib/nats-image.sh
. "$root/scripts/e2e/lib/nats-image.sh"
claim_nats_host "$work" || fail "no loopback address could be claimed for NATS (above)"
docker run -d --name "$nats_container" --cpus 0.5 --memory 512m -p "$nats_host::4222" "$nats_image" -js >/dev/null
until_true 90 "NATS" sh -c "docker logs '$nats_container' 2>&1 | grep -q 'Server is ready'"
nats_url="nats://$nats_host:$(docker port "$nats_container" 4222/tcp | head -1 | sed 's/.*://')"


provision_fixture_buckets "$work/fixturebuckets" "$nats_url"
(umask 077 && head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$operator/envoy-token")
(umask 077 && head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$operator/operator-token")
ENVOY_API_TOKEN="$(cat "$operator/envoy-token")" ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID=example-host-legion NATS_URLS=$nats_url \
  start_held listener envoy_port ENVOY_LISTEN_FD --env 'PORT={port}' -- "$work/envoy-listener"

envoy_up() {
  printf 'Authorization: Bearer %s' "$(cat "$operator/envoy-token")" |
    curl -fsS -H @- "http://127.0.0.1:$envoy_port/v1/sessions"
}
until_true 60 "the Envoy listener" envoy_up
daemon_needs_serve "$work/daemonneeds" "$work/needs" -nats "$nats_url" \
  -envoy "http://127.0.0.1:$envoy_port" -envoy-token-file "$operator/envoy-token" SHOP
start_process model bun -e \
  "const s = Bun.serve({ hostname: '127.0.0.1', port: 0, idleTimeout: 0, fetch: () => new Promise(() => {}) }); console.log('model listening port=' + s.port)"
await_start model "$model_pid" 30 "the example model listener to report its port" report_port "$evidence/logs/model.log" 'model listening port='
model_port=$(report_port "$evidence/logs/model.log" 'model listening port=')

check=plugin
(cd "$root" && nice -n 19 bun install --frozen-lockfile >/dev/null)
profile=legion-docs-casts-$$
bash "$root/scripts/e2e/lib/install-plugin-profile.sh" --package pi-envoy --profile "$profile" --home "$omp_home" --dest "$work/pi-envoy" >/dev/null
bash "$root/scripts/e2e/lib/install-plugin-profile.sh" --package pi-legion --profile "$profile" --home "$omp_home" --dest "$work/pi-legion" >/dev/null
agent_dir=$omp_home/.omp/profiles/$profile/agent
mkdir -p "$agent_dir"
cat >"$agent_dir/models.yml" <<EOF
providers:
  example:
    baseUrl: http://127.0.0.1:$model_port
    auth: apiKey
    api: anthropic-messages
    apiKey: example-key
    models:
      - id: example-model
        name: example-model
EOF


cat >"$agent_dir/config.yml" <<'EOF'
modelRoles:
  default: example/example-model
  review: example/example-model
  oracle: example/example-model
  deep: example/example-model
setupVersion: 2
startup:
  quiet: true
  setupWizard: false
  checkUpdate: false
  changelogMode: hidden
marketplace:
  autoUpdate: "off"
EOF

cat >"$operator/legion.yaml" <<EOF
project: SHOP
port: $daemon_port
postgres_dsn: postgres://legion:legion@127.0.0.1:$pg_port/legion?sslmode=disable
state_dir: $work/state
operator_token_file: ./operator-token
envoy_url: http://127.0.0.1:$envoy_port
envoy_token_file: ./envoy-token
probe_interval_seconds: 5
runtime:
  tmux:
    pane_env:
      LEGION_E2E_RUN: "$work"
      XDG_CONFIG_HOME: "$work/state/home/.config"
      XDG_CACHE_HOME: "$work/state/home/.cache"
      XDG_DATA_HOME: "$work/state/home/.local/share"
      XDG_STATE_HOME: "$work/state/home/.local/state"
EOF
cat "$work/needs/SHOP.yaml" >>"$operator/legion.yaml"
cat >"$operator/controller.yaml" <<EOF
project: SHOP
daemon_url: http://127.0.0.1:$daemon_port
operator_token_file: ./operator-token
envoy_url: http://127.0.0.1:$envoy_port
envoy_token_file: ./envoy-token
nats_urls: [$nats_url]
state_dir: ./controller-state
EOF






run_env=("HOME=$omp_home" "OMP_PROFILE=$profile" "TERM=xterm-256color"
  "LANG=C.UTF-8" "XDG_STATE_HOME=$work/xdg" "TMUX_TMPDIR=$work/tmux" "XDG_CONFIG_HOME=$XDG_CONFIG_HOME"
  "MISE_DATA_DIR=$MISE_DATA_DIR" "JJ_CONFIG=$JJ_CONFIG" "LEGION_OMP_PATH=$work/bin/omp"
  "LEGION_GH_PATH=$legion_gh_path" "LEGION_E2E_RUN=$work")
shell_env=(env -i "PATH=$work/bin:$PATH" "${run_env[@]}")
daemon_env=(env -i "PATH=$(legion_path "$work/state" "$work/bin:$PATH")" "${run_env[@]}" "${daemon_needs_environment[@]}")
legion() { (cd "$operator" && "${shell_env[@]}" "$work/bin/legion" "$@"); }

check=daemon




start_kept daemon daemon_keeper LEGION_LISTEN_FD -- \
  env -C "$operator" "${daemon_env[@]}" LEGION_LISTEN_FD=3 "$work/bin/legion" start --config legion.yaml

exec 3>&2
daemon_up() {
  kill -0 "$daemon_pid" 2>/dev/null || fail "the daemon exited: $(tail -3 "$evidence/logs/daemon.log")" 2>&3
  curl -fs --max-time 5 "http://127.0.0.1:$daemon_port/healthz"
}
until_true 180 "the daemon to answer /healthz" daemon_up

check=architect
legion claims spawn --config legion.yaml --operator-token-file operator-token \
  --tree SHOP-2 --issue SHOP-2 --role architect >/dev/null
until_true 240 "the SHOP-2 architect to be ready" sh -c \
  "cd '$operator' && '$work/bin/legion' claims list --json --config legion.yaml --operator-token-file operator-token | jq -e '.claims[] | select(.issue == \"SHOP-2\" and .state == \"running\")'"

cast_tmux() { tmux -L cast -f /dev/null "$@"; }
type_keys() {
  local pane=$1 text=$2 i
  for ((i = 0; i < ${#text}; i++)); do
    cast_tmux send-keys -t "$pane" -l -- "${text:i:1}"
    sleep 0.035
  done
  sleep 0.3
  cast_tmux send-keys -t "$pane" Enter
}
settle() {
  local pane=$1 before after
  for _ in $(seq 1 120); do
    before=$(cast_tmux capture-pane -p -t "$pane")
    sleep 0.5
    after=$(cast_tmux capture-pane -p -t "$pane")
    if [ "$before" = "$after" ] && [ "$(printf '%s\n' "$after" | sed '/^$/d' | tail -1)" = '$' ]; then return 0; fi
  done
  fail "pane $pane never settled at its prompt"
}


record() {
  local name=$1
  rm -f "$work/$name.cast"
  cast_tmux new-session -d -s "rec-$name" -x 100 -y 28 \
    "asciinema rec -q --cols 100 --rows 28 -c 'tmux -L cast -f /dev/null attach -t $name' '$work/$name.cast'"
  until_true 15 "asciinema to attach $name" sh -c "tmux -L cast list-clients -t '$name' | grep -q ."
  sleep 1
}
stop_recording() {
  local name=$1
  sleep "${2:-2}"
  cast_tmux detach-client -s "$name"
  until_true 15 "asciinema to write $name.cast" sh -c "! tmux -L cast has-session -t 'rec-$name' 2>/dev/null"
  [ -s "$work/$name.cast" ] || fail "asciinema wrote no $name.cast"
  cp "$work/$name.cast" "$here/$name.cast"
  note "wrote $here/$name.cast ($(wc -l <"$here/$name.cast") lines)"
}
new_shell() {
  cast_tmux new-session -d -s "$1" -x 100 -y 28 -c "$operator" \
    "${shell_env[*]} PS1='\$ ' bash --noprofile --norc"
  cast_tmux set -g status off
  cast_tmux set -g pane-border-style fg=colour240
  cast_tmux set -g pane-active-border-style fg=colour240
}

for cast in "${casts[@]}"; do
  case $cast in
  state)
    check=record-state
    new_shell state
    settle state
    record state
    type_keys state "legion status SHOP"
    settle state
    sleep 0.8
    type_keys state "legion state --config legion.yaml"
    settle state
    sleep 1.2
    type_keys state "legion state --config legion.yaml --json | jq '.issues[\"SHOP-2\"].architect'"
    settle state
    sleep 1.2
    type_keys state "legion claims list --config legion.yaml --operator-token-file operator-token"
    settle state
    stop_recording state 2.5
    ;;
  controller)
    check=record-controller
    new_shell controller
    cast_tmux split-window -v -l 8 -t controller -c "$operator" "${shell_env[*]} PS1='\$ ' bash --noprofile --norc"
    cast_tmux select-pane -t controller.0
    settle controller.0
    settle controller.1
    record controller
    type_keys controller.0 "legion controller start --config controller.yaml"
    until_true 180 "the controller to register" sh -c \
      "cd '$operator' && '$work/bin/legion' state --json --config legion.yaml | jq -e '.controllerLocator.sessionId != null'"
    sleep 2
    cast_tmux select-pane -t controller.1
    type_keys controller.1 "legion state --config legion.yaml --json | jq .controllerLocator"
    settle controller.1
    stop_recording controller 3
    ;;
  esac
done
echo "recorded: ${casts[*]}"
