#!/usr/bin/env bash
# The Bazel launcher sources this; a direct CI step reads its NUL-separated argv.
# Nothing here resolves a package script or changes Bun's default unless it has
# an explicit --timeout. The post-run checker does not inherit the native timer.
# The flag lists below are those of bazel/casecap/bun_timeouts.py, the flags of pinned
# Bun 1.4.4's `bun test`; its test holds them equal, so that the timeout ratchet and the
# test inventory read each word as Bun gets it from here.
bun_case_timeout_args() {
  local arg flag timeout=5000 explicit=false
  capped_args=()
  while [ "$#" -gt 0 ]; do
    arg=$1
    shift
    flag=${arg%%=*}
    # Bun reads `-` alone as a filter.
    if [ "$arg" = - ]; then flag=; fi
    case "$flag" in
      # FLAGS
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
      # VALUE_FLAGS: each takes the next word, whatever it is, as its value where no `=` gives one.
      --conditions|--console-depth|--coverage-dir|--coverage-reporter|--cpu-prof-dir|--cpu-prof-interval|\
      --cpu-prof-name|--cron-period|--cron-title|-d|--define|--disable-warning|--dns-result-order|--drop|-e|\
      --env-file|--eval|--extension-order|--feature|--fetch-preconnect|--heap-prof-dir|--heap-prof-interval|\
      --heap-prof-name|--import|--install|--jsx-factory|--jsx-fragment|--jsx-import-source|--jsx-runtime|-l|\
      --loader|--main-fields|--max-concurrency|--max-http-header-size|-p|--parallel-delay|\
      --path-ignore-patterns|--port|--preload|--print|-r|--redirect-warnings|--require|--seed|--shard|-t|\
      --test-name-pattern|--timings|--title|--tsconfig-override|--unhandled-rejections|--user-agent|\
      --watch-kill-signal)
        capped_args+=("$arg")
        if [[ "$arg" != *=* ]]; then
          [ "$#" -gt 0 ] || { printf 'Bun case cap: %s requires a value\n' "$arg" >&2; return 2; }
          capped_args+=("$1")
          shift
        fi ;;
      # PLAIN_FLAGS: each takes no value.
      --check|--concurrent|--coverage|--cpu-prof|--cpu-prof-md|--experimental-http2-fetch|\
      --experimental-http3-fetch|--experimental-stream-iter|--expose-gc|-h|--heap-prof|--heap-prof-md|--help|\
      --hot|-i|--if-present|--ignore-dce-annotations|--insecure-http-parser|--interactive|--isolate|\
      --jsx-side-effects|--no-addons|--no-clear-screen|--no-deprecation|--no-env-file|--no-ffi-cc|\
      --no-install|--no-isolate|--no-macros|--no-orphans|--no-warnings|--only|--only-failures|\
      --pass-with-no-tests|--pending-deprecation|--prefer-latest|--prefer-offline|--preserve-symlinks|\
      --preserve-symlinks-main|--randomize|--redis-preconnect|--smol|--sql-preconnect|--throw-deprecation|\
      --tls-max-v1.2|--tls-max-v1.3|--tls-min-v1.0|--tls-min-v1.1|--tls-min-v1.2|--tls-min-v1.3|--todo|\
      --trace-deprecation|--trace-warnings|-u|--update-snapshots|--update-timings|--use-bundled-ca|\
      --use-openssl-ca|--use-system-ca|--watch|--zero-fill-buffers)
        [[ "$arg" != *=* ]] || { printf 'Bun case cap: %s takes no value\n' "$arg" >&2; return 2; }
        capped_args+=("$arg") ;;
      # EQUALS_FLAGS: each takes a value only after `=`.
      --bail|--changed|--inspect|--inspect-brk|--inspect-wait|--parallel)
        capped_args+=("$arg") ;;
      -*)
        printf "Bun case cap: %s is no flag that Bun 1.4.4's bun test reads, so a capped Bun run refuses it\n" "$arg" >&2
        return 2 ;;
      *) capped_args+=("$arg") ;;
    esac
  done
  if ((timeout > 60000)); then timeout=60000; fi
  if [ "$explicit" = true ]; then capped_args+=("--timeout=$timeout"); fi
}

if [[ "${BASH_SOURCE[0]}" = "$0" ]]; then
  bun_case_timeout_args "$@" || exit $?
  if [ "${#capped_args[@]}" -gt 0 ]; then printf '%s\0' "${capped_args[@]}"; fi
fi
