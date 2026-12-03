#!/usr/bin/env bash
# Capture a CI Postgres service's log and run the scanner over the captured file.
#
# Usage: diag-log.sh <container> <log file> [job id]
#
#   container  the service container id (${{ job.services.postgres.id }})
#   log file   where the log goes; the scanner's lines go to the same name with `.log` replaced by
#              `.scan.txt` (pg.log -> pg.scan.txt)
#   job id     the `job=` the scanner prints (default: the run id and the job name)
#
# The capture is `docker logs --details <id> > <file> 2>&1`. It prints how many lines it read
# and then the scanner's lines (`pg-log-scan: job=... server=... verdict=...`), whatever the
# verdict: the exit status says only that the capture and the scan ran. PG_LOG_SCAN names another
# scanner than pg-log-scan.py beside this file.
set -euo pipefail

container=${1:?the service container id}
log=${2:?the file for the server log}
job_id=${3:-${GITHUB_RUN_ID:-local}-${GITHUB_JOB:-job}}

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
scanner=${PG_LOG_SCAN:-$here/pg-log-scan.py}
scan=${log%.log}.scan.txt

mkdir -p "$(dirname -- "$log")"
docker logs --details "$container" >"$log" 2>&1
echo "diag-log: ${log}: $(wc -l <"$log") lines, $(wc -c <"$log") bytes"
python3 "$scanner" --server-log "$log" --job-id "$job_id" --server-name postgres >"$scan"
cat "$scan"
