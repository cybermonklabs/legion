#!/bin/sh
# shellcheck disable=SC3028 # BASH_SOURCE is read only when a Bash caller supplies it.
# POSIX sh has no BASH_SOURCE: set ci_log_command_dir to this directory before dot-sourcing.
# The local writer path is captured here so a later cd or PATH replacement cannot select another.
if [ -n "${BASH_SOURCE-}" ]; then
  _ci_log_command_local_writer=$(CDPATH= cd "$(dirname "$BASH_SOURCE")" && pwd) || return 1
  _ci_log_command_local_writer=$_ci_log_command_local_writer/ci-log-command
elif [ -n "${ci_log_command_dir-}" ]; then
  _ci_log_command_local_writer=$(CDPATH= cd "$ci_log_command_dir" && pwd) || return 1
  _ci_log_command_local_writer=$_ci_log_command_local_writer/ci-log-command
else
  _ci_log_command_local_writer=
fi

ci_log_command() {
  if [ -n "${CI_LOG_STEP_TOKEN_FILE-}" ]; then
    case ${CI_LOG_STEP_WRITER-} in
    /*) ;;
    *)
      printf '%s\n' 'ci_log_command: CI_LOG_STEP_WRITER must name an absolute executable' >&2
      return 1
      ;;
    esac
    if [ ! -f "$CI_LOG_STEP_WRITER" ] || [ ! -x "$CI_LOG_STEP_WRITER" ]; then
      printf 'ci_log_command: CI_LOG_STEP_WRITER=%s is not executable\n' "$CI_LOG_STEP_WRITER" >&2
      return 1
    fi
    "$CI_LOG_STEP_WRITER" "$@" || return "$?"
  else
    if [ -z "$_ci_log_command_local_writer" ]; then
      printf '%s\n' 'ci_log_command: missing source directory; POSIX sh requires ci_log_command_dir' >&2
      return 1
    fi
    "$_ci_log_command_local_writer" "$@" || return "$?"
  fi
}
