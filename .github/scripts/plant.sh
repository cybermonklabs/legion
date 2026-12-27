#!/usr/bin/env bash
# Scratch only, never merged: runs report-test-keys.sh with one fault planted, and takes it away again.
# usage: plant.sh <fault>
set -uo pipefail
fault=$1
target=//packages/envoy/internal/cistore:cistore_test
real=$(command -v bazel)
work="$RUNNER_TEMP/plant-$fault"
mkdir -p "$work"
undo=true
trap 'eval "$undo"; rm -rf -- "$work"' EXIT
printf '\n---\nPlanted: %s\n\n' "$fault" >> "$GITHUB_STEP_SUMMARY"

free() { df -B1 --output=avail "$RUNNER_TEMP" | tail -1; }

# The real Bazel, but for the testkeys that it "builds": that is the script $work/tool.
stand_in() {
  cat > "$work/bazel" << EOF
#!/usr/bin/env bash
for word in "\$@"; do
  case \$word in --script_path=*) cp -- "$work/tool" "\${word#*=}"; chmod +x "\${word#*=}"; exit 0 ;; esac
done
exec "$real" "\$@"
EOF
  chmod +x "$work/bazel"
  export BAZEL="$work/bazel"
}

# Leaves $1 bytes of the disk to the step.
fill() {
  fallocate -l "$(($(free) - $1))" "$work/ballast"
  undo="rm -f -- '$work/ballast'"
  echo "bytes free as the step starts: $(free)"
}

case $fault in
  crash)
    # shellcheck disable=SC2016
    printf '#!/usr/bin/env bash\necho "panic: planted" >&2\nkill -SEGV $$\n' > "$work/tool"
    stand_in
    ;;
  hang)
    printf '#!/usr/bin/env bash\nexec sleep 900\n' > "$work/tool"
    stand_in
    ;;
  last-minute)
    echo "seconds since the runner wrote the event file: $(($(date +%s) - $(stat -c %Y "$GITHUB_EVENT_PATH")))"
    cp -- "$GITHUB_EVENT_PATH" "$work/event.json"
    touch -d '-5940 seconds' "$work/event.json"
    export GITHUB_EVENT_PATH="$work/event.json"
    ;;
  # 1 GiB left: under the report's floor of 2 GB. At 1 MB left the runner itself died (run 52162731732).
  disk-low) fill 1073741824 ;;
  store-refuses)
    for port in 9092 9093; do
      sudo iptables -I OUTPUT -o lo -p tcp --dport "$port" -j REJECT --reject-with tcp-reset
      undo+="; sudo iptables -D OUTPUT -o lo -p tcp --dport $port -j REJECT --reject-with tcp-reset"
    done
    curl -sS -m 5 -o /dev/null http://127.0.0.1:9093/status || echo "the store refuses: curl exit $?"
    ;;
  store-silent)
    read -r pid _ < "$RUNNER_TEMP/bazel-remote.pid"
    kill -STOP "$pid"
    undo="kill -CONT $pid"
    curl -sS -m 5 -o /dev/null http://127.0.0.1:9093/status || echo "the store does not answer: curl exit $?"
    ;;
  none) ;;
  *)
    echo "no such fault: $fault" >&2
    exit 2
    ;;
esac
from=$SECONDS
bash .github/scripts/report-test-keys.sh "$target"
status=$?
echo "planted $fault: exit $status after $((SECONDS - from)) s"
exit "$status"
