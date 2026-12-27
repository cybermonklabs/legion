#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT

mkdir "$scratch/bin"
cat > "$scratch/bin/bazel" <<'BAZEL'
#!/usr/bin/env bash
echo 'from bazel' >&2
case $CASE in
  stops-on-term) exec sleep 60 ;;
  ignores-term)
    trap '' TERM
    while :; do sleep 0.1; done
    ;;
  killed-before-the-deadline) kill -KILL $$ ;;
  timeout-terminated-before-the-deadline)
    trap '' TERM
    kill -TERM "$PPID"
    while :; do sleep 0.1; done
    ;;
  killed-after-the-deadline)
    trap 'kill -KILL $$' TERM
    while :; do sleep 0.1; done
    ;;
  returns-*) exit "${CASE#returns-}" ;;
esac
BAZEL
chmod +x "$scratch/bin/bazel"

run_case() {
  export CASE=$1 SECONDS_LEFT=$2 RUNNER_TEMP=$scratch/$1 PATH=$scratch/bin:$PATH
  export TESTED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
  unset BEP_DIR LEGION_BASE_SHA
  mkdir "$RUNNER_TEMP"
  bash -c '
    source "$1/ci-build-and-test.sh"
    ci_bazel_prepare "$SECONDS_LEFT"
    ci_bazel_run test //demo || true
    record fixture unit-1
  ' bash "$script_dir" > "$RUNNER_TEMP/log" 2>&1
}

want=(
  'stops-on-term 4 timed_out 124'
  'ignores-term 4 timed_out 137'
  'killed-before-the-deadline 60 interrupted 137'
  'timeout-terminated-before-the-deadline 4 interrupted 137'
  'killed-after-the-deadline 4 interrupted 137'
  'returns-124 60 interrupted 124'
  'returns-137 60 interrupted 137'
  'returns-3 60 exited 3'
)
pids=()
for row in "${want[@]}"; do
  read -r name seconds _ <<< "$row"
  run_case "$name" "$seconds" &
  pids+=("$!")
done

failed=0
for index in "${!want[@]}"; do
  read -r name _ termination status <<< "${want[index]}"
  log=$scratch/$name/log
  if ! wait "${pids[index]}"; then
    echo "FAIL $name: the script failed"
    cat "$log"
    failed=1
    continue
  fi
  got=$(python3 -c 'import json, sys; r = json.load(open(sys.argv[1])); print(r["termination"], r["exit_code"])' \
    "$scratch/$name/bazel-bep/ci-failed-targets.json")
  if [[ $got != "$termination $status" ]]; then
    echo "FAIL $name: recorded $got, want $termination $status"
    failed=1
  fi
  if ! grep -qx 'from bazel' "$log"; then
    echo "FAIL $name: Bazel's own standard error is not in the log"
    failed=1
  fi
  signals=$scratch/$name/ci-build-and-test/deadline-signals
  if [[ ! -f $signals ]] || grep -q 'from bazel' "$signals"; then
    echo "FAIL $name: the timeout's signals are not in a file of their own"
    failed=1
  fi
done
(( failed == 0 )) && echo "PASS: ${#want[@]} endings"
exit "$failed"
