# shellcheck shell=bash disable=SC2034,SC2154 # the sourcing script sets what these read and reads what they set

start_nats() {
  nats_starts=$((nats_starts + 1))
  local nats_log="${run_dir}/nats-${nats_starts}.log"
  : >"$nats_log"
  setsid "$natsd_binary" -a "$nats_host" -p "$nats_port" -store_dir "$nats_store_dir" >"$nats_log" 2>&1 &
  nats_pid=$!
  local deadline=$((SECONDS + 60)) banner address
  while ((SECONDS < deadline)); do
    if ! kill -0 "$nats_pid" 2>/dev/null; then
      say "ERR: the NATS server this script started ended before it was ready"
      cat "$nats_log" >&2
      return 1
    fi
    if grep -q 'Server is ready' "$nats_log"; then
      address="$(sed -n 's/.*Listening for client connections on \([^ ]*:[0-9][0-9]*\)$/\1/p' "$nats_log" | head -n1)"
      if [[ "${address%:*}" != "$nats_host" ]]; then
        say "ERR: NATS reported host ${address%:*}, not ${nats_host} claimed for this run"
        return 1
      fi
      banner="$(curl -s --max-time 1 "telnet://${address}" </dev/null 2>/dev/null || true)"
      if [[ "$banner" == 'INFO '* ]]; then
        if [[ -z "$nats_url" ]]; then
          nats_url="nats://${address}"
        elif [[ "nats://${address}" != "$nats_url" ]]; then
          say "ERR: NATS came back on ${address}, not ${nats_url#nats://} its clients were told"
          return 1
        fi
        return 0
      fi
    fi
    sleep 0.25
  done
  say "ERR: NATS did not accept connections on ${nats_host}:${nats_port} within 60 seconds"
  return 1
}

stop_nats() {
  if [[ -n "$nats_pid" ]] && kill -0 "$nats_pid" 2>/dev/null; then
    kill -CONT "$nats_pid" 2>/dev/null || true
    kill "$nats_pid" 2>/dev/null || true
    wait "$nats_pid" 2>/dev/null || true
  fi
  nats_pid=""
}

start_listener() {
  listener_log="${run_dir}/listener.log"
  touch "$listener_log"
  listener_start_offset="$(stat -c %s "$listener_log")"
  env PORT="$listener_port" \
    ENVOY_MACHINE_ID=e2e-refill \
    NATS_URLS="$nats_url" \
    "$@" \
    setsid "$listener_binary" >>"$listener_log" 2>&1 &
  listener_pid=$!
}

stop_listener() {
  if [[ -n "$listener_pid" ]] && kill -0 "$listener_pid" 2>/dev/null; then
    kill -CONT "$listener_pid" 2>/dev/null || true
    kill "$listener_pid" 2>/dev/null || true
    local waited=0
    while kill -0 "$listener_pid" 2>/dev/null && ((waited < 160)); do
      sleep 0.25
      waited=$((waited + 1))
    done
    kill -KILL "$listener_pid" 2>/dev/null || true
    wait "$listener_pid" 2>/dev/null || true
  fi
  listener_pid=""
}

cleanup_rig() {
  local rc=$1 pid
  shift
  trap - EXIT INT TERM
  set +e
  for pid in "$@"; do
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
      kill -CONT "$pid" 2>/dev/null
      kill "$pid" 2>/dev/null
      wait "$pid" 2>/dev/null
    fi
  done
  rm -rf "$nats_store_dir"
  release_nats_host
  exit "$rc"
}
