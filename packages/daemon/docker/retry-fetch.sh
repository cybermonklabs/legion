#!/bin/sh

if "$@"; then
  exit 0
else
  printf 'retry-fetch: %s exited with status %d. The build retries the command once.\n' "$1" "$?" >&2
  exec "$@"
fi
