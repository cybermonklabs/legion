#!/usr/bin/env bash
# Scratch only, never merged: time //:jj_pin_attestation_test on this tree, idle and beside a load
# in the same container, and profile it once through a copy of the harness that
# scratch-10266-profile.bash and scratch-10266-profile-report.py are spliced into. The load is four
# busy shell loops and a loop that writes a tar of the checkout (without .git) to the work disk,
# each in a process group of its own, started before and stopped after each loaded bazel test.
set -uo pipefail
usage="usage: scratch-10266-timing.sh <idle runs> <loaded runs> <profile|noprofile>"
idle=${1:?$usage}
loaded=${2:?$usage}
profile=${3:?$usage}

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
row=bazel
[ "$(uname -m)" != aarch64 ] || row=bazel-aarch64
bin=$(mktemp -d)
ci_tools_fetch "$row" "$bin/bazel" || exit 3
chmod 755 "$bin/bazel"
export PATH=$bin:$PATH

target=//:jj_pin_attestation_test
flags=(--config=ci --nocache_test_results --spawn_strategy=worker,processwrapper-sandbox,local)
testlogs=$(bazel info "${flags[@]}" bazel-testlogs) || exit 3
log_dir=$testlogs/jj_pin_attestation_test
scratch=$(mktemp -d)
echo "timing: $(uname -m), nproc $(nproc), cgroup cpu.max $(cat /sys/fs/cgroup/cpu.max 2>/dev/null || echo unknown), scratch on $(df -P "$scratch" | awk 'NR == 2 { print $1 }')"
bazel build "${flags[@]}" "$target" > "$scratch/build.log" 2>&1 || {
  tail -n 40 "$scratch/build.log"
  exit 3
}

failed=0
one_run() {
  local label=$1 status=0 line results
  shift
  rm -f "$log_dir/test.log"
  bazel test "${flags[@]}" "$@" "$target" > "$scratch/test.out" 2>&1 || status=$?
  line=$(grep -E "^$target " "$scratch/test.out" | tr -s ' ')
  results=$(grep -m 1 '^Results:' "$log_dir/test.log" 2>/dev/null || echo 'Results: none')
  echo "timing: $label: bazel test exited $status; ${line:-no result line}; $results"
  [ "$status" -eq 0 ] || {
    failed=1
    tail -n 30 "$scratch/test.out"
  }
}

load_pids=()
load_start() {
  local i
  for i in 1 2 3 4; do
    setsid bash -c 'while :; do :; done' &
    load_pids+=("$!")
  done
  setsid bash -c 'while :; do tar -cf "$1/tree.tar" --exclude=./.git . 2>/dev/null; done' _ "$scratch" &
  load_pids+=("$!")
}
load_stop() {
  local pid
  for pid in "${load_pids[@]}"; do
    kill -- "-$pid" 2>/dev/null
  done
  wait "${load_pids[@]}" 2>/dev/null
  load_pids=()
  rm -f "$scratch/tree.tar"
}
trap load_stop EXIT

for ((i = 1; i <= idle; i++)); do
  one_run "idle $i"
done
for ((i = 1; i <= loaded; i++)); do
  load_start
  one_run "loaded $i (4 busy loops and a tar loop)"
  load_stop
done

if [ "$profile" = profile ]; then
  harness=.github/scripts/jj-pin-attestation.test.sh
  cp -p "$harness" "$scratch/harness.orig"
  python3 - "$harness" .github/scripts/scratch-10266-profile.bash .github/scripts/scratch-10266-profile-report.py <<'PY' || exit 3
import sys

harness, helpers, report = sys.argv[1:]
with open(harness, encoding="utf-8") as handle:
    text = handle.read()
with open(helpers, encoding="utf-8") as handle:
    helpers = handle.read()
with open(report, encoding="utf-8") as handle:
    report = handle.read()


def once(old, new):
    global text
    if text.count(old) != 1:
        sys.exit(f"timing: {old!r} is in the harness {text.count(old)} times, not once")
    text = text.replace(old, new)


for name in ("run_case", "run_script", "rerun", "hide", "hide_rows", "archive"):
    once(f"\n{name}() {{\n", f"\n_{name}() {{\n")
once('source "$script_dir/../../bazel/sh/test-lib.sh"\n', 'source "$script_dir/../../bazel/sh/test-lib.sh"\n' + helpers)
once('chmod +x "$work/bin/gh"\n', 'chmod +x "$work/bin/gh"\nprofile_wrap_gh\n')
marks = text.count('\necho "case: ')
text = text.replace('\necho "case: ', '\ncase_mark "')
once("\nsummary \"", "\nprintf 'CASE\\t%s\\t%s\\n' \"$(profile_ms \"$profile_case_t0\")\" \"$PROFILE_CASE\" >> \"$profile_log\"\n"
     "python3 - \"$profile_log\" \"$(profile_ms \"$profile_start\")\" <<'PROFILE_REPORT'\n" + report + "PROFILE_REPORT\nsummary \"")
with open(harness, "w", encoding="utf-8") as handle:
    handle.write(text)
print(f"timing: the harness copy marks {marks} case groups")
PY
  one_run "profile, idle, case and step times only"
  grep '^PROFILE ' "$log_dir/test.log"
  one_run "profile, idle, with every python3, jq, sha256sum and gh start logged" --test_env=PROFILE_EXEC=1
  grep '^PROFILE ' "$log_dir/test.log"
  cp -p "$scratch/harness.orig" "$harness"
fi
bazel shutdown > /dev/null 2>&1
exit "$failed"
