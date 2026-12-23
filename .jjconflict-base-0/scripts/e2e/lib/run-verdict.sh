# shellcheck shell=bash

run_ended=''

run_end() { run_ended=1; }

run_passed() { [ "$1" -eq 0 ] && [ -n "$run_ended" ]; }

run_status() {
  if [ "$1" -ne 0 ] || run_passed "$1"; then
    echo "$1"
  else
    echo 1
  fi
}

run_verdict() {
  if run_passed "$1"; then
    echo "$2"
    exit 0
  fi
  [ "$1" -ne 0 ] ||
    echo "the run stopped before its end, by a signal or an exit of its own: its status 0 is no pass" >&2
  echo "$3" >&2
  exit "$(run_status "$1")"
}
