# Diagnostic shell observer. Never replace the observed command's status.
declare -a diag_open=()

diag_fault() {
  printf 'observer-fault pid=%s stage=%s detail=%s\n' "$BASHPID" "$1" "$2" >>"$LEGION_DIAG_OUT/observer-faults.log" 2>/dev/null || :
  return 0
}

diag_capture() {
  local directory=$LEGION_DIAG_OUT
  # Refuse to append another attempt's runner streams; leave streams unchanged.
  if ! (set -C; : >"$directory/runner.stdout.partial" && : >"$directory/runner.stderr.partial"); then
    diag_fault capture exclusive-file-creation-failed
    return 0
  fi
  exec > >(tee -p -a "$directory/runner.stdout.partial") 2> >(tee -p -a "$directory/runner.stderr.partial" >&2)
  return 0
}

diag_mark() {
  local status=0
  python3 "$LEGION_DIAG_PACKAGE/probe.py" mark "$1" "$2" "$3" "$BASHPID" || status=$?
  if [ "$status" -ne 0 ]; then diag_fault "$2" "marker-exit-$status"; fi
  return 0
}

diag_enter() {
  diag_mark begin "$1" pending
  diag_open+=("$1")
  return 0
}

diag_leave() {
  local index=$((${#diag_open[@]} - 1))
  if [ "$index" -lt 0 ] || [ "${diag_open[$index]}" != "$1" ]; then
    diag_fault "$1" stage-nesting-mismatch
    return 0
  fi
  diag_mark end "$1" "$2"
  unset 'diag_open[index]'
  return 0
}

diag_exit() {
  local status=$1 index
  while [ "${#diag_open[@]}" -gt 0 ]; do
    index=$((${#diag_open[@]} - 1))
    diag_mark shell-exit "${diag_open[$index]}" "$status"
    unset 'diag_open[index]'
  done
  return 0
}
