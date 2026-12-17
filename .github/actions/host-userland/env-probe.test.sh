#!/usr/bin/env bash
# env-probe.test.sh <value>: env_probe_test, which probe.sh runs in leg 1 of each host class. It
# passes only where LEGION_USERLAND_PROBE reached this test (probe.sh's --test_env) and the action
# whose output it reads (:env_probe_action, through --action_env) as <value>, which probe.sh set
# in its own step, and where both ran in the leg's userland container, whose /etc/legion-userland
# names it (.github/host-leg/host-leg.Dockerfile): the step's environment crossed run.sh into the
# container, and the Bazel server there handed it on. Each refusal names what was missing.
set -euo pipefail
want=${1:?usage: env-probe.test.sh <value>}
action=.github/actions/host-userland/env-probe-action.txt
fail() {
  echo "env_probe_test: $*" >&2
  exit 1
}
[ -n "${LEGION_USERLAND_PROBE+set}" ] || fail "LEGION_USERLAND_PROBE did not reach the test (--test_env)"
[ "$LEGION_USERLAND_PROBE" = "$want" ] || fail "the test read LEGION_USERLAND_PROBE=$LEGION_USERLAND_PROBE, not $want"
read -r got where < "$action" || fail "$action holds no line"
[ "$got" = "$want" ] || fail "the action read LEGION_USERLAND_PROBE=$got, not $want (--action_env)"
[ "$where" = host-leg ] || fail "the action ran in $where, not in the host-leg userland"
here=$(cat /etc/legion-userland 2> /dev/null || echo runner)
[ "$here" = host-leg ] || fail "the test ran in $here, not in the host-leg userland"
echo "env_probe_test: LEGION_USERLAND_PROBE=$want reached the test and its action, both in the host-leg userland"
