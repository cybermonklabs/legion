#!/bin/sh
# The stand-in check:fast of the push step's harness (packages/daemon/internal/leakguard/prepush_step_test.go),
# which mise.toml beside it runs. The harness reads each run back from the directory this makes
# under PREPUSH_STANDIN_LOG, a directory of the test's that the test names on the push: the push
# step's script takes PREPUSH_DIR and the eight Git context variables out of a task's environment
# and nothing else, so a variable the push carries reaches the task.
#
# Each run first writes the sentinel PREPUSH_STANDIN_LOG/sentinel, which a push the step must not
# check leaves absent. It then writes, in a directory of its own, its arguments ($0 first) and its
# environment, each entry ended by a NUL byte, its working directory, the commit of its worktree,
# and its process: its pid, its process group and its session, the fifth and sixth fields of its
# /proc stat. It then appends that directory to PREPUSH_STANDIN_LOG/runs, one line a run, in the
# order the runs came.
#
# Then, for a tree that holds:
#   - PUSHLOCAL, it makes a repository whose every remote is local, the bare repository that
#     PREPUSH_STANDIN_LOCAL names, and pushes a commit of its own from it, through the wrappers in
#     PREPUSH_STANDIN_WRAPPERS first on its PATH, as a pod's shell has them, with the client
#     PREPUSH_STANDIN_CLIENT names (git or jj). That commit holds this file and mise.toml and no
#     PUSHLOCAL, so a push step that ran for that push would record one more run and no more. What
#     the push printed goes to nested.out in the run's directory, and a push that failed fails the
#     run;
#   - STUBBORN, it starts a child that ignores SIGTERM, in this task's process group, which sleeps
#     300 s, and writes its pid to stubborn in the run's directory;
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
printf '%s\0' "$0" "$@" >"$run/args"
env -0 >"$run/env"
pwd >"$run/pwd"
git rev-parse HEAD >"$run/head" 2>&1
group() {
  echo "$3 $4"
}
stat=$(cat /proc/$$/stat)
fields=${stat##*)}
# shellcheck disable=SC2086 # the stat's fields after the command's name, one word each
echo "$$ $(group $fields)" >"$run/process"
echo "$run" >>"$PREPUSH_STANDIN_LOG/runs"

if [ -e PUSHLOCAL ]; then
  src=$PWD
  nested=$(mktemp -d) || exit 96
  (
    set -e
    PATH=$PREPUSH_STANDIN_WRAPPERS:$PATH
    export PATH
    cd "$nested"
    case $PREPUSH_STANDIN_CLIENT in
      git)
        git init -q -b nested repo
        cd repo
        cp "$src/mise.toml" "$src/check-fast.sh" .
        git remote add origin "$PREPUSH_STANDIN_LOCAL"
        git add mise.toml check-fast.sh
        git commit -q -m 'the stand-in run of PUSHLOCAL commits this'
        git push origin HEAD:refs/heads/nested
        ;;
      jj)
        jj git init --colocate repo
        cd repo
        cp "$src/mise.toml" "$src/check-fast.sh" .
        jj git remote add origin "$PREPUSH_STANDIN_LOCAL"
        jj commit -m 'the stand-in run of PUSHLOCAL commits this'
        jj bookmark create nested -r @-
        jj git push -b nested
        ;;
      *)
        echo "PREPUSH_STANDIN_CLIENT is '$PREPUSH_STANDIN_CLIENT', not git or jj" >&2
        exit 1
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
