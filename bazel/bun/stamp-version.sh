#!/usr/bin/env bash
# The stamped half of bun_output (bazel/bun/defs.bzl): the two actions of a target with
# stamp_version_key in a build with --stamp. A build without --stamp, or a target without the
# attribute, runs output.sh alone, as an action that holds neither this script nor a status file.
#
#   stamp-version.sh read <stable-status.txt> <key> <value file>
#     Writes the value of <key>, read from Bazel's stable status file, and a newline to
#     <value file>. A key whose line holds no value, or that the file holds no line of, gives an
#     empty value: a build stamped by a status command that writes no plugin version
#     (bazel/go/contract-order-status.sh) still builds the targets its tests read, and an empty
#     value keeps the checkout's version, as scripts/e2e/lib/pack-plugin.sh does. It refuses only a
#     status file it cannot read.
#   stamp-version.sh run <value file> <output.sh> <output.sh's arguments>...
#     Runs output.sh with the value as the last argument of its command, which output.sh gives the
#     output directory after, so the command gets the value just before the output directory.
#
# The value goes through a file of its own so that the second action holds it and not the status
# file: stable-status.txt changes with every STABLE_ key a status command writes, and the action
# that holds it runs again whenever one does.
set -euo pipefail

me=stamp-version.sh
case ${1:-} in
read)
  [ $# -eq 4 ] || { echo "usage: $me read <stable-status.txt> <key> <value file>" >&2; exit 2; }
  status=$2 key=$3 value_file=$4
  if [ ! -r "$status" ] || [ ! -f "$status" ]; then
    echo "$me: cannot read the stable status file $status" >&2
    exit 2
  fi
  # Bazel writes each status line as its key, a space and its value.
  value=
  while IFS= read -r line || [ -n "$line" ]; do
    case $line in
    "$key") value= && break ;;
    "$key "*) value=${line#"$key "} && break ;;
    esac
  done <"$status"
  printf '%s\n' "$value" >"$value_file"
  ;;
run)
  [ $# -ge 3 ] || { echo "usage: $me run <value file> <output.sh> <output.sh's arguments>..." >&2; exit 2; }
  value_file=$2 output_sh=$3
  shift 3
  IFS= read -r value <"$value_file" || true
  exec "$output_sh" "$@" "$value"
  ;;
*)
  echo "usage: $me read <stable-status.txt> <key> <value file>, or $me run <value file> <output.sh> <output.sh's arguments>..." >&2
  exit 2
  ;;
esac
