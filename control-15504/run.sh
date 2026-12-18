#!/usr/bin/env bash
# The control run of google/gvisor#15504's readers outside packages/dispatch (INFRA-8839), in a
# gVisor pod: a population of idle processes, then each fixed reader's result at the head (the
# working directory) and again with the de-duplication taken out by sed. Not part of the PR.
set -uo pipefail
repo=$PWD
here=$(cd "$(dirname "$0")" && pwd)
CTL=$(mktemp -d /tmp/ctl15504.XXXXXX)
export CTL_DIR=$CTL CTL_REPO=$repo
mkdir -p "$CTL/bin" "$CTL/killme" "$CTL/endrole" "$CTL/src"
cp "$here/blocker.go" "$CTL/src/"
(cd "$CTL/src" && GOWORK=off GOFLAGS= go build -o "$CTL/bin/blocker" blocker.go) || { echo "build the blocker: failed"; exit 1; }
ln -s "$(command -v sleep)" "$CTL/bin/sleep"
ln -s "$(command -v sleep)" "$CTL/killme/sleep"
ln -s "$CTL/bin/blocker" "$CTL/renewer"
uname -r; nproc

start_population() {
  rm -f "$CTL/parent" "$CTL/spawn-parents" "$CTL/sleep-parents"
  mkdir -p /tmp/ctlleft.999999.d
  (cd "$CTL" && exec setsid env HOME="$CTL" XDG_STATE_HOME="$CTL" LEGION_GENERATION=7 CTL_MARK=1 \
    CI_LEG_TEST_MARK=ctl CLUSTER_TEST_MARK=ctl LEGION_E2E_RUN="$CTL" PREPUSH_PUSH_MARK="$CTL" FAKE_DIR="$CTL/fake" sh -c '
    echo $$ >"$CTL_DIR/parent.tmp"
    i=0; while [ $i -lt 1600 ]; do "$CTL_DIR/bin/sleep" 100000 & i=$((i+1)); done
    i=0; while [ $i -lt 100 ]; do
      "$CTL_DIR/killme/sleep" 100000 &
      env XDG_STATE_HOME="$CTL_DIR/endrole" LEGION_GENERATION=9 "$CTL_DIR/bin/sleep" 100000 &
      i=$((i+1))
    done
    i=0; while [ $i -lt 50 ]; do
      "$CTL_DIR/bin/blocker" spawn-child & echo $! >>"$CTL_DIR/spawn-parents"
      "$CTL_DIR/bin/blocker" worker-shim host ctl-op &
      "$CTL_DIR/renewer" renew --sign-in &
      "$CTL_DIR/bin/blocker" --codex-standby 4242 777 &
      "$CTL_DIR/bin/blocker" --resume ctl15504 &
      i=$((i+1))
    done
    # For the procps callers: cluster steps, loadgen runs, and parents of one sleep each.
    i=0; while [ $i -lt 50 ]; do
      "$CTL_DIR/bin/blocker" ctlcluster step --namespace ctl x &
      "$CTL_DIR/bin/blocker" loadgen run -name ctl -out ctlout &
      sh -c "\"\$0\" 100000 & wait" "$CTL_DIR/bin/sleep" & echo $! >>"$CTL_DIR/sleep-parents"
      i=$((i+1))
    done
    i=0; while [ $i -lt 10 ]; do "$CTL_DIR/bin/blocker" launcher role-init --role "r$i" -- & i=$((i+1)); done
    # Leftovers for refuse_leftovers: a working directory naming driver pid 999999, which runs not.
    i=0; while [ $i -lt 5 ]; do (cd /tmp/ctlleft.999999.d && exec "$CTL_DIR/bin/sleep" 100000) & i=$((i+1)); done
    sleep infinity &
    mv "$CTL_DIR/parent.tmp" "$CTL_DIR/parent"
    wait' >/dev/null 2>&1) &
  # The one worker-shim whose parent is PID 1, with one child, for find_agent: orphaned at once.
  setsid sh -c 'CTL_SPAWN=1 "$1" worker-shim agent-host >/dev/null 2>&1 &' sh "$CTL/bin/blocker"
  for _ in $(seq 1 300); do [ -s "$CTL/parent" ] && break; sleep 1; done
  CTL_PARENT=$(cat "$CTL/parent")
  export CTL_PARENT
  sleep 15
  echo "population: parent $CTL_PARENT; ls -f /proc lists $(ls -f /proc | grep -c '^[0-9]') pid names, $(ls -f /proc | grep '^[0-9]' | sort -u | wc -l) distinct"
}

stop_population() {
  kill -KILL -- "-$CTL_PARENT" 2>/dev/null
  pkill -KILL -f "$CTL/bin/blocker worker-shim agent-host" 2>/dev/null
  pkill -KILL -f "$CTL/bin/blocker child" 2>/dev/null
  sleep 5
}

# raw NAME FILE: the text of the Go raw string constant NAME in FILE.
raw() {
  awk -v name="$1" '
    !on && index($0, "const " name " = `") { on = 1; sub(/^[^`]*`/, ""); if (sub(/`$/, "")) { print; exit } print; next }
    on { if (sub(/`$/, "")) { print; exit } print }' "$2"
}

count() { # NAME: count stdin lines and distinct lines
  local lines distinct all
  all=$(cat)
  lines=$(printf '%s' "$all" | grep -c .)
  distinct=$(printf '%s' "$all" | grep . | sort -u | wc -l)
  echo "CONTROL $1: $lines listed, $distinct distinct"
}

shell_readers() {
  local sandbox=packages/daemon/internal/runtime/sandbox role_enter processes descendants find_agent_go refused=0 out i
  role_enter=$(raw roleEnter "$sandbox/live_test.go")
  for i in $(seq 0 9); do
    out=$(sh -c "$role_enter" role-enter "r$i" pid 2>&1) || refused=$((refused + 1))
    case $out in *"two role-inits"*) echo "  roleEnter r$i: $out" ;; esac
  done
  echo "CONTROL sandbox roleEnter (live_test): $refused of 10 one-role-init roles refused"
  processes=$(raw processes "$sandbox/live_lifecycle_test.go")
  sh -c "$processes" | cut -f1 | count "sandbox processes (live_lifecycle_test)"
  descendants=$(raw descendants "$sandbox/live_lifecycle_test.go")
  sh -c "$descendants" descendants "$CTL_PARENT" | count "sandbox descendants (live_lifecycle_test)"
  find_agent_go=$(raw findAgent "$sandbox/live_operator_test.go")
  sh -c "$find_agent_go" | count "sandbox agentPid findAgent (live_operator_test)"
  local find_agent
  find_agent=$(awk "/^find_agent='\$/{on=1; next} on && /^'\$/{exit} on" scripts/e2e/shared-review-kind.sh)
  echo "CONTROL e2e find_agent (shared-review-kind.sh): $(sh -c "$find_agent"'
echo "shim $shim, agent $agent"' 2>&1 | tr '\n' ' ')"
  (
    mark=ctl scan=$(mktemp) check_pid=$$
    kill() { echo "$@" >>"$CTL/kills.cluster"; }
    eval "$(sed -n '/^part_processes_gone() {/,/^}/p' packages/envoy/loadtest/cluster/cluster.test.sh)"
    eval "$(sed -n '/^session_live() {/,/^}/p' packages/envoy/loadtest/cluster/cluster.test.sh)"
    : >"$CTL/kills.cluster"
    part_processes_gone term | count "cluster part_processes_gone (cluster.test.sh), pids"
    cut -d' ' -f2 "$CTL/kills.cluster" | count "cluster part_processes_gone (cluster.test.sh), TERMs sent"
    session_live "$CTL_PARENT" | cut -d' ' -f1 | count "cluster session_live (cluster.test.sh)"
  )
  (
    mark=ctl
    eval "$(sed -n '/^marked() {/,/^}/p' .github/scripts/ci-leg.test.sh)"
    marked | count "ci-leg marked (ci-leg.test.sh)"
  )
  (
    prep=$CTL
    kill() { echo "$@" >>"$CTL/kills.sweep"; }
    eval "$(sed -n '/^sweep_marked() {/,/^}/p' scripts/e2e/role-profile-tmux.sh)"
    : >"$CTL/kills.sweep"
    sweep_marked
    cut -d' ' -f2 "$CTL/kills.sweep" | count "e2e sweep_marked (role-profile-tmux.sh), KILLs sent"
  )
  # procps reads /proc through glibc's readdir, as ls -f does; no change of this PR reads it.
  pgrep -f -- "$CTL/bin/sleep 100000" | count "procps pgrep -f (not changed)"
  (
    # The walks of ${proc_root:-/proc} in scripts/e2e/lib and the load test's stack.sh, sourced as
    # scripts/e2e/lib/unread-proc.test.ts sources them. Each keys its answer by pid already, so a
    # repeat shows in the paths it hands find or xargs (kept here), not in its answer.
    root=$repo timeout_hook= evidence=$CTL
    note() { :; }
    fail() { echo "fail: $*"; return 1; }
    . scripts/e2e/lib/rig.sh
    . scripts/e2e/lib/leftovers.sh
    eval "$(sed -n '/^port_holder_walk() ($/,/^)$/p' packages/envoy/loadtest/stack.sh)"
    printable() { printf '%s' "$1"; }
    keep() {
      local in s=0
      in=$(mktemp)
      cat >"$in"
      tr '\0' '\n' <"$in" >>"$CTL/walked"
      command "$@" <"$in" || s=$?
      rm -f "$in"
      return "$s"
    }
    find() { keep find "$@"; }
    xargs() { keep xargs "$@"; }
    walked() {
      count "$1" <"$CTL/walked"
      : >"$CTL/walked"
    }
    : >"$CTL/walked"
    out=$(refuse_leftovers ctlleft 2>&1)
    echo "CONTROL e2e refuse_leftovers (leftovers.sh): $(grep -o '(kill [0-9]*)' <<<"$out" | wc -l) leftovers named"
    walked "e2e refuse_leftovers (leftovers.sh), working directories find reads"
    procs_naming "$CTL/endrole" XDG_STATE_HOME 2>"$CTL/naming.err" | cut -d' ' -f1 | count "e2e procs_naming (process-tree.sh)"
    walked "e2e procs_naming (process-tree.sh), environments xargs hands grep"
    python3 -c 'import socket, time
s = socket.socket()
s.bind(("127.0.0.1", 0))
s.listen()
print(s.getsockname()[1], flush=True)
time.sleep(100000)' >"$CTL/port" &
    listener=$!
    for _ in $(seq 1 100); do [ -s "$CTL/port" ] && break; sleep 0.1; done
    port=$(cat "$CTL/port")
    listening_holders "$port" | count "e2e listening_holders (rig.sh)"
    walked "e2e listening_holders (rig.sh), fd directories find reads"
    port_holder_walk "$port" | count "loadtest port_holder_walk (stack.sh)"
    walked "loadtest port_holder_walk (stack.sh), fd directories find reads"
    command kill "$listener"
  )
}

go_readers() {
  local src dest
  for src in "$here"/go/*.go; do
    dest=$(basename "$src" .go | sed 's|^daemon-|packages/daemon/|; s|^envoy-infra-|packages/envoy/infra/|; s|^envoy-|packages/envoy/|; s|-|/|g')
    cp "$src" "$dest/zz_control15504_test.go"
  done
  (cd packages/daemon && go test -count=1 -run '^TestControl15504$' -v ./internal/launcher ./internal/memoryguard ./internal/subreaper ./internal/repocache ./internal/paneuser ./internal/launcher/reviewclonereplay ./internal/leakguard ./internal/workspace ./internal/answer ./internal/runtime/tmux ./cmd/legion 2>&1 | grep -E '^CONTROL|^FAIL|^panic|cannot|undefined')
  (cd packages/daemon && go test -tags e2e -count=1 -run '^TestControl15504$' -v ./internal/daemon 2>&1 | grep -E '^CONTROL|^FAIL|^panic|cannot|undefined')
  (cd packages/envoy && go test -count=1 -run '^TestControl15504$' -v ./cmd/cipher ./loadtest 2>&1 | grep -E '^CONTROL|^FAIL|^panic|cannot|undefined')
  (cd packages/envoy/infra && go test -count=1 -run '^TestControl15504$' -v ./buckets 2>&1 | grep -E '^CONTROL|^FAIL|^panic|cannot|undefined')
}

readers() {
  go_readers
  cp "$here/control.test.ts" packages/pi-legion/src/zz-control-15504.test.ts
  (cd packages/pi-legion && setsid -w bun test --timeout 600000 src/zz-control-15504.test.ts 2>&1 | grep -E '^CONTROL|error|fail')
  python3 "$here/control.py" 2>&1 | grep -E '^CONTROL|Error'
  shell_readers
  ps_readers
  procps_readers
}

# The callers of ps that take one process's line, or list every process (the PR stacked on
# #10471). Each runs its own line, read out of its file, against the population.
ps_readers() {
  local f_work=packages/daemon/docker/githooks/prepush-work f_auto=packages/envoy/deploy/scripts/autodeploy_test_env.sh
  local f_leg=.github/scripts/ci-leg.sh line pid sid n p poll_sleep deployer
  ps -eo pid= | count "procps ps -e (not changed)"
  mkdir -p "$CTL/sidrun"
  line=$(grep -m1 -F '>"$PREPUSH_DIR/sid"' "$f_work")
  echo "  prepush-work's line: $line"
  # The line as written, each time in a session of its own, read as kill_session reads it.
  n=0
  for _ in $(seq 1 50); do
    rm -f "$CTL/sidrun/sid"
    PREPUSH_DIR=$CTL/sidrun setsid -w sh -c "$line"
    sid=$(cat "$CTL/sidrun/sid" 2>/dev/null)
    case $sid in '' | *[!0-9]*) n=$((n + 1)) ;; esac
  done
  echo "CONTROL prepush-work sid (product), as written: $n of 50 works wrote a sid kill_session refuses"
  # The same line for each of 300 sleeps of the population in place of the work's own shell ($$):
  # each sleep's session is the population's.
  n=0
  for pid in $(pgrep -f -- "$CTL/bin/sleep 100000" | sort -un | head -n 300); do
    rm -f "$CTL/sidrun/sid"
    PREPUSH_DIR=$CTL/sidrun sh -c "${line//\$\$/$pid}"
    [ "$(cat "$CTL/sidrun/sid" 2>/dev/null)" = "$CTL_PARENT" ] || n=$((n + 1))
  done
  echo "CONTROL prepush-work sid (product), for 300 population pids: $n of 300 read other than the one session id"
  line=$(grep -m1 -F 'deployer=$(ps -o ppid= -p "$poll_sleep"' "$f_auto")
  echo "  autodeploy's line: $line"
  n=0
  for p in $(cat "$CTL/sleep-parents"); do
    poll_sleep=$(pgrep -P "$p" | sort -un)
    deployer=
    eval "$line"
    [ "$deployer" = "$p" ] || n=$((n + 1))
  done
  echo "CONTROL autodeploy deployer (autodeploy_test_env.sh): $n of 50 sleeps read with a parent other than their one"
  line=$(sed -n 's/^ *done < <(\(ps -eo pid=,rss=,comm= .*\) | head -n 3)$/\1/p' "$f_leg")
  echo "  ci-leg's listing: $line"
  eval "$line" | awk '{ print $1 }' | count "ci-leg machine_line (ci-leg.sh), the processes by resident memory it takes three of"
  eval "$line" | head -n 3 | awk '{ print $1 }' | count "ci-leg machine_line (ci-leg.sh), its three largest"
}

# The callers of procps (pgrep, pkill) that count or walk its listing, or send SIGTERM through it.
# kill and pkill are wrapped to keep the pid each SIGTERM goes to. prepush-check's end of the
# session TERMs and KILLs the whole population, so it comes last.
procps_readers() {
  local f_cluster=packages/envoy/loadtest/cluster/cluster.test.sh f_auto=packages/envoy/deploy/scripts/autodeploy_test_env.sh
  local f_secrets=packages/envoy/scripts/project-secrets-check.test.sh f_restart=packages/envoy/loadtest/restart-step.sh
  local f_probe=scripts/e2e/repository-cache-burst-probe.sh f_hook=packages/daemon/docker/githooks/prepush-check
  (
    cluster=ctlcluster ns=ctl fake=$CTL/fake
    eval "$(sed -n '/^own_steps() {/,/^}/p' "$f_cluster")"
    own_steps | cut -d' ' -f1 | count "cluster own_steps (cluster.test.sh)"
    line=$(grep -m1 'mapfile -t kill_kids' "$f_cluster")
    n=0
    for kill_step in $(cat "$CTL/spawn-parents"); do
      eval "$line"
      if ((${#kill_kids[@]} >= 2)); then n=$((n + 1)); fi
    done
    echo "CONTROL cluster kill_kids (cluster.test.sh): $n of 50 one-child parents read as two or more children"
    line=$(grep -m1 'poll_sleep=$(pgrep -P' "$f_auto" | sed 's/ && break 2$//')
    n=0
    for pid in $(cat "$CTL/sleep-parents"); do
      poll_sleep=
      eval "$line"
      [ "$(printf '%s\n' "$poll_sleep" | grep -c .)" -le 1 ] || n=$((n + 1))
    done
    echo "CONTROL autodeploy poll_sleep (autodeploy_test_env.sh): $n of 50 one-sleep parents read as more than one sleep"
    eval "$(sed -n '/^  descendants() {/,/^  }/p' "$f_auto")"
    tree=()
    for p in $(cat "$CTL/spawn-parents"); do descendants "$p"; done
    printf '%s\n' "${tree[@]}" | count "autodeploy descendants (autodeploy_test_env.sh), of 50 one-child parents"
    temporary_dir=$CTL/bin
    eval "$(grep -m1 '^run_processes()' "$f_secrets")"
    run_processes | count "project-secrets-check run_processes (project-secrets-check.test.sh)"
  )
  (
    kill() { if [ "${1-}" = -TERM ]; then shift; printf '%s\n' "$@" >>"$CTL/terms"; builtin kill -TERM "$@"; else builtin kill "$@"; fi; }
    pkill() { if [ "${1-}" = -TERM ]; then command pkill "$1" -e "${@:2}" | sed -n 's/.*(pid \([0-9]*\))$/\1/p' >>"$CTL/terms"; else command pkill "$@"; fi; }
    note() { :; }
    : >"$CTL/terms"
    eval "$(sed -n '/^end_step() {/,/^}/p' "$f_restart")"
    step=$$ name=ctl out=ctlout
    false || end_step
    count "restart-step end_step (restart-step.sh), SIGTERMs sent to 50 loadgen runs" <"$CTL/terms"
    : >"$CTL/terms"
    # Its own group, and none of readers' pipe: a child left holding the pipe would hold sed open.
    setsid sh -c 'for i in $(seq 300); do "$0" 100000 & done; wait' "$CTL/bin/sleep" >/dev/null 2>&1 &
    tp=$!
    for _ in $(seq 1 60); do [ "$(pgrep -P "$tp" | sort -u | wc -l)" -ge 300 ] && break; sleep 1; done
    eval "$(sed -n '/^term_children() {/,/^}/p' "$f_probe")"
    pids=("$tp")
    eval "$(grep -m1 'for pid in "${pids\[@\]}"; do' "$f_probe")"
    count "burst probe arm end (repository-cache-burst-probe.sh), SIGTERMs sent to 300 children" <"$CTL/terms"
    builtin kill -KILL -- "-$tp" 2>/dev/null
  )
  : >"$CTL/terms"
  echo "$CTL_PARENT" >"$CTL/sid"
  PREPUSH_DIR=$CTL CTL=$CTL sh -c "$(sed -n '/^kill_session() {/,/^}/p' "$f_hook")"'
kill() { if [ "$1" = -TERM ]; then shift; printf "%s\n" "$@" >>"$CTL/terms"; command kill -TERM "$@"; else command kill "$@"; fi; }
pkill() { if [ "$1" = -TERM ]; then sig=$1; shift; command pkill "$sig" -e "$@" | sed -n "s/.*(pid \([0-9]*\))\$/\1/p" >>"$CTL/terms"; else command pkill "$@"; fi; }
budget() { return 1; }
kill_session'
  count "prepush-check kill_session (product), SIGTERMs sent to the population session" <"$CTL/terms"
}

# The files whose de-duplication pass 2 takes out, and the expressions that de-duplicate in them.
dedup_files() {
  grep -rlF 'return a.Name() == b.Name() })' packages tools --include='*.go'
  printf '%s\n' packages/daemon/internal/fault/proc.go \
    packages/claude-envoy/tests/codex-shared.test.ts packages/envoy-client/src/__tests__/process-group.test.ts \
    packages/pi-legion/scripts/skill-scenarios/visible-world.ts packages/pi-legion/src/stall-evidence.ts scripts/e2e/lib/live-stop-claude.ts \
    scripts/e2e/lib/as-role.py scripts/e2e/lib/pack-memory-peak.py scripts/e2e/lib/pane-stub.py \
    packages/daemon/internal/runtime/sandbox/live_test.go packages/daemon/internal/runtime/sandbox/live_lifecycle_test.go \
    packages/daemon/internal/runtime/sandbox/live_operator_test.go scripts/e2e/shared-review-kind.sh \
    packages/envoy/loadtest/cluster/cluster.test.sh .github/scripts/ci-leg.test.sh scripts/e2e/role-profile-tmux.sh \
    packages/envoy/infra/buckets/buckets.go scripts/e2e/lib/leftovers.sh scripts/e2e/lib/process-tree.sh \
    scripts/e2e/lib/rig.sh packages/envoy/loadtest/stack.sh packages/daemon/docker/githooks/prepush-check \
    packages/envoy/loadtest/restart-step.sh scripts/e2e/repository-cache-burst-probe.sh \
    packages/envoy/deploy/scripts/autodeploy_test_env.sh packages/envoy/scripts/project-secrets-check.test.sh \
    packages/daemon/docker/githooks/prepush-work .github/scripts/ci-leg.sh packages/daemon/internal/daemon/first_message_pod_kind_live_test.go
}
dedup_lines() {
  # shellcheck disable=SC2046 # one word a file
  grep -nE 'CompactFunc\((entries|ents), |slices\.Compact\(names\)|new Set\((readdirSync|await readdir)\(|dict\.fromkeys\(os\.listdir|\| uniq( -z)?( |\)|$)|!= "\$(last|l)"|\| sort -un|term_children "\$pid"|/proc/\$\$/stat|awk .!seen\[\$1\]\+\+|seen\[words\[0\]\]' $(dedup_files)
}

remove_deduplication() {
  local go
  echo "lines that de-duplicate before: $(dedup_lines | wc -l)"
  go=$(grep -rlF 'return a.Name() == b.Name() })' packages tools --include='*.go')
  sed -i 's/slices\.CompactFunc(\(entries\|ents\), func(a, b os\.DirEntry) bool { return a\.Name() == b\.Name() })/slices.Clip(\1)/' $go
  sed -i 's/return slices\.Compact(names)/return names/' packages/daemon/internal/fault/proc.go
  sed -i 's/\[\.\.\.new Set(\(readdirSync([^)]*)\|await readdir([^)]*)\))\]/\1/g; s/new Set(\(readdirSync([^)]*)\))/\1/g' \
    packages/claude-envoy/tests/codex-shared.test.ts packages/envoy-client/src/__tests__/process-group.test.ts \
    packages/pi-legion/scripts/skill-scenarios/visible-world.ts packages/pi-legion/src/stall-evidence.ts scripts/e2e/lib/live-stop-claude.ts
  sed -i 's/dict\.fromkeys(\(os\.listdir([^)]*)\))/\1/' scripts/e2e/lib/as-role.py scripts/e2e/lib/pack-memory-peak.py scripts/e2e/lib/pane-stub.py
  sed -i 's/\[ "\$\(d\|stat\|proc\|p\)" != "\$\(last\|l\)" \] || continue/:/g; s/ | uniq -z |/ |/; s/ | uniq\([ )]\)/\1/' \
    packages/daemon/internal/runtime/sandbox/live_test.go packages/daemon/internal/runtime/sandbox/live_lifecycle_test.go \
    packages/daemon/internal/runtime/sandbox/live_operator_test.go scripts/e2e/shared-review-kind.sh \
    packages/envoy/loadtest/cluster/cluster.test.sh .github/scripts/ci-leg.test.sh scripts/e2e/role-profile-tmux.sh \
    packages/envoy/infra/buckets/buckets.go scripts/e2e/lib/leftovers.sh scripts/e2e/lib/process-tree.sh \
    scripts/e2e/lib/rig.sh packages/envoy/loadtest/stack.sh
  sed -i 's#for pid in $(pgrep -s "$sid" | sort -un); do kill -TERM "$pid" 2>/dev/null; done#pkill -TERM -s "$sid"#' packages/daemon/docker/githooks/prepush-check
  sed -i 's#for pid in $(pgrep -f "loadgen run -name $name -out $out" | sort -un); do kill -TERM "$pid" 2>/dev/null || true; done#pkill -TERM -f "loadgen run -name $name -out $out" || true#' packages/envoy/loadtest/restart-step.sh
  sed -i 's#term_children "$pid"#pkill -TERM -P "$pid" 2> /dev/null#' scripts/e2e/repository-cache-burst-probe.sh
  sed -i 's/ | sort -un//' packages/envoy/loadtest/cluster/cluster.test.sh packages/envoy/deploy/scripts/autodeploy_test_env.sh packages/envoy/scripts/project-secrets-check.test.sh
  # The ps callers: the work's sid read through ps again, and each ps listing as it was.
  awk -v old='ps -o sid= -p $$ | tr -d '"' '"' >"$PREPUSH_DIR/sid"' 'index($0, ">\"$PREPUSH_DIR/sid\"") && !/^#/ { print old; next } { print }' \
    packages/daemon/docker/githooks/prepush-work >"$CTL/prepush-work" && cat "$CTL/prepush-work" >packages/daemon/docker/githooks/prepush-work
  sed -i "s/ | awk '!seen\[\$1\]++'//" .github/scripts/ci-leg.sh
  sed -i 's/ || seen\[words\[0\]\] {/ {/' packages/daemon/internal/daemon/first_message_pod_kind_live_test.go
  echo "the de-duplication taken out of these files:"
  git diff --stat
  echo "lines that de-duplicate after (none expected):"
  dedup_lines || echo "  none"
}

bun install --frozen-lockfile >/dev/null 2>&1 && echo "bun install: ok"
echo "== pass 1: the head $(git rev-parse HEAD)"
start_population
readers 2>&1 | sed -u 's/^/head: /'
stop_population
remove_deduplication
echo "== pass 2: the de-duplication taken out"
start_population
readers 2>&1 | sed -u 's/^/without: /'
stop_population
echo "== done"
