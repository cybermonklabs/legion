#!/bin/sh
# shellcheck shell=sh disable=SC3043 # `local`: dash, busybox ash and bash all have it

ci_log_token() {
  local hex
  hex=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n') || return 1
  if [ "${#hex}" -ne 32 ]; then
    echo "ci_log_token: read ${#hex} hex characters from /dev/urandom, not 32" >&2
    return 1
  fi
  printf '%s\n' "$hex"
}

_ci_log_token_ok() {
  case $1 in
    '' | *[!0-9a-f]*) return 1 ;;
  esac
  [ "${#1}" -eq 32 ]
}

ci_log_block_open() {
  if ! _ci_log_token_ok "${1-}"; then
    echo "ci_log_block_open: '${1-}' is not a token from ci_log_token" >&2
    return 2
  fi
  printf '\n::stop-commands::%s\n' "$1" >&2
}

ci_log_block_close() {
  if ! _ci_log_token_ok "${1-}"; then
    echo "ci_log_block_close: '${1-}' is not a token from ci_log_token" >&2
    return 2
  fi
  printf '\n::%s::\n' "$1" >&2
}

ci_log_guard() {
  if [ "$#" -eq 0 ]; then
    echo "ci_log_guard: no command to run" >&2
    return 2
  fi
  ci_log_guard_stderr "$@" >&2
}

ci_log_guard_stderr() {
  local token status
  if [ "$#" -eq 0 ]; then
    echo "ci_log_guard_stderr: no command to run" >&2
    return 2
  fi
  token=$(ci_log_token) || return 1
  ci_log_block_open "$token" || return 1
  "$@" && status=0 || status=$?
  ci_log_block_close "$token" || return 1
  return "$status"
}

ci_log_first_line() {
  head -n 1 "$@" | tr '\r' ' '
}
