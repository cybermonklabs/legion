#!/bin/sh
# The stand-in check of the push step's harness (packages/daemon/internal/leakguard/prepush_step_test.go),
# which every commit the harness pushes holds at its root: the work of the check `check` of the
# commit's standin/checks, which the stand-in bazel/prepush.sh (prepush.sh beside this file in
# testdata, bazel/prepush.sh in the commit) runs from the root of its private worktree, in a
# process group of its own, with the environment the push step started that script with. The
# harness reads each run back from the directory this makes under PREPUSH_STANDIN_LOG, a directory
# the test names on the push.
#
# Each run first writes the sentinel PREPUSH_STANDIN_LOG/sentinel, which a push the step must not
# check leaves absent. It then writes, in a directory of its own, its environment, each entry ended
# by a NUL byte, its working directory, the directory its own file is in, read through every link
# to it (source: the worktree the check came from), the commit that worktree holds (head), what its
# HEAD names (ref, HEAD for a detached one) and the common git directory of the repository it is a
# worktree of (common), and its process: its pid, its process group and its session, the fifth and
# sixth fields of its /proc stat. It then appends that directory to PREPUSH_STANDIN_LOG/runs, one
# line a run, in the order the runs came.
#
# Then, for a tree that holds:
#   - PUSHLOCAL, it makes a repository whose every remote is local, the bare repository that
#     PREPUSH_STANDIN_LOCAL names, and pushes a commit of its own from it, through the wrappers in
#     PREPUSH_STANDIN_WRAPPERS first on its PATH, as a pod's shell has them, with the client
#     PREPUSH_STANDIN_CLIENT names (git or jj). That commit holds every file of this commit's tree
#     but PUSHLOCAL, so a push step that ran for that push would record one more run and no more.
#     What the push printed goes to nested.out in the run's directory, and a push that failed
#     fails the run;
#   - STUBBORN, it starts a child that ignores SIGTERM, in this check's process group, which sleeps
#     300 s, and writes its pid to stubborn in the run's directory;
#   - WRAPPER, it starts a child in this check's process group in the shape of Bazel's
#     process-wrapper: the child runs a grandchild, a sleep of 300 s, in a session of its own
#     (setsid), which no signal to this check's session reaches, writes the grandchild's pid to
#     wrapped in the run's directory once that session is the grandchild's, and waits; only on
#     SIGTERM does it kill the grandchild's process group and exit, as process-wrapper ends the
#     session of its action. The check waits for wrapped, at most 5 s, and neither process holds its
#     output open;
#   - SIGNALME, it writes signal-me in the run's directory and waits 300 s for a signal of the
#     test's, which the test sends to the process group "process" names;
#   - EXIT, it exits with the status the file holds;
#   - HOLD, it waits for the file PREPUSH_STANDIN_RELEASE names to be there;
#   - NOGITFILE, it deletes its worktree's .git file, as a removal the bound's kill stopped part way
#     leaves it;
#   - STALL, it sleeps 300 s, ignoring SIGTERM where the tree also holds IGNORETERM and otherwise
#     ending at once on it;
#   - FAIL, it exits 1, and otherwise 0.
set -u
: >"$PREPUSH_STANDIN_LOG/sentinel"
run=$(mktemp -d "$PREPUSH_STANDIN_LOG/run.XXXXXX") || exit 97
env -0 >"$run/env"
pwd >"$run/pwd"
src=$(dirname "$(readlink -f "$0")")
echo "$src" >"$run/source"
git -C "$src" rev-parse HEAD >"$run/head" 2>&1
git -C "$src" rev-parse --symbolic-full-name HEAD >"$run/ref" 2>&1
git -C "$src" rev-parse --path-format=absolute --git-common-dir >"$run/common" 2>&1
group() {
  echo "$3 $4"
}
stat=$(cat /proc/$$/stat)
fields=${stat##*)}
# shellcheck disable=SC2086 # the stat's fields after the command's name, one word each
echo "$$ $(group $fields)" >"$run/process"
echo "$run" >>"$PREPUSH_STANDIN_LOG/runs"

if [ -e PUSHLOCAL ]; then
  nested=$(mktemp -d) || exit 96
  (
    set -e
    PATH=$PREPUSH_STANDIN_WRAPPERS:$PATH
    export PATH
    cd "$nested"
    case $PREPUSH_STANDIN_CLIENT in
      git) git init -q -b nested repo ;;
      jj) jj git init --colocate repo ;;
      *)
        echo "PREPUSH_STANDIN_CLIENT is '$PREPUSH_STANDIN_CLIENT', not git or jj" >&2
        exit 1
        ;;
    esac
    cd repo
    git -C "$src" archive HEAD | tar -xf -
    rm -f PUSHLOCAL
    case $PREPUSH_STANDIN_CLIENT in
      git)
        git remote add origin "$PREPUSH_STANDIN_LOCAL"
        git add -A
        git commit -q -m 'the stand-in run of PUSHLOCAL commits this'
        git push origin HEAD:refs/heads/nested
        ;;
      jj)
        jj git remote add origin "$PREPUSH_STANDIN_LOCAL"
        jj commit -m 'the stand-in run of PUSHLOCAL commits this'
        jj bookmark create nested -r @-
        jj git push -b nested
        ;;
    esac
  ) >"$run/nested.out" 2>&1 || exit 1
fi

if [ -e STUBBORN ]; then
  (
    trap '' TERM
    exec sleep 300
  ) &
  echo "$!" >"$run/stubborn"
fi
if [ -e WRAPPER ]; then
  (
    setsid sleep 300 &
    action=$!
    trap 'kill -s KILL -- "-$action"; exit' TERM
    # shellcheck disable=SC2086 # the stat's fields after the command's name, one word each
    until stat=$(cat "/proc/$action/stat" 2>/dev/null) && fields=${stat##*)} && [ "$(group $fields)" = "$action $action" ]; do
      sleep 0.05
    done
    echo "$action" >"$run/wrapped"
    sleep 300 &
    wait
  ) </dev/null >/dev/null 2>&1 &
  n=0
  until [ -s "$run/wrapped" ] || [ "$n" -ge 100 ]; do
    n=$((n + 1))
    sleep 0.05
  done
fi
if [ -e SIGNALME ]; then
  : >"$run/signal-me"
  exec sleep 300
fi
if [ -e EXIT ]; then
  exit "$(cat EXIT)"
fi
if [ -e HOLD ]; then
  while [ ! -e "$PREPUSH_STANDIN_RELEASE" ]; do
    sleep 0.2
  done
fi
if [ -e NOGITFILE ]; then
  rm -f .git
fi
if [ -e STALL ]; then
  if [ -e IGNORETERM ]; then
    trap '' TERM
  fi
  sleep 300
fi
test ! -e FAIL
