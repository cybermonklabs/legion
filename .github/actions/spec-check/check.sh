#!/usr/bin/env bash
set -euo pipefail

usage='usage: check.sh build|run'

refuse() {
  echo "spec-check action: $*" >&2
  exit 2
}

require() {
  local name
  for name in "$@"; do
    [ -n "${!name:-}" ] || refuse "$name is not set"
  done
}

case "$#:${1:-}" in
  1:build | 1:run) mode=$1 ;;
  *)
    echo "$usage" >&2
    exit 2
    ;;
esac

require GITHUB_ACTION_PATH RUNNER_TEMP
work="$RUNNER_TEMP/spec-check"
binary=${SPEC_CHECK_BINARY:-"$work/bin/spec-check"}

build() {
  bash "$GITHUB_ACTION_PATH/../../scripts/build-envoy-command.sh" \
    "$work/bin" "$work/mod" "$work/build" ./cmd/spec-check
}

run() {
  require GITHUB_WORKSPACE GITHUB_OUTPUT SPEC_CHECK_PATH SPEC_CHECK_ALLOW_EMPTY
  case "$SPEC_CHECK_PATH" in
    /*) dir=$SPEC_CHECK_PATH ;;
    *) dir="$GITHUB_WORKSPACE/$SPEC_CHECK_PATH" ;;
  esac
  case "$SPEC_CHECK_ALLOW_EMPTY" in
    true) set -- tree --dir "$dir" --allow-empty ;;
    false) set -- tree --dir "$dir" ;;
    *) refuse "the input allow-empty must be 'true' or 'false'" ;;
  esac
  if [ -n "${SPEC_CHECK_BINARY:-}" ]; then
    [ -f "$binary" ] && [ -x "$binary" ] || refuse "the input binary is not an executable file: $binary"
  else
    [ -x "$binary" ] || refuse "no command at $binary: run check.sh build first"
  fi
  mkdir -p "$work"

  local stdout="$work/stdout" status=0 line
  "$binary" "$@" > "$stdout" || status=$?
  cat "$stdout"
  local count_line='^spec-check: .*: ([0-9]+) statements?, [0-9]+ checks?, [0-9]+ components?, [0-9]+ interfaces?, [0-9]+ terms?; the tree is (valid|refused|empty)$'
  while IFS= read -r line || [ -n "$line" ]; do
    if [[ $line =~ $count_line ]]; then
      printf 'count=%s\n' "${BASH_REMATCH[1]}" >> "$GITHUB_OUTPUT"
      break
    fi
  done < "$stdout"
  exit "$status"
}

"$mode"
