#!/usr/bin/env bash
# H supplies the selection, base, runtime, bootstrap and native readers; caller edits are not inputs.
# Known native failure stays exit 1 across incomplete work; complete pass is 0, incomplete is 3.
exec >&2
if [ "$#" -ne 2 ]; then
  echo 'usage: bazel/prepush.sh <commit> <default-branch-ref>'
  exit 2
fi
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES \
  GIT_COMMON_DIR GIT_PREFIX GIT_CONFIG_PARAMETERS
export PYTHONDONTWRITEBYTECODE=1
PREPUSH_GIT_COMMAND=$(command -v git) || exit 3
PREPUSH_RM_COMMAND=$(command -v rm) || exit 3
export PREPUSH_GIT_COMMAND PREPUSH_RM_COMMAND
bounded_git() { timeout -k 1 3 "$PREPUSH_GIT_COMMAND" "$@"; }
root=$(bounded_git rev-parse --show-toplevel) && [ -n "$root" ] || {
  echo 'prepush: INCOMPLETE: the caller has no readable working repository'
  exit 3
}
head=$(bounded_git rev-parse --verify --quiet --end-of-options "$1^{commit}") && [ -n "$head" ] || {
  echo 'prepush: INCOMPLETE: the pushed object names no readable commit'
  exit 3
}
echo "prepush: H=$head"
scratch=$(mktemp -d "${PREPUSH_SCRATCH_PARENT:-${TMPDIR:-/tmp}}/prepush.XXXXXX") && [ -n "$scratch" ] || {
  echo 'prepush: INCOMPLETE: no scratch directory could be made; nothing removed'
  exit 3
}
case "$scratch" in /*) ;; *) scratch="$PWD/$scratch" ;; esac
child=
consumer_started=false
preserve_scratch=false
cleanup() {
  local result=$? physical common entry gitdir owned cleanup_failed=false
  physical=$(cd "$scratch" && pwd -P) && [ -n "$physical" ] || {
    echo "prepush: INCOMPLETE: scratch physical path unreadable; left $scratch"
    [ "$result" -ne 0 ] || exit 3
    return
  }
  common=$(bounded_git -C "$root" rev-parse --path-format=absolute --git-common-dir) && [ -n "$common" ] || {
    echo "prepush: INCOMPLETE: Git common directory unreadable; left $scratch"
    [ "$result" -ne 0 ] || exit 3
    return
  }
  for entry in "$common"/worktrees/*; do
    [ -f "$entry/gitdir" ] || continue
    IFS= read -r gitdir < "$entry/gitdir" || continue
    case "$gitdir" in
      "$scratch"/worktrees/*/.git | "$physical"/worktrees/*/.git)
        owned=${gitdir%/.git}
        timeout -k 1 60 "$PREPUSH_GIT_COMMAND" -C "$root" worktree remove --force --force "$owned" || true
        if ! timeout -k 1 3 "$PREPUSH_RM_COMMAND" -rf -- "$entry"; then
          echo "prepush: INCOMPLETE: registration left $entry"
          cleanup_failed=true
        fi
        ;;
    esac
  done
  if [ "$preserve_scratch" = true ] || [ -e "$scratch/retain" ] ||
    { [ "$consumer_started" = true ] && [ ! -e "$scratch/aggregation-complete" ]; }; then
    echo "prepush: recovery scratch retained: $scratch (groups/*/ordinary/native-failures)"
  elif ! timeout -k 1 60 "$PREPUSH_RM_COMMAND" -rf -- "$scratch"; then
    echo "prepush: INCOMPLETE: scratch left $scratch"
    cleanup_failed=true
  fi
  if [ "$result" -eq 0 ] && [ "$cleanup_failed" = true ]; then exit 3; fi
}
known_failure() {
  local marker
  for marker in "$scratch"/groups/*/ordinary/native-failures; do
    [ ! -f "$marker" ] || [ ! -s "$marker" ] || return 0
  done
  for marker in "$scratch"/groups/*/ordinary/unrecorded-failure; do
    [ ! -e "$marker" ] || return 0
  done
  [ -f "${PREPUSH_FAILURE_MARKER:-$scratch/native-failures}" ] &&
    [ -s "${PREPUSH_FAILURE_MARKER:-$scratch/native-failures}" ]
}
stop() {
  local status=0
  trap '' INT TERM HUP
  preserve_scratch=true
  touch "$scratch/retain" || true
  if [ -n "$child" ]; then
    kill -TERM "$child" 2>/dev/null || true
    wait "$child" || status=$?
  fi
  echo 'prepush: INCOMPLETE: interrupted; native records remain available for recovery'
  [ "$consumer_started" != true ] || [ "$status" -ne 1 ] || exit 1
  known_failure && exit 1
  exit 3
}
trap cleanup EXIT
trap stop INT TERM HUP
mkdir -p "$scratch/worktrees" "$scratch/bounded" "$scratch/groups" "$scratch/tmp" || exit 3
printf '%s\n' "$head" > "$scratch/head" || exit 3
echo "prepush: scratch=$scratch"
timeout -k 1 60 "$PREPUSH_GIT_COMMAND" -C "$root" worktree add --quiet --detach "$scratch/worktrees/head" "$head" &
child=$!
wait "$child"
status=$?
child=
if [ "$status" -ne 0 ]; then
  echo "prepush: INCOMPLETE: private H worktree preparation exited $status"
  exit 3
fi
bounded_timeout=$(command -v timeout) || exit 3
printf '#!/usr/bin/env bash\nbound=3\ncase " $* " in *" worktree add "*|*" worktree remove "*) bound=60 ;; esac\nexec %q -k 1 "$bound" %q "$@"\n' \
  "$bounded_timeout" "$PREPUSH_GIT_COMMAND" > "$scratch/bounded/git"
printf '#!/usr/bin/env bash\nexec %q -k 1 3 %q "$@"\n' \
  "$bounded_timeout" "$PREPUSH_RM_COMMAND" > "$scratch/bounded/rm"
chmod +x "$scratch/bounded/git" "$scratch/bounded/rm" || exit 3
export PATH="$scratch/bounded:$PATH"
consumer_started=true
timeout -k 20 215 python3 "$scratch/worktrees/head/bazel/prepush.py" "$scratch" "$head" "$2" &
child=$!
wait "$child"
status=$?
child=
case "$status" in
  0 | 1 | 3) ;;
  *) echo "prepush: INCOMPLETE: consumer process ended with status $status"; status=3 ;;
esac
if [ "$status" -ne 1 ] && known_failure; then
  echo 'prepush: FAIL: native failure evidence survives the incomplete run'
  status=1
fi
exit "$status"
