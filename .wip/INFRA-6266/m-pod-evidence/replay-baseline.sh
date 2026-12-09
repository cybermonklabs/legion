#!/usr/bin/env bash
# Historical evidence only. Makes no commit, branch, push or Dispatch/GitHub write.
root=${1:-/legion/scratch/tmp/infra-6266-mpod}
mode=${2:-run}
evidence=/legion/scratch/tmp/b3-models.dl3Gje/m-pod-evidence
: "${TMPDIR:?set TMPDIR to the scratch volume}"
cd "$root" || exit 1
out="$evidence/baseline"
mkdir -p "$out" || exit 1
d=$(mktemp -d "$TMPDIR/pod-at-5dd96109.XXXXXX") || exit 1
(set -o pipefail; git archive 5dd96109c02aa298ac93eeeeada36be58cadc953 | tar -x -C "$d") || exit 1
cp -a --parents tools/go.mod tools/go.sum tools/go.work tools/models tests/models packages/envoy/modelreplay .github/ci-tools.yaml "$d/" || exit 1
mkdir -p "$d/packages/daemon/internal/podmodelevidence" || exit 1
cp "$evidence/helpers.go" "$d/packages/daemon/internal/podmodelevidence/helpers.go" || exit 1
cp "$evidence/issue_pod_model_replay_test.go" "$d/packages/daemon/internal/daemon/issue_pod_model_replay_test.go" || exit 1
cp "$evidence/sandbox_issue_pod_model_replay_test.go" "$d/packages/daemon/internal/runtime/sandbox/issue_pod_model_replay_test.go" || exit 1
cp "$evidence/launcher_issue_pod_model_replay_test.go" "$d/packages/daemon/internal/launcher/issue_pod_model_replay_test.go" || exit 1
cp "$evidence/stream_issue_pod_model_replay_test.go" "$d/packages/daemon/internal/stream/issue_pod_model_replay_test.go" || exit 1
cp "$evidence/api_issue_pod_model_replay_test.go" "$d/packages/daemon/internal/api/issue_pod_model_replay_test.go" || exit 1
cp "$evidence/replay.qnt" "$d/tests/models/issue-pod/replay.qnt" || exit 1
printf '%s\n' "$d" > "$out/tree.txt"
printf 'baseline tree: %s\n' "$d"
if [ "$mode" = prepare ]; then exit 0; fi
export GOCACHE=/legion/scratch/tmp/m-claim-go-build GOMODCACHE=/legion/scratch/tmp/m-claim-go-mod
export MODELS_TOOLS_DIR=/legion/scratch/tmp/legion-models-tools QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home
export GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1
export PATH="$MODELS_TOOLS_DIR/quint-0.35.0:$PATH" GOWORK="$d/go.work"
: "${LEGION_TEST_PG_DSN:?the replay uses only the pod test PostgreSQL server}"
read -r memory < /sys/fs/cgroup/memory/memory.usage_in_bytes
if [ "$memory" -gt 5368709120 ]; then printf 'NOT RUN: shared memory is %s bytes, above 5 GiB\n' "$memory"; exit 75; fi
if [ "$mode" = compile ]; then
  go -C "$d/packages/daemon" test -trimpath -count=1 -parallel=1 -run '^$' ./internal/daemon ./internal/runtime/sandbox ./internal/launcher ./internal/stream ./internal/api
  exit $?
fi
command -v nats-server >/dev/null || { printf 'NOT RUN: the existing nats-server is not on PATH\n'; exit 1; }
# This one server is private to the daemon test binary; the other four binaries use no NATS.
work=$(mktemp -d "$TMPDIR/pod-replay-nats.XXXXXX") || exit 1
mkdir -p "$out/logs" || exit 1
mkfifo "$work/output.pipe" || exit 1
: > "$out/logs/nats.log"
drain_pid=
nats-server -js -a 127.0.0.1 -p -1 -m -1 -sd "$work/store" > "$work/output.pipe" 2>&1 &
nats_pid=$!
cleanup() {
  kill "$nats_pid" 2>/dev/null || true
  wait "$nats_pid" 2>/dev/null || true
  exec 3<&-
  if [ -n "$drain_pid" ]; then
    wait "$drain_pid" 2>/dev/null || true
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT
exec 3< "$work/output.pipe"
# Reuse the repository's reader for ports that the server bound itself.
. "$root/scripts/e2e/lib/rig.sh"
client_port= monitor_port=
startup_deadline=$((SECONDS + 30))
while (( SECONDS < startup_deadline )); do
  remaining=$((startup_deadline - SECONDS))
  IFS= read -r -t "$remaining" line <&3 || break
  printf '%s\n' "$line" >> "$out/logs/nats.log"
  client_port=$(report_port "$out/logs/nats.log" 'Listening for client connections on [^ ]*:')
  monitor_port=$(report_port "$out/logs/nats.log" 'http monitor on [^ ]*:')
  if [ -n "$client_port" ] && [ -n "$monitor_port" ]; then break; fi
done
cat <&3 >> "$out/logs/nats.log" &
drain_pid=$!
if [ -z "$client_port" ] || [ -z "$monitor_port" ]; then cat "$out/logs/nats.log"; printf 'NATS did not report both ports\n'; exit 1; fi
export LEGION_TEST_NATS_URL="nats://127.0.0.1:$client_port" LEGION_TEST_NATS_MONITOR_URL="http://127.0.0.1:$monitor_port"
export LEGION_TEST_MODEL_TRACE_CACHE="$out/trace-cache"
cd "$d" || exit 1
go -C packages/daemon test -trimpath -count=1 -parallel=1 -v -run '^TestIssuePodModelAgreesWithTheCode$' ./internal/daemon ./internal/runtime/sandbox ./internal/launcher ./internal/stream ./internal/api 2>&1 | tee "$out/replay.log"
status=${PIPESTATUS[0]}
printf 'go test exit status: %s\n' "$status" | tee -a "$out/replay.log"
exit "$status"
