#!/usr/bin/env bash
# The Bazel launcher sources this; a direct CI step reads its NUL-separated argv.
# Nothing here resolves a package script or changes Bun's default unless it has
# an explicit --timeout. The post-run checker does not inherit the native timer.
bun_case_timeout_args() {
  local arg timeout=5000 explicit=false
  capped_args=()
  bun_timing_source='' bun_update_timings=false bun_sharded=false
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
      --update-timings)
        bun_update_timings=true ;;
      -t|--test-name-pattern|--preload|--path-ignore-patterns|--timings|--shard|--seed|--max-concurrency|--parallel-delay)
        if [[ "${arg%%=*}" = --timings && -z "$bun_timing_source" ]]; then
          if [[ "$arg" == *=* ]]; then bun_timing_source=${arg#*=}
          else bun_timing_source=${1:-}
          fi
        fi
        if [[ "${arg%%=*}" = --shard ]]; then bun_sharded=true; fi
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
  if [ "$explicit" = true ]; then capped_args+=("--timeout=$timeout"); fi
  if [[ -n "${timing_report:-}" ]]; then
    capped_args=("--timings=$timing_report" --update-timings "${capped_args[@]}")
    if [[ -n "$bun_timing_source" && "$bun_sharded" = false ]]; then
      capped_args+=(--shard=1/1)
    fi
  elif [[ "$bun_update_timings" = true ]]; then
    capped_args+=(--update-timings)
  fi
}

if [[ "${BASH_SOURCE[0]}" = "$0" ]]; then
  bun_case_timeout_args "$@" || exit $?
  if [ "${#capped_args[@]}" -gt 0 ]; then printf '%s\0' "${capped_args[@]}"; fi
fi
