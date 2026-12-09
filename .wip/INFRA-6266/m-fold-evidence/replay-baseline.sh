#!/usr/bin/env bash
# Evidence only. Archives production at the baseline; overlays no newer runtime Go.
# Usage: bash replay-baseline.sh WORKSPACE [all|workflow|api|daemon|admit|negative-control]
workspace=$(realpath "${1:?workspace is required}") || exit 2
evidence=$(dirname "$(realpath "$0")") || exit 2
mode=${2:-all}
cd "$workspace" || exit 2
export TMPDIR=${TMPDIR:-/legion/scratch/tmp}
export GOCACHE=/legion/scratch/tmp/m-claim-go-build
export GOMODCACHE=/legion/scratch/tmp/m-claim-go-mod
export MODELS_TOOLS_DIR=/legion/scratch/tmp/legion-models-tools
export QUINT_HOME="$MODELS_TOOLS_DIR/quint-home"
export PATH="$MODELS_TOOLS_DIR/quint-0.35.0:$PATH"
export GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1
export LEGION_TEST_MODEL_TRACE_CACHE="$evidence/trace-cache"
if [[ -z ${LEGION_TEST_PG_DSN:-} ]]; then printf '%s\n' 'LEGION_TEST_PG_DSN must name the pod test PostgreSQL.' >&2; exit 2; fi
case "$mode" in all|workflow|api|daemon|admit|negative-control) ;; *) printf 'Unknown package: %s\n' "$mode" >&2; exit 2;; esac
d=$(mktemp -d "$TMPDIR/m-fold-at-5dd96109.XXXXXX") || exit 2
if ! (set -o pipefail; git archive 5dd96109c02aa298ac93eeeeada36be58cadc953 | tar -x -C "$d"); then exit 2; fi
cp --parents -a tools/go.mod tools/go.sum tools/go.work tools/models tests/models packages/envoy/modelreplay .github/ci-tools.yaml "$d/" || exit 2
model=packages/daemon/internal/workflow/prfoldmodel
mkdir -p "$d/$model" || exit 2
cp -a "$workspace/$model/." "$d/$model/" || exit 2
cp "$evidence/replay.qnt" "$d/$model/replay.qnt" || exit 2
cp "$evidence/prfold_model_replay_test.go" "$evidence/prfold_gate_replay_test.go" "$d/packages/daemon/internal/workflow/" || exit 2
cp "$evidence/prfold_completion_replay_test.go" "$d/packages/daemon/internal/api/" || exit 2
cp "$evidence/prfold_reads_replay_test.go" "$evidence/prfold_catchup_replay_test.go" "$d/packages/daemon/internal/daemon/" || exit 2
cp "$evidence/prfold_admission_replay_test.go" "$evidence/prfold_handout_replay_test.go" "$d/packages/daemon/internal/admit/" || exit 2
printf '%s\n' "$d" | tee "$evidence/baseline-tree-$mode.txt"
export GOWORK="$d/go.work"
export MODELS_DEPTH=ci LEGION_MODEL_INPUTS=
unset LEGION_MODEL_SEEDS LEGION_MODEL_CASES
server_pid=
server_log_pid=
server_fd=
server_fifo=
stop_nats() {
 if [[ -n $server_pid ]]; then kill "$server_pid" 2>/dev/null; wait "$server_pid" 2>/dev/null; server_pid=; fi
 if [[ -n $server_fd ]]; then exec {server_fd}<&-; server_fd=; fi
 if [[ -n $server_log_pid ]]; then wait "$server_log_pid" 2>/dev/null; server_log_pid=; fi
 if [[ -n $server_fifo ]]; then rm -f -- "$server_fifo"; server_fifo=; fi
}
trap stop_nats EXIT
memory_guard() {
 local usage
 if [[ -r /sys/fs/cgroup/memory/memory.usage_in_bytes ]]; then
  read -r usage </sys/fs/cgroup/memory/memory.usage_in_bytes
  if (( usage > 5368709120 )); then printf 'NOT RUN: cgroup memory %s exceeds 5 GiB.\n' "$usage" >&2; return 75; fi
 fi
}
start_nats() {
 local label=$1 line client= monitor= deadline remaining
 local log="$evidence/nats-$label.log"
 local pipe="$d/nats-$label.pipe"
 command -v nats-server >/dev/null || return 2
 mkfifo "$pipe" || return 2
 server_fifo=$pipe
 : >"$log"
 # -1 asks the real server to bind free ephemeral ports.
 nats-server -a 127.0.0.1 -p -1 -m -1 -js -sd "$d/nats-$label" >"$pipe" 2>&1 &
 server_pid=$!
 exec {server_fd}<"$pipe"
 deadline=$((SECONDS + 10))
 while (( SECONDS < deadline )); do
  remaining=$((deadline - SECONDS))
  IFS= read -r -t "$remaining" -u "$server_fd" line || break
  printf '%s\n' "$line" >>"$log"
  if [[ $line =~ Listening\ for\ client\ connections\ on\ [^:]+:([0-9]+) ]]; then client=${BASH_REMATCH[1]}; fi
  if [[ $line =~ http\ monitor\ on\ [^:]+:([0-9]+) ]]; then monitor=${BASH_REMATCH[1]}; fi
  if [[ -n $client && -n $monitor ]]; then
   cat <&"$server_fd" >>"$log" &
   server_log_pid=$!
   export LEGION_TEST_NATS_URL="nats://127.0.0.1:$client"
   export LEGION_TEST_NATS_MONITOR_URL="http://127.0.0.1:$monitor"
   return 0
  fi
 done
 cat "$log" >&2
 stop_nats
 return 2
}
run_test() {
 local label=$1 package=$2 pattern=$3 status
 memory_guard || return $?
 start_nats "$label" || return $?
 printf '%q ' go -C "$d/packages/daemon" test -trimpath -count=1 -v -parallel=1 -run "$pattern" "./internal/$package" >"$evidence/$label.command"
 printf '\n' >>"$evidence/$label.command"
 cat "$evidence/$label.command"
 go -C "$d/packages/daemon" test -trimpath -count=1 -v -parallel=1 -run "$pattern" "./internal/$package" 2>&1 | tee "$evidence/$label.log"
 status=${PIPESTATUS[0]}
 printf '%s\t%s\n' "$label" "$status" | tee -a "$evidence/replay-status.tsv"
 stop_nats
 return "$status"
}
result=0
if [[ $mode == all || $mode == workflow ]]; then
 run_test baseline-workflow workflow '^TestPullRequestFoldModelAgreesWithTheCode$' || result=$?
 run_test baseline-workflow-gate workflow '^TestPullRequestFoldModelGateAgreesWithTheCode$' || result=$?
