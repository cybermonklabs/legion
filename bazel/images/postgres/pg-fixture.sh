#!/bin/sh
set -eu

case ${1:-} in
  -*) set -- postgres "$@" ;;
  '') set -- postgres ;;
esac
if [ "$1" = postgres ]; then
  shift
  set -- postgres -c 'listen_addresses=*' -c unix_socket_directories=/var/run/postgresql,/tmp \
    -c shared_preload_libraries=pg_textsearch "$@"
fi
exec /usr/local/bin/docker-entrypoint.sh "$@"
