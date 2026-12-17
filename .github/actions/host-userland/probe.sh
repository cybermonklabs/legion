#!/usr/bin/env bash
# probe.sh: the check that a host leg's userland container gets the leg's environment, which leg 1
# of each host class runs after its tests. Two runs of //.github/actions/host-userland:env_probe_test
# through the leg's bazel (bin/bazel, run.sh), each executed, with LEGION_USERLAND_PROBE as both a
# --test_env and an --action_env:
#   set    a value of this run alone, set in this step: the test must pass, which it does only
#          where it and its action read that value, both in the userland container;
#   unset  the variable unset: the test must fail, naming it, so the first run's pass is the
#          variable's doing and not a test that passes whatever it reads.
# It runs after the leg's tests because the two option sets are new to the leg's Bazel server, which
# then drops its analysis cache.
set -uo pipefail
target=//.github/actions/host-userland:env_probe_test
value="probe-${GITHUB_RUN_ID:-0}-${GITHUB_RUN_ATTEMPT:-0}-${GITHUB_JOB:-job}-$RANDOM"
options=(--config=ci --nocache_test_results --test_output=errors
  --test_env=LEGION_USERLAND_PROBE --action_env=LEGION_USERLAND_PROBE --test_arg="$value")
fail() {
  echo "::error::host-userland probe: $*" >&2
  exit 1
}

export LEGION_USERLAND_PROBE=$value
bazel test "${options[@]}" "$target" ||
  fail "with LEGION_USERLAND_PROBE=$value set in this step, $target failed: the variable did not reach the test or its action in the userland container (its log is above)"

unset LEGION_USERLAND_PROBE
status=0
out=$(bazel test "${options[@]}" "$target" 2>&1) || status=$?
printf '%s\n' "$out" | tail -n 20
[ "$status" -eq 3 ] ||
  fail "with LEGION_USERLAND_PROBE unset, bazel test exited $status, not 3 (tests failed): the test cannot tell a missing variable"
case $out in
  *"LEGION_USERLAND_PROBE did not reach the test"*) ;;
  *) fail "with LEGION_USERLAND_PROBE unset, $target failed without naming the variable" ;;
esac
echo "host-userland probe: LEGION_USERLAND_PROBE set in this step reached the test and its action in the userland container, and unset it failed the test by name"
