#!/usr/bin/env bash
set -euo pipefail

usage='usage: check.sh build|run|go-path'

refuse() {
  echo "architecture-check action: $*" >&2
  exit 2
}

require() {
  local name
  for name in "$@"; do
    [ -n "${!name:-}" ] || refuse "$name is not set"
  done
}

case "$#:${1:-}" in
  1:build | 1:run | 1:go-path) mode=$1 ;;
  *)
    echo "$usage" >&2
    exit 2
    ;;
esac

require GITHUB_ACTION_PATH

build() {
  bash "$GITHUB_ACTION_PATH/../../scripts/build-envoy-command.sh" \
    "$work/bin" "$work/mod" "$work/build" ./cmd/architecture-check
}

run() {
  require GITHUB_WORKSPACE GITHUB_OUTPUT ARCHITECTURE_CHECK_PATH ARCHITECTURE_CHECK_ALLOW_EMPTY
  case "$ARCHITECTURE_CHECK_PATH" in
    /*) dir=$ARCHITECTURE_CHECK_PATH ;;
    *) dir="$GITHUB_WORKSPACE/$ARCHITECTURE_CHECK_PATH" ;;
  esac
  case "$ARCHITECTURE_CHECK_ALLOW_EMPTY" in
    true) set -- --allow-empty "$dir" ;;
    false) set -- "$dir" ;;
    *) refuse "the input allow-empty must be 'true' or 'false'" ;;
  esac
  if [ -n "${ARCHITECTURE_CHECK_BINARY:-}" ]; then
    [ -f "$binary" ] && [ -x "$binary" ] || refuse "the input binary is not an executable file: $binary"
  else
    [ -x "$binary" ] || refuse "no command at $binary: run check.sh build first"
  fi
  mkdir -p "$work"

  local stdout="$work/stdout" status=0 line
  "$binary" "$@" > "$stdout" || status=$?
  cat "$stdout"
  local count_line='^architecture-check: .*: ([0-9]+) notes?, the set is (valid|refused)$'
  while IFS= read -r line || [ -n "$line" ]; do
    if [[ $line =~ $count_line ]]; then
      printf 'count=%s\n' "${BASH_REMATCH[1]}" >> "$GITHUB_OUTPUT"
      break
    fi
  done < "$stdout"
  exit "$status"
}

go_path() {
  local gomod="$GITHUB_ACTION_PATH/../../../packages/envoy/go.mod"
  [ -r "$gomod" ] || refuse "packages/envoy/go.mod not found"

  local want="" line
  while IFS= read -r line; do
    case "$line" in
      'toolchain go'[0-9]*)
        want="${line#toolchain }"
        break
        ;;
    esac
  done < "$gomod"
  if [ -z "$want" ]; then
    while IFS= read -r line; do
      case "$line" in
        'go '[0-9]*)
          want="go${line#go }"
          break
          ;;
      esac
    done < "$gomod"
  fi
  [ -n "$want" ] || refuse "could not read the go or toolchain line from packages/envoy/go.mod"

  case "$want" in
    go[0-9]*.[0-9]*.[0-9]*) ;;
    *) refuse "packages/envoy/go.mod names $want, which is not a full release (such as go1.27.0): path mode needs a full release" ;;
  esac

  local got
  got=$(GOTOOLCHAIN=local GOWORK=off GOENV=off go env GOVERSION) || refuse "go env GOVERSION failed"

  if [ "$got" != "$want" ]; then
    refuse "the Go on PATH is $got and packages/envoy/go.mod names $want: install $want before the action"
  fi
}

case "$mode" in
  go-path) go_path ;;
  *)
    require RUNNER_TEMP
    work="$RUNNER_TEMP/architecture-check"
    binary=${ARCHITECTURE_CHECK_BINARY:-"$work/bin/architecture-check"}
    "$mode"
    ;;
esac
