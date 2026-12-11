#!/usr/bin/env bash
# Probe the locally loaded candidate as the browser jobs run it. No registry is read or written.
set -euo pipefail
if [ "$#" -ne 1 ]; then
  echo 'usage: browser-image.sh <local-candidate>' >&2
  exit 2
fi
candidate=$1
docker run --rm --pull=never --user 1001 --ipc=host --init "$candidate" bash -euo pipefail -c '
  data=$(mktemp -d)
  trap '\''pg_ctl --pgdata="$data/pg" --wait stop >/dev/null 2>&1 || true; rm -rf "$data"'\'' EXIT
  initdb --pgdata="$data/pg" --auth=trust --username=postgres
  pg_ctl --pgdata="$data/pg" --log="$data/pg.log" --options="-c listen_addresses= -k $data" --wait start
  psql --host="$data" --username=postgres --dbname=postgres --set=ON_ERROR_STOP=1 \
    --command="CREATE EXTENSION vector" \
    --command="SELECT extname, extversion FROM pg_extension ORDER BY extname"
  pg_ctl --pgdata="$data/pg" --wait stop
  weed version
  for browser in chromium firefox webkit; do
    set -- /ms-playwright/"$browser"-*
    [ -d "$1" ] || { echo "::error::the image holds no /ms-playwright/$browser-* directory"; exit 1; }
    echo "$browser: $*"
  done
'
