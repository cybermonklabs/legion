#!/usr/bin/env bash

bun_registration_unknown() {
  printf 'Bun registrations: UNKNOWN: %s\n' "$*" >&2
  return 2
}

bun_registration_mode() {
  local recorder=$TEST_SRCDIR/_main/bazel/bun/registrations.ts
  local state receipt report status=0 arg selection_mode=unfiltered
  local -a bun_launch bun_args capped_args registration_args=() operands=()
  if ! resolve_bun_command "$@" || ! bun_case_timeout_args "${bun_args[@]}"; then
    bun_registration_unknown 'could not resolve the Bun test command'
    return 2
  fi
  if [ ! -f "$recorder" ] || [ -z "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
    bun_registration_unknown 'missing recorder runfile or Bazel undeclared outputs directory'
    return 2
  fi
  receipt=$TEST_UNDECLARED_OUTPUTS_DIR/registrations.json
  if [ -e "$receipt" ] || [ -L "$receipt" ]; then
    bun_registration_unknown 'registration receipt path is not fresh'
    return 2
  fi
  state=$(mktemp -d "$TEST_TMPDIR/bun-registrations.XXXXXX") || {
    bun_registration_unknown 'could not create private registration directory'
    return 2
  }
  report=$state/junit.xml
  local LEGION_BUN_REGISTRATION_TIMEOUT=
  set -- "${bun_args[@]}"
  while [ "$#" -gt 0 ]; do
    arg=$1
    shift
    case "${arg%%=*}" in
      --path-ignore-patterns|--shard|--changed)
        selection_mode=filtered
        ;;&
      --update-timings) continue ;;
      --timeout)
        if [[ "$arg" = *=* ]]; then
          LEGION_BUN_REGISTRATION_TIMEOUT=${arg#*=}
        else
          LEGION_BUN_REGISTRATION_TIMEOUT=$1
          registration_args+=("$arg" "$1")
          shift
          continue
        fi
        ;;
      --changed)
        registration_args+=("$arg")
        continue
        ;;
      -t|--test-name-pattern|--preload|-r|--require|--path-ignore-patterns|--timings|--shard|--seed|--max-concurrency|--parallel-delay|--env-file)
        if [[ "$arg" != *=* ]]; then
          if [ "$#" -eq 0 ]; then
            bun_registration_unknown "$arg is missing its operand"
            return 2
          fi
          registration_args+=("$arg" "$1")
          shift
          continue
        fi
        ;;
      -*) ;;
      *) operands+=("$arg") ;;
    esac
    registration_args+=("$arg")
  done

  local LEGION_BUN_REGISTRATION_DIR=$state
  local LEGION_BUN_REGISTRATION_ROOT=$ws
  local LEGION_BUN_REGISTRATION_CWD=$PWD
  export LEGION_BUN_REGISTRATION_DIR LEGION_BUN_REGISTRATION_ROOT LEGION_BUN_REGISTRATION_CWD
  export LEGION_BUN_REGISTRATION_TIMEOUT
  (cd "$state" && "$bun" --no-env-file "$recorder" prepare "$selection_mode" "${operands[@]}") || return $?

  trap '' TERM INT HUP
  XML_OUTPUT_FILE="$report" env --default-signal=TERM,INT,HUP "${bun_launch[@]}" test \
    "${registration_args[@]}" --pass-with-no-tests --reporter=junit "--reporter-outfile=$report" \
    2> "$state/stderr" || status=$?
  trap - TERM INT HUP
  cat -- "$state/stderr" >&2
  if [ "$status" -ne 0 ]; then
    bun_registration_unknown "native Bun failed with status $status"
    return 2
  fi
  if [ "$tmpdir_left_empty" = true ] && [ -n "$(ls -A "$run_tmpdir/")" ]; then
    bun_registration_unknown 'native Bun left files in its TMPDIR'
    return 2
  fi
  (cd "$state" && "$bun" --no-env-file "$recorder" finish) || return $?
  if [ -f "$report" ] && ! mv -fT -- "$report" "$XML_OUTPUT_FILE"; then
    bun_registration_unknown 'could not retain the native JUnit report'
    return 2
  fi
  if ! mv -T -- "$state/registrations.json" "$receipt"; then
    bun_registration_unknown 'could not publish the registration receipt'
    return 2
  fi
}
