#!/usr/bin/env bash
# Harness for bazel/tools/with-tools.sh's join of the closed cgroup, LEGION_TEST_NET_CGROUP, which
# .github/actions/setup-bazel/test-docker.sh makes and whose egress it closes. It runs the script as
# a with_tools_test's executable runs, over a runfiles tree of its own (TEST_SRCDIR) that holds the
# wrapped test and an image loader, each a stand-in that records what it saw, and over a stand-in
# root for /sys/fs/cgroup (WITH_TOOLS_CGROUP_ROOT) that holds the closed cgroup's cgroup.procs, an
# empty file:
#   closed-egress   a closed-egress test (LEGION_TEST_CLOSED_EGRESS) writes its pid to the named
#                   cgroup's cgroup.procs and runs the wrapped test as that same process, with its
#                   arguments and no Docker;
#   unset in CI     under CI=true, a closed-egress test with no LEGION_TEST_NET_CGROUP is refused by
#                   name, and the wrapped test does not run;
#   unset locally   without CI=true, it runs the wrapped test and joins nothing;
#   cannot join     a cgroup.procs it cannot write is refused by name, and the wrapped test does not
#                   run;
#   neither         a test that is neither closed-egress nor requires-docker joins nothing, though
#                   LEGION_TEST_NET_CGROUP is set;
#   requires-docker a requires-docker test joins the same cgroup, takes the test Docker as
#                   DOCKER_HOST, and runs its image's loader before the wrapped test.
#
# Run from anywhere: bash bazel/tools/with-tools.test.sh
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
. "$here/../../.github/scripts/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# The wrapped test records its pid, its arguments and DOCKER_HOST, and the loader that it ran, in
# the case's WITH_TOOLS_RECORD.
runfiles=$work/runfiles
mkdir -p "$runfiles/_main"
cat > "$runfiles/_main/wrapped.sh" << 'SH'
#!/usr/bin/env bash
echo "$$" > "$WITH_TOOLS_RECORD/pid"
echo "$*" > "$WITH_TOOLS_RECORD/args"
echo "${DOCKER_HOST-unset}" > "$WITH_TOOLS_RECORD/docker-host"
SH
cat > "$runfiles/_main/load.sh" << 'SH'
#!/usr/bin/env bash
echo loaded >> "$WITH_TOOLS_RECORD/loads"
SH
chmod +x "$runfiles/_main/wrapped.sh" "$runfiles/_main/load.sh"

closed=/job/legion-test-net/tests

# run <case> [<variable>=<value>...]: with-tools.sh with the arguments `first second`, nothing in its
# environment but PATH, the runfiles tree, the wrapped test, the case's record and cgroup root and
# the variables given; its stdout, stderr and exit status in $work/<case>.out, .err and .status.
run() {
  local name=$1 dir=$work/$1 status=0
  shift
  mkdir -p "$dir/record" "$dir/tmp" "$dir/cgroup$closed"
  : > "$dir/cgroup$closed/cgroup.procs"
  env -i PATH="$PATH" TEST_SRCDIR="$runfiles" TEST_TMPDIR="$dir/tmp" WITH_TOOLS_RECORD="$dir/record" \
    WITH_TOOLS_CGROUP_ROOT="$dir/cgroup" LEGION_WRAPPED_TEST=_main/wrapped.sh "$@" \
    bash "$here/with-tools.sh" first second > "$work/$name.out" 2> "$work/$name.err" || status=$?
  echo "$status" > "$work/$name.status"
}
# joined <case>: the pids written to the closed cgroup's cgroup.procs.
joined() { cat "$work/$1/cgroup$closed/cgroup.procs"; }
# ran <case>: the wrapped test's pid, or nothing where it did not run.
ran() { cat "$work/$1/record/pid" 2> /dev/null || true; }

echo "case: a closed-egress test"
run closed CI=true LEGION_TEST_CLOSED_EGRESS=true LEGION_TEST_NET_CGROUP=$closed
check "it exits 0" "$(is "$(< "$work/closed.status")" 0)"
check "the wrapped test runs, with the target's arguments" "$(is "$(cat "$work/closed/record/args" 2> /dev/null)" "first second")"
check "it writes its pid to the closed cgroup's cgroup.procs, and the wrapped test runs as that process" \
  "$(is "$(joined closed)" "$( [ -n "$(ran closed)" ] && ran closed)")"
check "it gives the test no Docker" "$(is "$(cat "$work/closed/record/docker-host" 2> /dev/null)" unset)"
check "it names the closed cgroup it joined on stderr, the test's log" "$(contains "$(< "$work/closed.err")" "with-tools.sh: this test runs in the closed cgroup $closed")"

echo "case: a closed-egress test in CI with no LEGION_TEST_NET_CGROUP"
run unset-ci CI=true LEGION_TEST_CLOSED_EGRESS=true
check "it exits 2" "$(is "$(< "$work/unset-ci.status")" 2)"
check "it names the variable" "$(contains "$(< "$work/unset-ci.err")" 'LEGION_TEST_NET_CGROUP')"
check "the wrapped test does not run" "$(is "$(ran unset-ci)" "")"

echo "case: a closed-egress test outside CI with no LEGION_TEST_NET_CGROUP"
run unset-local LEGION_TEST_CLOSED_EGRESS=true
check "it exits 0" "$(is "$(< "$work/unset-local.status")" 0)"
check "the wrapped test runs" "$(is "$( [ -n "$(ran unset-local)" ] && echo ran)" ran)"
check "it joins nothing" "$(is "$(joined unset-local)" "")"

echo "case: a closed-egress test whose cgroup it cannot join"
run missing CI=true LEGION_TEST_CLOSED_EGRESS=true LEGION_TEST_NET_CGROUP=/job/missing/tests
check "it exits 2" "$(is "$(< "$work/missing.status")" 2)"
check "it names the cgroup.procs it could not join" "$(contains "$(< "$work/missing.err")" "could not join .*/job/missing/tests/cgroup.procs")"
check "the wrapped test does not run" "$(is "$(ran missing)" "")"

echo "case: a test that is neither closed-egress nor requires-docker"
run neither CI=true LEGION_TEST_NET_CGROUP=$closed
check "it exits 0" "$(is "$(< "$work/neither.status")" 0)"
check "the wrapped test runs" "$(is "$( [ -n "$(ran neither)" ] && echo ran)" ran)"
check "it joins nothing" "$(is "$(joined neither)" "")"

echo "case: a requires-docker test"
run docker CI=true LEGION_TEST_IMAGES=_main/load.sh LEGION_TEST_DOCKER_HOST=unix:///test-docker.sock \
  LEGION_TEST_NET_CGROUP=$closed
check "it exits 0" "$(is "$(< "$work/docker.status")" 0)"
check "it joins the closed cgroup as the wrapped test's process" "$(is "$(joined docker)" "$( [ -n "$(ran docker)" ] && ran docker)")"
check "the test takes the test Docker as DOCKER_HOST" "$(is "$(cat "$work/docker/record/docker-host" 2> /dev/null)" unix:///test-docker.sock)"
check "its image's loader runs first" "$(is "$(cat "$work/docker/record/loads" 2> /dev/null)" loaded)"
check "it names the closed cgroup it joined on stderr, the test's log" "$(contains "$(< "$work/docker.err")" "with-tools.sh: this test runs in the closed cgroup $closed")"

summary "with-tools.sh joins the closed cgroup for a closed-egress test and a requires-docker test, refuses an unset cgroup in CI alone and one it cannot join, and joins nothing for any other test"
