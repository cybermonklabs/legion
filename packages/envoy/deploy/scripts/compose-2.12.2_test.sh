# shellcheck shell=bash

make_test_compose() {
  local binary=$1 version=$2 wrapper=$3 log=${4:-}
  if [[ "$binary" != /* || ! -x "$binary" || "$("$binary" version --short)" != "$version" ]]; then
    printf 'expected the declared executable for Compose %s, got %s\n' "$version" "${binary:-no path}" >&2
    return 1
  fi
  {
    printf '%s\n' '#!/usr/bin/env bash' \
      '[[ ${1:-} == compose ]] || { printf "unexpected command outside Compose: %s\n" "$*" >&2; exit 2; }' \
      'shift'
    if [[ -n "$log" ]]; then
      printf 'printf "%%s\\n" "$*" >>%q\n' "$log"
    fi
    printf '%s\n' 'unset DOCKER_CONTEXT DOCKER_TLS_VERIFY DOCKER_CERT_PATH'
    printf 'DOCKER_CONFIG=%q DOCKER_HOST=%q exec %q "$@"\n' \
      "$wrapper.config" "unix://$wrapper.sock" "$binary"
  } >"$wrapper"
  chmod +x "$wrapper"
}
