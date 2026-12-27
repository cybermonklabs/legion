#!/usr/bin/env bash
set -euo pipefail

client_image=${PG_DUMP_IMAGE:-}
# shellcheck source=SCRIPTDIR/autodeploy.sh
. "$(dirname "${BASH_SOURCE[0]}")/autodeploy.sh"

usage() {
  printf 'usage: %s token-check | schema | dump | health <url> | sign-in <origin> <url> | compose-refusal <file> <status> <command>\n' "$0" >&2
  exit 2
}

split_database_url() {
  local database_url
  IFS= read -r database_url || true
  if ! database_url_split "$database_url"; then
    printf 'DATABASE_URL is not in the one form the deployer accepts, the only one in which it can keep the password off its database clients'"'"' process arguments; see packages/envoy/deploy/README.md, "Auto-deployer"\n' >&2
    exit 1
  fi
}

case "${1:-} $#" in
  "token-check 1")
    refusal=$(dispatch_token_refusal)
    if [[ -n "$refusal" ]]; then
      printf '%s\n' "$refusal" >&2
      exit 1
    fi
    ;;
  "schema 1")
    split_database_url
    schema_applied
    ;;
  "dump 1")
    split_database_url
    if [[ -z "$client_image" ]]; then
      # shellcheck disable=SC2016 # $DATABASE_URL expands in the container's shell, from its environment
      server=$(pg_client 60 'psql -X -q -At -c "show server_version_num" "$DATABASE_URL"')
      if ((server / 10000 > 16)); then
        PG_DUMP_IMAGE="postgres:$((server / 10000))-alpine"
      fi
    fi
    # shellcheck disable=SC2016 # as above
    pg_client 0 'pg_dump -Fc "$DATABASE_URL"'
    ;;
  "health 2")
    wait_for_health "$2"
    ;;
  "sign-in 3")
    oauth_redirect_uri "$2" "$3"
    ;;
  "compose-refusal 4")
    compose_refusal "$2" "$3" "$4"
    ;;
  *) usage ;;
esac
