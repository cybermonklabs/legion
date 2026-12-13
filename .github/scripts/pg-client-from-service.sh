#!/usr/bin/env bash
# Write pg_dump and pg_restore wrappers into <dir> that run the Postgres service container's own
# clients through `docker exec -i`, so storetest.Restore uses clients whose major version matches
# the service container's server rather than the runner image's older clients.
#
# Usage: pg-client-from-service.sh <container id> <dir>
set -euo pipefail

if [ "$#" -ne 2 ] || [ -z "$1" ] || [ -z "$2" ]; then
  echo "usage: $0 <container id> <dir>" >&2
  exit 2
fi

id=$1
dir=$2
mkdir -p "$dir"

for tool in pg_dump pg_restore; do
  wrapper="$dir/$tool"
  {
    echo '#!/usr/bin/env bash'
    printf 'exec docker exec -i %q %s "$@"\n' "$id" "$tool"
  } > "$wrapper"
  chmod +x "$wrapper"
done
