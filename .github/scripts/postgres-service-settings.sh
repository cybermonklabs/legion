#!/usr/bin/env bash
set -euo pipefail

settings=(fsync=off full_page_writes=off synchronous_commit=off max_connections=1255 max_prepared_transactions=10 shared_preload_libraries=pg_textsearch pg_textsearch.compress_segments=off)

if [ "$#" -ne 1 ] || [ "$1" != --command ]; then
  echo "postgres-service-settings.sh takes --command alone and prints the command line of CI's PostgreSQL servers, postgres -c <setting> ...; it was given: $*" >&2
  exit 1
fi
line=postgres
for setting in "${settings[@]}"; do
  line+=" -c $setting"
done
echo "$line"
