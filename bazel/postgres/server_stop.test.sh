#!/usr/bin/env bash
# Read one completed //bazel/postgres:server_test invocation, including BOTH PostgreSQL logs:
#   bash bazel/postgres/server_stop.test.sh "$PROOF_LOGDIR/testlogs/bazel/postgres/server_test/test.log" \
#     "$PROOF_LOGDIR/testlogs/bazel/postgres/server_test/test.outputs"/postgres-*.log
# With no arguments, replay testdata/server-stop and its shutdown/completion-removal controls.
# Its provenance.json records the original CI command, artifact and byte-for-byte capture hashes.
#
# rules_itest 0.0.61 cmd/svcinit/main.go:151-156,331-355 calls mustStopAllForExit before writing
# the final Target/User Time/System Time table. runner/runner.go:106-126 waits for StopAll and
# obtains each process state; service_instance.go:237-309 waits after SIGTERM. There is no
# separate "stopped" event. A terminal service row, not merely "Sent SIGTERM", is completion.
set -euo pipefail

read_logs() {
  if [ "$#" -lt 3 ]; then
    echo 'server_stop: expected test.log and both postgres-*.log files from one completed server_test invocation' >&2
    return 2
  fi
  local file
  for file in "$@"; do
    if [ ! -r "$file" ]; then
      echo "server_stop: cannot read $file" >&2
      return 2
    fi
  done
  awk '
    function fail(server, reason) {
      print "server_stop: " server ": " reason > "/dev/stderr"
      failed = 1
    }
    function duration(value) {
      return value ~ /^([0-9]+([.][0-9]+)?(ns|µs|ms|s|m|h))+$/
    }
    function clock_ms(text, parts) {
      split(text, parts, ":")
      return int((parts[1] * 3600 + parts[2] * 60 + parts[3]) * 1000)
    }
    function since_execution(text, delta) {
      delta = clock_ms(text) - executing_ms
      return delta < 0 ? delta + 86400000 : delta
    }
    BEGIN {
      servers[1] = "@@//bazel/postgres:server"
      servers[2] = "@@//bazel/postgres:server_pg_stat"
      for (i = 1; i <= 2; i++) known[servers[i]] = 1
    }
    FILENAME == ARGV[1] {
      gsub(/\033\[[0-9;]*m/, "")
      gsub(/\026/, "")
      if ($2 == "Assigning" && $3 == "port" && $6 in known) port[$6] = $4
      if ($2 == "CMD" && $3 == "Healthchecking" && $4 in known) pid[$4] = $6 + 0
      if ($NF == "connections" && $(NF-1) == "accepting") {
        label = $2
        sub(/\?$/, "", label)
        if (label in known) accepted[label] = FNR
      }
      if ($2 in known && $3 == "healthy!") healthy[$2] = FNR
      if ($2 == "Executing" && $3 == "test:") {
        executing = FNR
        executing_ms = clock_ms($1)
        executions++
      }
      if ($0 == "PASS" && executing) passed = FNR
      if ($0 ~ /^--- PASS: TestTheServerAcceptsBeforeTheTestStarts /) plain_test = FNR
      if ($0 ~ /^--- PASS: TestThePgStatServerPreloadsPgStatStatements /) stat_test = FNR
      for (i = 1; i <= 2; i++) {
        label = servers[i]
        if (index($0, "Sent SIGTERM to " label ", waiting for ")) {
          waiting[label] = FNR
          waiting_ms[label] = since_execution($1)
        }
        if ((index($0, " " label " ") || $NF == label) &&
            ($0 ~ /sending SIGKILL/ || $0 ~ /Sent SIGKILL/)) forced[label] = 1
      }
      if ($0 ~ /Encountered error during test run:|Service exited uncleanly/) test_error = 1
      if ($1 == "Target" && $2 == "User" && $3 == "Time" && $4 == "System" && $5 == "Time") table = FNR
      if (table && NF == 3 && duration($2) && duration($3)) {
        if ($1 in known) completed[$1] = FNR
        if ($1 == "//bazel/postgres:server_test") test_completed = FNR
      }
      next
    }
    {
      # pg_server.sh execs postgres: its health-check PID is the postmaster PID in this log.
      # Match the actual listening port, not the order of the two filenames on the command line.
      if ($0 ~ /listening on IPv4 address "127.0.0.1", port /) {
        for (i = 1; i <= 2; i++) {
          label = servers[i]
          if ($NF == port[label]) {
            owner[FILENAME] = label
            logs[label]++
          }
        }
      }
      label = owner[FILENAME]
      if (!label) next
      process = $4
      gsub(/[][]/, "", process)
      if (process != pid[label]) next
      if ($0 ~ /database system is ready to accept connections$/) ready[label] = FNR
      if ($0 ~ /received smart shutdown request$/) shutdown[label] = FNR
      if ($0 ~ /database system is shut down$/) {
        stopped[label] = FNR
        stopped_ms[label] = since_execution($2)
      }
      if (NF) last[label] = FNR
    }
    END {
      for (i = 1; i <= 2; i++) {
        label = servers[i]
        if (!port[label] || !pid[label] || !accepted[label] || !healthy[label] ||
            accepted[label] >= executing || healthy[label] >= executing)
          fail(label, "no accepting/healthy server before test execution")
        if (executions != 1 || passed <= executing || !plain_test || !stat_test || test_error)
          fail(label, "no successful server_test execution in this invocation")
        if (logs[label] != 1 || !ready[label] || shutdown[label] <= ready[label] ||
            stopped[label] <= shutdown[label] || stopped[label] != last[label] ||
            stopped_ms[label] < waiting_ms[label])
          fail(label, "no completed PostgreSQL shutdown in its matched port/PID log")
        if (waiting[label] <= passed || table <= waiting[label] || completed[label] <= table ||
            test_completed <= table || forced[label])
          fail(label, "no final svcinit user/system-time completion after its graceful-stop wait")
      }
      if (failed) exit 1
      for (i = 1; i <= 2; i++)
        print "server_stop: " servers[i] ": accepted, test passed, PostgreSQL shut down, svcinit wait completed"
    }
  ' "$@"
}

if [ "$#" -gt 0 ]; then
  read_logs "$@"
  exit
fi

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../../.github/scripts/test-lib.sh"
data="$script_dir/testdata/server-stop"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

status=0
out=$(read_logs "$data/test.log.txt" "$data"/postgres-*.log.txt 2>&1) || status=$?
check 'both servers complete in one real captured invocation' "$(is "$status" 0)"
check 'plain server is checked' "$(contains "$out" '@@//bazel/postgres:server: accepted, test passed, PostgreSQL shut down, svcinit wait completed')"
check 'pg_stat server is checked' "$(contains "$out" '@@//bazel/postgres:server_pg_stat: accepted, test passed, PostgreSQL shut down, svcinit wait completed')"

for pair in 'server 37837' 'server_pg_stat 37951'; do
  read -r name port <<< "$pair"
  label="@@//bazel/postgres:$name"
  cp "$data"/postgres-*.log.txt "$work/"
  awk '!/database system is shut down$/' "$data/postgres-$port.log.txt" > "$work/postgres-$port.log.txt"
  status=0
  out=$(read_logs "$data/test.log.txt" "$work"/postgres-*.log.txt 2>&1) || status=$?
  check "$name without its shutdown fails" "$(is "$status" 1)"
  check "$name without its shutdown is named" "$(contains "$out" "$label: no completed PostgreSQL shutdown")"

  # Keep the startup critical-path row; remove only this servers terminal CPU-time row.
  awk -v label="$label" '!(NF == 3 && $1 == label)' "$data/test.log.txt" > "$work/test.log"
  status=0
  out=$(read_logs "$work/test.log" "$data"/postgres-*.log.txt 2>&1) || status=$?
  check "$name without its completion fails" "$(is "$status" 1)"
  check "$name without its completion is named" "$(contains "$out" "$label: no final svcinit user/system-time completion")"

  status=0
  out=$(read_logs "$work/test.log" "$work"/postgres-*.log.txt 2>&1) || status=$?
  check "$name without shutdown and completion fails" "$(is "$status" 1)"
  check "$name without shutdown and completion is named" "$(contains "$out" "$label:")"
done
summary 'server_stop reads both real PostgreSQL lifecycles and rejects missing shutdown/completion'
