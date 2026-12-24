#!/usr/bin/env bash
# Run from packages/envoy. Each capture uses a fresh JetStream store.

scratch=$(mktemp -d) || exit 1
cleanup() {
  # $! also names this script's only background job if a signal arrived
  # between starting it and assigning nats_pid.
  local pid=$!
  if [[ -n "$pid" ]]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  rm -rf -- "$scratch"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

go build $(scripts/nats-server-stamp.sh) -o "$scratch/natsd" ./internal/testnats/cmd/natsd || exit 1
log="$scratch/natsd.log"
: >"$log" || exit 1
"$scratch/natsd" -js -p -1 -m -1 -sd "$scratch/store" >"$log" 2>&1 &
nats_pid=$!

# Read the port from this server's log only after it reports readiness.
deadline=$((SECONDS + 30))
while ! grep -q 'Server is ready' "$log"; do
  if ! kill -0 "$nats_pid" 2>/dev/null || ((SECONDS >= deadline)); then
    printf 'natsd did not become ready\n' >&2
    cat "$log" >&2
    exit 1
  fi
  sleep 0.25
done
port=$(sed -n 's/.*Listening for client connections on 127\.0\.0\.1:\([0-9][0-9]*\)$/\1/p' "$log")
if [[ ! "$port" =~ ^[0-9]+$ ]]; then
  printf 'natsd reported readiness but did not name its client port\n' >&2
  cat "$log" >&2
  exit 1
fi

go run ./internal/bus/testdata/acks/capture -url "nats://127.0.0.1:$port" -out internal/bus/testdata/acks
