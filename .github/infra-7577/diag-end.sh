#!/usr/bin/env bash
# The end of the diagnostics every INFRA-7577 exposure carries: the server log, its verdict, and
# what a core and a BACKTRACE: block say. Run it after the tests, under `if: always()`.
#
# Usage: diag-end.sh <container> <dir> [job id]
#
#   container  the service container id (${{ job.services.postgres.id }})
#   dir        where the files go (created when missing)
#   job id     the `job=` the scanner prints (default: the run id and the job name)
#
# It does, in order, and tries each part even when an earlier one failed:
#   1. the server log: `docker logs --details <id> > <dir>/pg.log 2>&1`, then pg-log-scan.py over it
#      (diag-log.sh): the scanner's lines print, and go to <dir>/pg.scan.txt
#   2. where $PGDATA holds a `core.*`, or the log holds a `BACKTRACE:` line: installs gdb, binutils and
#      curl in the container, fetches and unpacks the dbgsym packages, and checks their build ids
#      against the image's postgres and llvmjit.so (diag-container.sh install; <dir>/diag-debug.txt)
#   3. for each core: gdb's `bt full`, `info sharedlibrary`, `p *TopTransactionResourceOwner` and
#      `p *CurrentResourceOwner` (<dir>/gdb-<core file name>.txt). A core stays in the container: this script copies none out
#   4. each BACKTRACE: block of the log, resolved to function, file and line from the dbgsym package
#      alone (bt-symbolize.py; <dir>/pg.symbolized.txt)
#
# The exit status is 1 when any part failed, and 0 otherwise, whatever the scanner's verdict is: the
# verdict is for stop-round.sh and the workflow to act on.
set -uo pipefail

container=${1:?the service container id}
dir=${2:?the directory for the files}
job_id=${3:-}

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
remote=/tmp/infra-7577-diag-container.sh
status=0

fail() {
  echo "diag-end: $*" >&2
  status=1
}

# debug_of <object>: the debug file diag-container.sh install printed for <object>.
debug_of() {
  awk -v object="$1" '$1 == "diag-debug:" && $2 == "object=" object { for (i = 3; i <= NF; i++) if ($i ~ /^debug=/) { sub(/^debug=/, "", $i); print $i } }' "$dir/diag-debug.txt"
}

mkdir -p "$dir"

echo "diag-end: the server log"
"$here/diag-log.sh" "$container" "$dir/pg.log" ${job_id:+"$job_id"} || fail "the log capture or its scan failed"

pgdata=$(docker exec "$container" printenv PGDATA) || fail "cannot read PGDATA in the container"
major=$(docker exec "$container" printenv PG_MAJOR) || fail "cannot read PG_MAJOR in the container"
cores=()
if [ -n "$pgdata" ]; then
  mapfile -t cores < <(docker exec -u root "$container" sh -c 'for f in "$1"/core.*; do [ -f "$f" ] && echo "$f"; done' _ "$pgdata")
fi
backtraces=$(grep -c 'BACKTRACE:' "$dir/pg.log")
echo "diag-end: ${#cores[@]} core file(s) in ${pgdata}, ${backtraces} BACKTRACE: line(s) in the log"

if [ "${#cores[@]}" -eq 0 ] && [ "$backtraces" -eq 0 ]; then
  exit "$status"
fi

docker cp "$here/diag-container.sh" "$container:$remote" || fail "cannot copy diag-container.sh into the container"
echo "diag-end: the debug tools and the dbgsym packages"
docker exec -u root "$container" bash "$remote" install | tee "$dir/diag-debug.txt"
if [ "${PIPESTATUS[0]}" -ne 0 ]; then
  fail "the debug tools or the dbgsym packages are not usable"
  exit "$status"
fi

for core in "${cores[@]}"; do
  echo "diag-end: gdb on ${core}"
  docker exec -u root "$container" bash "$remote" core "$core" | tee "$dir/gdb-$(basename -- "$core").txt"
  [ "${PIPESTATUS[0]}" -eq 0 ] || fail "gdb failed on ${core}"
done

if [ "$backtraces" -gt 0 ]; then
  echo "diag-end: the BACKTRACE: blocks, resolved from the dbgsym package"
  main_debug=$(debug_of "/usr/lib/postgresql/${major}/bin/postgres")
  objects=()
  while read -r path debug; do
    objects+=(--object "${path}=${debug}")
  done < <(awk '$1 == "diag-debug:" && $2 ~ /^object=.*\.so$/ { for (i = 3; i <= NF; i++) if ($i ~ /^debug=/) print substr($2, 8), substr($i, 7) }' "$dir/diag-debug.txt")
  python3 "$here/bt-symbolize.py" --server-log "$dir/pg.log" --container "$container" \
    --main-debug "$main_debug" "${objects[@]}" | tee "$dir/pg.symbolized.txt"
  [ "${PIPESTATUS[0]}" -eq 0 ] || fail "bt-symbolize.py failed"
fi

exit "$status"
