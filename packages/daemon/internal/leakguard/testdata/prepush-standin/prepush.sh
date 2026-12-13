#!/usr/bin/env bash
# The stand-in bazel/prepush.sh of the push step's harness
# (packages/daemon/internal/leakguard/prepush_step_test.go), which every commit the harness pushes
# holds as bazel/prepush.sh, unless a case takes it out. The push step runs it as
# `bash <copy> <commit> <ref>` from the root of the pushing repository's working tree, with the
# environment the step's contract names (packages/daemon/docker/githooks/prepush-check states that
# contract), and it does only what that contract lets such a script do:
#   - it reads the merge base of <commit> and <ref> under a 10-second timeout: a timeout prints
#     `prepush: INCOMPLETE: merge-base preparation exited 124` and exits 3, and no common history
#     prints `prepush: no B: <why>` and makes a run whose checks pass incomplete (status 3);
#   - it makes a private detached worktree of <commit> at
#     <PREPUSH_SCRATCH_PARENT>/prepush.<random>/worktrees/head and removes it when it ends, its git
#     worktree remove under a timeout of its own;
#   - a tree that holds PREPFAIL is a preparation that cannot finish: it prints an `error:` line
#     and `prepush: INCOMPLETE: the preparation exited 7`, and exits 3 before any check;
#   - it runs each check of the worktree's standin/checks, one `<name> <command>` a line, from the
#     worktree's root, all at once, each in a process group of its own (bash job control), with
#     PREPUSH_STANDIN_COMMIT, PREPUSH_STANDIN_REF and PREPUSH_STANDIN_BASE, its arguments and their
#     merge base; it forwards a SIGINT, SIGTERM or SIGHUP to those groups, removes its worktree and
#     exits 128 plus the signal;
#   - a check that did not exit 0, a signal's end among them, is a FAIL: it writes the record of
#     its group of checks, <scratch>/groups/1/native-failures, joins it into
#     PREPUSH_FAILURE_MARKER, prints `prepush: <name>: FAIL; status <status>` for each and exits 1.
#     A tree that holds HOLDGROUP stops after the group's record, and one that holds HOLDMARKER
#     after the marker, as a kill between a check's failure and the verdict leaves them: each writes
#     <PREPUSH_SCRATCH_PARENT>/recorded and sleeps 300 s.
set -u
commit=$1 ref=$2

base=$(timeout 10 git merge-base "$commit" "$ref")
status=$?
case $status in
  0) ;;
  1)
    base=
    echo "prepush: no B: $commit and $ref have no common history"
    ;;
  *)
    echo "prepush: INCOMPLETE: merge-base preparation exited $status"
    exit 3
    ;;
esac

scratch=$(mktemp -d "$PREPUSH_SCRATCH_PARENT/prepush.XXXXXX") || exit 3
worktree=$scratch/worktrees/head
top=$(pwd -P)
cleanup() {
  cd "$top" && timeout -k 1 3 git worktree remove --force --force "$worktree" 2>/dev/null
}
git worktree add --quiet --detach "$worktree" "$commit" || exit 3

if [ -e "$worktree/PREPFAIL" ]; then
  echo "error: the harness's preparation source answered 503"
  echo "prepush: INCOMPLETE: the preparation exited 7"
  cleanup
  exit 3
fi

pids=()
names=()
stop() {
  trap '' INT TERM HUP
  for pid in "${pids[@]}"; do
    kill -s "$1" -- "-$pid" 2>/dev/null
  done
  cleanup
  exit $((128 + $2))
}
trap 'stop INT 2' INT
trap 'stop TERM 15' TERM
trap 'stop HUP 1' HUP

set -m
export PREPUSH_STANDIN_COMMIT=$commit PREPUSH_STANDIN_REF=$ref PREPUSH_STANDIN_BASE=$base
while read -r name command; do
  [ -n "$name" ] || continue
  (cd -P "$worktree" && eval "exec $command") </dev/null &
  pids+=("$!")
  names+=("$name")
done <"$worktree/standin/checks"

failed=()
for i in "${!pids[@]}"; do
  wait "${pids[$i]}"
  status=$?
  [ "$status" -eq 0 ] || failed+=("${names[$i]} $status")
done

if [ "${#failed[@]}" -gt 0 ]; then
  mkdir -p "$scratch/groups/1"
  for entry in "${failed[@]}"; do
    printf '{"check":"%s","status":%s}\n' "${entry% *}" "${entry##* }"
  done >"$scratch/groups/1/native-failures"
  if [ -e "$worktree/HOLDGROUP" ]; then
    echo held >"$PREPUSH_SCRATCH_PARENT/recorded"
    sleep 300
  fi
  cat "$scratch/groups/1/native-failures" >>"$PREPUSH_FAILURE_MARKER"
  if [ -e "$worktree/HOLDMARKER" ]; then
    echo held >"$PREPUSH_SCRATCH_PARENT/recorded"
    sleep 300
  fi
  for entry in "${failed[@]}"; do
    echo "prepush: ${entry% *}: FAIL; status ${entry##* }"
  done
  cleanup
  exit 1
fi
cleanup
[ -n "$base" ] || exit 3
exit 0
