#!/usr/bin/env bash
# The Bazel launcher sources this; a direct CI step reads its NUL-separated argv.
# Nothing here resolves a package script. Every capped run names a case timeout: the
# call's own --timeout, held to 60 s, or, where the call names none, the 60 s cap held
# to what is left of the target's budget (LEGION_DEADLINE_END, which bazel/sh/deadline.sh
# or else bazel/bun/runner.sh exports). The post-run checker does not inherit the native
# timer.
bun_case_timeout_args() {
  local arg left timeout=60000 explicit=false
  capped_args=()
  while [ "$#" -gt 0 ]; do
    arg=$1
    shift
    case "${arg%%=*}" in
      --retry|--rerun-each|--reporter|--reporter-outfile|--dots|--test-worker|--config|-c|--cwd|--)
        printf 'Bun case cap: %s is not allowed in a capped Bun run\n' "$arg" >&2
        return 2 ;;
      --timeout)
        if [[ "$arg" == *=* ]]; then timeout=${arg#*=}
        else timeout=${1:-}; if [ "$#" -gt 0 ]; then shift; fi
        fi
        [[ "$timeout" =~ ^[1-9][0-9]{0,9}$ ]] && ((timeout < 4294967296)) ||
          { printf 'Bun case cap: --timeout must be a positive integer literal, got %s\n' "$timeout" >&2; return 2; }
        explicit=true ;;
      -t|--test-name-pattern|--preload|--path-ignore-patterns|--timings|--shard|--seed|--max-concurrency|--parallel-delay)
        capped_args+=("$arg")
        if [[ "$arg" != *=* ]]; then
          [ "$#" -gt 0 ] || { printf 'Bun case cap: %s requires a value\n' "$arg" >&2; return 2; }
          capped_args+=("$1")
          shift
        fi ;;
      *) capped_args+=("$arg") ;;
    esac
  done
  if ((timeout > 60000)); then timeout=60000; fi
  if [ "$explicit" = false ] && [ -n "${LEGION_DEADLINE_END:-}" ]; then
    # Without this the call names no timeout, Bun applies its own 5000 ms and the shared
    # wait of packages/test-fixtures gives up at 4000 ms. What is left of the target's
    # budget now, read as bazel/go/wrapper.sh:153-155 reads it for a Go binary's
    # -test.timeout: the remainder already counts what the runner spent copying the
    # runfiles and placing node_modules, so no fixed room is taken off it. date reads
    # whole seconds, so this can be up to a second more than is left. --timeout bounds
    # each case from that case's own start, not the run, so Bun's kill of a case comes
    # after the end by however long after this reading the case started; it is the shared
    # wait, which reads the same end and holds each row to it, that names what a late row
    # waited for before the TERM. A run with no end, outside Bazel, keeps the 60 s cap.
    left=$(((LEGION_DEADLINE_END - $(date +%s)) * 1000))
    if ((left < timeout)); then timeout=$((left > 0 ? left : 1)); fi
  fi
  capped_args+=("--timeout=$timeout")
  # The runner exports it for bazel/bun/case-caps.ts, which times each row's own limit by it.
  case_timeout_ms=$timeout
}

if [[ "${BASH_SOURCE[0]}" = "$0" ]]; then
  bun_case_timeout_args "$@" || exit $?
  if [ "${#capped_args[@]}" -gt 0 ]; then printf '%s\0' "${capped_args[@]}"; fi
fi
