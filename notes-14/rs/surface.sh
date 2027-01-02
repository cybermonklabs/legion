set -u
cd packages/envoy
bin="$RUNNER_TEMP/envoy-dispatch"
go build -o "$bin" ./cmd/dispatch || exit 1
run() {
  echo "== DISPATCH_EDITOR_CODE='$1' envoy-dispatch $2"
  env DISPATCH_EDITOR_CODE="$1" DATABASE_URL=postgres://nobody@127.0.0.1:1/dispatch DISPATCH_AGENT_TOKEN=local \
    DISPATCH_DEV_SIGNIN=1 DISPATCH_SERVER_URL=http://127.0.0.1:8766 DISPATCH_LISTEN_HOST=127.0.0.1 \
    DISPATCH_INSECURE_COOKIE=1 DISPATCH_NATS_DISABLED=1 timeout 60 "$bin" $2 > "$RUNNER_TEMP/out" 2>&1
  echo "exit $?"
  tail -n 3 "$RUNNER_TEMP/out" | cut -c1-400
}
for value in on true off ""; do
  for command in "" migrate stored-order "config check"; do run "$value" "$command"; done
done
