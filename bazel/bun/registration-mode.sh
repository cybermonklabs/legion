#!/usr/bin/env bash

bun_registration_unknown() {
  printf 'Bun registrations: UNKNOWN: %s\n' "$*" >&2
  return 2
}

bun_registration_mode() {
  local recorder=$TEST_SRCDIR/_main/bazel/bun/registrations.ts
  local state receipt status=0 arg option entry index=0 parallel=serial no_isolate=false mode=registrations
  local shard=false timings=false
  local -a bun_launch bun_args capped_args capture_args=() discovery_args=() operands=() selected=() worker_carrier=()
  if ! resolve_bun_command "$@" || ! bun_case_timeout_args "${bun_args[@]}"; then
    bun_registration_unknown 'could not resolve the Bun test command'
    return 2
  fi
  if [ ! -f "$recorder" ] || [ -z "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
    bun_registration_unknown 'missing recorder runfile or Bazel undeclared outputs directory'
    return 2
  fi
  if [ "${LEGION_BUN_REGISTRATION_DISCOVERY:-}" = 1 ]; then mode=discovery; fi
  receipt=$TEST_UNDECLARED_OUTPUTS_DIR/$mode.json
  if [ -e "$receipt" ] || [ -L "$receipt" ]; then
    bun_registration_unknown 'registration receipt path is not fresh'
    return 2
  fi
  state=$(mktemp -d "$TEST_TMPDIR/bun-registrations.XXXXXX") || {
    bun_registration_unknown 'could not create private registration directory'
    return 2
  }
  {
    if [ "${#bun_args[@]}" -gt 0 ]; then printf '%s\0' "${bun_args[@]}"; fi
  } > "$state/arguments" || return $?
  local LEGION_BUN_REGISTRATION_TIMEOUT=
  set -- "${capped_args[@]}"
  while [ "$#" -gt 0 ]; do
    arg=$1
    option=${arg%%=*}
    shift
    case "$option" in
      --update-timings) continue ;;
      --no-isolate) no_isolate=true; capture_args+=("$arg") ;;
      --changed)
        bun_registration_unknown '--changed requires a native Git dependency scan and is unsupported in recording mode'
        return 2
        ;;
      --parallel)
        if [ "$parallel" != serial ]; then
          bun_registration_unknown 'repeated --parallel flag is unsupported'
          return 2
        fi
        if [ "$arg" = --parallel ]; then
          if [[ "${1:-}" =~ ^[0-9]+$ ]]; then
            bun_registration_unknown 'separated numeric --parallel operand is unsupported'
            return 2
          fi
          parallel=worker
        elif [ "$arg" = --parallel=1 ]; then
          parallel=process
        elif [[ "${arg#*=}" =~ ^([2-9]|[1-9][0-9]{1,8})$ ]]; then
          parallel=worker
        else
          bun_registration_unknown "unsupported Bun parallel width: ${arg#*=}"
          return 2
        fi
        capture_args+=("$arg")
        ;;
      --timeout|-t|--test-name-pattern|--preload|-r|--require|--path-ignore-patterns|--timings|--shard|--seed|--max-concurrency|--parallel-delay|--env-file|--loader|--define|--conditions|--coverage-dir|--coverage-reporter|--concurrent-test-glob|--tsconfig-override)
        local -a flag=("$arg")
        if [[ "$arg" != *=* ]]; then
          if [ "$#" -eq 0 ]; then
            bun_registration_unknown "$arg is missing its operand"
            return 2
          fi
          flag+=("$1")
          shift
        fi
        case "$option" in
          --timeout) LEGION_BUN_REGISTRATION_TIMEOUT=${flag[1]:-${arg#*=}} ;;
          --shard) shard=true; discovery_args+=("${flag[@]}") ;;
          --timings) timings=true ;;
          --path-ignore-patterns|--loader) discovery_args+=("${flag[@]}") ;;
        esac
        if [ "$option" != --shard ] && [ "$option" != --path-ignore-patterns ]; then
          capture_args+=("${flag[@]}")
        fi
        ;;
      -*) capture_args+=("$arg") ;;
      *) operands+=("$arg") ;;
    esac
  done
  if $shard && $timings; then
    bun_registration_unknown '--shard with --timings has unsupported weighted selection'
    return 2
  fi

  local LEGION_BUN_REGISTRATION_DIR=$state
  local LEGION_BUN_REGISTRATION_ROOT=$ws
  local LEGION_BUN_REGISTRATION_CWD=$PWD
  local LEGION_BUN_REGISTRATION_ENTRY= LEGION_BUN_REGISTRATION_PROCESS_DIR= LEGION_BUN_REGISTRATION_CARRIER=
  local LEGION_BUN_REGISTRATION_DISCOVERY_LOG=$state/discovery-loads.jsonl
  export LEGION_BUN_REGISTRATION_DIR LEGION_BUN_REGISTRATION_ROOT LEGION_BUN_REGISTRATION_CWD
  export LEGION_BUN_REGISTRATION_TIMEOUT LEGION_BUN_REGISTRATION_DISCOVERY_LOG
  export LEGION_BUN_REGISTRATION_ENTRY LEGION_BUN_REGISTRATION_PROCESS_DIR LEGION_BUN_REGISTRATION_CARRIER
  (cd "$state" && "$bun" --no-env-file "$recorder" prepare "${operands[@]}") || return $?
  mapfile -d '' -t operands < "$state/discovery-args" || return $?

  trap '' TERM INT HUP
  (
    cd "$state/discovery${PWD#"$ws"}" || exit $?
    HOME="$state/discovery-home" env -u BUN_OPTIONS -u NODE_OPTIONS --default-signal=TERM,INT,HUP \
      "$bun" test --no-env-file "--config=$state/discovery.toml" "${discovery_args[@]}" \
      --pass-with-no-tests "${operands[@]}"
  ) > "$state/discovery.stdout" 2> "$state/discovery.stderr" || status=$?
  trap - TERM INT HUP
  if [ "$status" -ne 0 ]; then
    cat -- "$state/discovery.stdout" "$state/discovery.stderr" >&2
    bun_registration_unknown "native Bun discovery failed with status $status"
    return 2
  fi
  (cd "$state" && "$bun" --no-env-file "$recorder" select "$mode" "$no_isolate") || return $?
  if [ "$mode" = discovery ]; then
    bun_registration_publish "$state/discovery.json" "$receipt"
    return $?
  fi

  mapfile -d '' -t selected < "$state/entries" || return $?
  (cd "$state" && "$bun" --no-env-file "$recorder" prepare-capture) || return $?
  if [ "${#selected[@]}" -gt 1 ] && [ "$parallel" = worker ]; then
    LEGION_BUN_REGISTRATION_CARRIER=$state/worker-carrier.ts
    : > "$LEGION_BUN_REGISTRATION_CARRIER" || return $?
    worker_carrier=("$LEGION_BUN_REGISTRATION_CARRIER")
  fi

  for entry in "${selected[@]}"; do
    LEGION_BUN_REGISTRATION_ENTRY=$entry
    LEGION_BUN_REGISTRATION_PROCESS_DIR=$state/entry-$index
    mkdir -- "$LEGION_BUN_REGISTRATION_PROCESS_DIR" || return $?
    local report=$LEGION_BUN_REGISTRATION_PROCESS_DIR/junit.xml
    trap '' TERM INT HUP
    XML_OUTPUT_FILE="$report" env --default-signal=TERM,INT,HUP "${bun_launch[@]}" test \
      "${capture_args[@]}" --preload "$state/entry-ready.ts" \
      --pass-with-no-tests --reporter=junit "--reporter-outfile=$report" "$ws/$entry" "${worker_carrier[@]}" \
      2> "$LEGION_BUN_REGISTRATION_PROCESS_DIR/stderr" || status=$?
    trap - TERM INT HUP
    cat -- "$LEGION_BUN_REGISTRATION_PROCESS_DIR/stderr" >&2 || return $?
    if [ "$status" -ne 0 ]; then
      bun_registration_unknown "native Bun failed for $entry with status $status"
      return 2
    fi
    index=$((index + 1))
  done
  (cd "$state" && "$bun" --no-env-file "$recorder" finish "$parallel") || return $?
  bun_registration_publish "$state/registrations.json" "$receipt"
}

bun_registration_publish() {
  if ! mv -T -- "$1" "$2"; then
    bun_registration_unknown "could not publish ${2##*/}"
  fi
}
