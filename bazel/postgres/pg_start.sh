# shellcheck shell=bash
# The start-up of each PostgreSQL 18 server the build starts from the pinned archive: pg_server.sh's,
# which serves the tests, and bazel/dispatch_seeded_template.sh's, which a Bazel action dumps.
# Sourced, it defines the three functions below and runs nothing.

# pg_pin_locales_and_timezone <who> <bin> <locales> <stub directory> pins the server's locales and
# timezone, or exits naming <who>. LOCPATH is <locales>, the pinned locale data, which holds
# en_US.utf8 and C.utf8 under each of their spellings; <stub directory>/locale, first on PATH, lists
# only those locales to initdb; and TZ is UTC, which the server's tree beside <bin> holds.
pg_pin_locales_and_timezone() {
  local who=$1 bin=$2 stub=$4 locale category
  export LOCPATH=$3
  for locale in en_US.utf8 en_US.UTF8 en_US.UTF-8 C.utf8 C.UTF8 C.UTF-8; do
    for category in LC_ADDRESS LC_COLLATE LC_CTYPE LC_IDENTIFICATION LC_MEASUREMENT \
      LC_MESSAGES/SYS_LC_MESSAGES LC_MONETARY LC_NAME LC_NUMERIC LC_PAPER LC_TELEPHONE LC_TIME; do
      if [ ! -r "$LOCPATH/$locale/$category" ]; then
        echo "$who: pinned locale file $locale/$category is unavailable" >&2
        exit 1
      fi
    done
  done
  mkdir -p "$stub"
  rm -f -- "$stub/locale"
  printf '%s\n' '#!/bin/sh' \
    '[ "$#" -eq 1 ] && [ "$1" = "-a" ] || exit 2' \
    "printf '%s\\n' C C.utf8 en_US.utf8 POSIX" >"$stub/locale"
  chmod 0555 "$stub/locale"
  if [ "$("$stub/locale" -a)" != "$(printf '%s\n' C C.utf8 en_US.utf8 POSIX)" ]; then
    echo "$who: cannot enumerate the pinned locales" >&2
    exit 1
  fi
  export PATH="$stub:$PATH"
  if [ ! -r "$bin/../share/timezone/UTC" ]; then
    echo "$who: the pinned server has no UTC timezone" >&2
    exit 1
  fi
  export TZ=UTC
}

# pg_initdb <bin> <data directory> [<flag>...] runs the tree's initdb into the data directory with
# the flags, a server's own authentication, before the flags every server takes.
pg_initdb() {
  local bin=$1 data=$2
  shift 2
  "$bin/initdb" -D "$data" "$@" -U postgres --auth-local=trust -c dynamic_shared_memory_type=mmap \
    -E UTF8 --locale=en_US.utf8 --no-sync --no-instructions
}

# pg_exec_server <bin> <data directory> <listen_addresses> <unix_socket_directories> [<option>...]
# replaces the shell with the tree's postgres on the data directory, with the settings every server
# takes and then the options, of which a later -c wins.
pg_exec_server() {
  local bin=$1 data=$2 listen=$3 sockets=$4
  shift 4
  exec "$bin/postgres" -D "$data" -c listen_addresses="$listen" -c unix_socket_directories="$sockets" \
    -c fsync=off -c full_page_writes=off -c synchronous_commit=off \
    -c max_connections=1255 -c max_prepared_transactions=10 -c shared_preload_libraries=pg_textsearch \
    -c pg_textsearch.compress_segments=off \
    -c backtrace_functions=ResourceOwnerEnlarge -c log_error_verbosity=verbose \
    "$@"
}