fi
if [[ $mode == all || $mode == api ]]; then
 run_test baseline-api api '^TestPullRequestFoldModelCompletionAgreesWithTheCode$' || result=$?
fi
if [[ $mode == all || $mode == daemon ]]; then
 run_test baseline-daemon daemon '^TestPullRequestFoldModelReadsAgreeWithTheCode$' || result=$?
 run_test baseline-daemon-catch-up daemon '^TestPullRequestFoldModelCatchUpAgreesWithTheCode$' || result=$?
fi
if [[ $mode == all || $mode == admit ]]; then
 run_test baseline-admit admit '^TestPullRequestFoldModelAdmissionAgreesWithTheCode$' || result=$?
 run_test baseline-admit-handout admit '^TestPullRequestFoldModelHandoutAgreesWithTheCode$' || result=$?
fi
if [[ $mode == all || $mode == negative-control ]]; then
 pattern='^TestPullRequestFoldModelAgreesWithTheCode$/^classify_nil_empty$'
 if run_test baseline-code-control workflow "$pattern"; then
  if (cd "$d" && git apply -p1 "$workspace/$model/faults/code-forget-check-runs.patch"); then
   if run_test faulted-code-control workflow "$pattern"; then
    printf '%s\n' 'FAIL: Go negative control was not caught.' | tee "$evidence/code-control-result.txt"; result=1
   else
    status=$?
    caught=false
    while IFS= read -r line; do
     case "$line" in *'--- FAIL: TestPullRequestFoldModelAgreesWithTheCode'*) caught=true;; *'[build failed]'*) caught=false; break;; esac
    done <"$evidence/faulted-code-control.log"
    if [[ $status == 1 && $caught == true ]]; then
     printf '%s\n' 'CAUGHT: unpatched classify_nil_empty passed; the Go fence-discard fault made its assertion fail.' | tee "$evidence/code-control-result.txt"
    else
     printf '%s\n' 'NOT PROVED: negative control did not produce the replay assertion failure.' | tee "$evidence/code-control-result.txt"; result=1
    fi
   fi
  else result=2; fi
 else
  printf '%s\n' 'NOT PROVED: unpatched negative-control case did not pass.' | tee "$evidence/code-control-result.txt"; result=1
 fi
fi
printf 'Historical replay exit status: %d\n' "$result"
exit "$result"
