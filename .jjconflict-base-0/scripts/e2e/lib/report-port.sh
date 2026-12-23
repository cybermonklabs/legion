# shellcheck shell=bash

report_port() {
  local _match
  _match=$(grep -m1 -oE -- "$2[0-9]+" "$1" 2>/dev/null) || return 1
  _match=${_match%%$'\n'*}
  printf '%s\n' "${_match##*[!0-9]}"
}

reported_port() {
  local _reported_port
  _reported_port=$(report_port "$1" "$2") || return 1
  printf -v "$3" '%s' "$_reported_port"
}
