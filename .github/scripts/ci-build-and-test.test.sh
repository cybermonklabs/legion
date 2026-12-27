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
  killed-after-the-deadline)
    trap '' TERM
    (sleep 3.5; kill -KILL $$) &
    while :; do sleep 0.1; done
    ;;
  returns-*) exit "${CASE#returns-}" ;;
esac
BAZEL
chmod +x "$scratch/bin/bazel"

run_case() {
  export CASE=$1 RUNNER_TEMP=$scratch/$1 PATH=$scratch/bin:$PATH
  export TESTED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
  unset BEP_DIR LEGION_BASE_SHA
  mkdir "$RUNNER_TEMP"
  bash -c '
    source "$1/ci-build-and-test.sh"
    ci_bazel_prepare 2
    ci_bazel_run test //demo || true
    record fixture unit-1
  ' bash "$script_dir" > "$RUNNER_TEMP/log" 2>&1
}

want=(
  'stops-on-term timed_out 124'
  'ignores-term timed_out 137'
  'killed-before-the-deadline interrupted 137'
  'killed-after-the-deadline interrupted 137'
  'returns-124 interrupted 124'
  'returns-137 interrupted 137'
  'returns-3 exited 3'
)
pids=()
for row in "${want[@]}"; do
  run_case "${row%% *}" &
  pids+=("$!")
done

failed=0
for index in "${!want[@]}"; do
  read -r name termination status <<< "${want[index]}"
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
done
(( failed == 0 )) && echo "PASS: ${#want[@]} endings"
exit "$failed"
