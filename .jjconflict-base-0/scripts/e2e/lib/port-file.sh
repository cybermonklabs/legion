# shellcheck shell=bash

port_file_seconds=30

read_port_file() {
  local _port_file=$1 _port_pid=$2 _port_var=$3 _port_value _port_poll
  for ((_port_poll = 0; _port_poll < port_file_seconds * 10; _port_poll++)); do
    if [ -s "$_port_file" ]; then
      read -r _port_value <"$_port_file"
      printf -v "$_port_var" '%s' "$_port_value"
      return 0
    fi
    kill -0 "$_port_pid" 2>/dev/null || return 1
    sleep 0.1
  done
  return 2
}
