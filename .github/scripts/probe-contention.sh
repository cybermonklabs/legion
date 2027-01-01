#!/usr/bin/env bash
# Probe only (do not merge). start <step shell pid>: start the sampler. post: after Build and test,
# time go_name_lists.py on the same tree alone, beside 8 busy loops, and beside 2 disk writers, then
# stop the sampler and print the summary.
set -uo pipefail
out=$RUNNER_TEMP/bazel-bep/contention
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
stamp() { printf '%s %s\n' "$(date +%s.%N)" "$1" >> "$out/events"; }
case $1 in
  start)
    mkdir -p "$out"
    sudo -n sysctl -w kernel.task_delayacct=1 > /dev/null 2>&1 || echo 'probe: delay accounting not set'
    stamp 'beside step start'
    setsid nohup python3 -I "$here/probe-contention.py" "$out" "$2" > "$out/sampler.log" 2>&1 < /dev/null &
    ;;
  post)
    rules=$RUNNER_TEMP/probe-rules.jsonl
    if [[ ! -s $out/tree || ! -s $rules ]]; then
      echo 'probe: no tree or rules from the beside step (UNKNOWN)'
    else
      tree=$(< "$out/tree")
      (cd "$tree" && go version && go env GOROOT GOTOOLCHAIN GOVERSION GOMODCACHE) 2>&1
      run() {
        local name=$1 status=0
        stamp "$name start"
        (cd "$tree" && timeout 600 python3 bazel/go/go_name_lists.py --rules "$rules" \
          --findings "$out/$name.findings" > "$out/$name.out" 2> "$out/$name.err") || status=$?
        stamp "$name end $status"
        echo "probe: $name exit $status"
      }
      run alone1
      run alone2
      loops=()
      for _ in 1 2 3 4 5 6 7 8; do
        setsid python3 -c 'while True: pass' & loops+=("$!")
      done
      run cpu8
      for pid in "${loops[@]}"; do kill -- "-$pid" 2> /dev/null; done
      writers=()
      for n in 1 2; do
        setsid bash -c 'while :; do dd if=/dev/zero of="$0" bs=1M count=2048 conv=fsync status=none; done' \
          "$RUNNER_TEMP/probe-dd.$n" & writers+=("$!")
      done
      sleep 5
      run io2
      for pid in "${writers[@]}"; do kill -- "-$pid" 2> /dev/null; done
      sleep 1
      rm -f -- "$RUNNER_TEMP"/probe-dd.*
    fi
    touch "$out/stop"
    for _ in $(seq 1 20); do [[ -s $out/procs.json ]] && break; sleep 1; done
    python3 -I "$here/probe-contention-summary.py" "$out" || echo 'probe: summary failed'
    ;;
esac
exit 0
