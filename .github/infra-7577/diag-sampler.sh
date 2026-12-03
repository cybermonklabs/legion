#!/usr/bin/env bash
# The background sampler of an INFRA-7577 exposure. It loops until the runner ends the job.
#
# Usage: diag-sampler.sh <container> <dir>
#
#   container  the service container id (${{ job.services.postgres.id }})
#   dir        where the two files go (created when missing)
#
# Every 2 s it appends the service's connection count to <dir>/pg-connections.txt, one number per
# line, as the crash job's own sampler does (the peak report reads it).
#
# Every 10 s it reads the memory maps of every process in the container
# (`docker exec -u root <id> sh -c 'cat /proc/[0-9]*/maps'`) and appends one line to
# <dir>/pg-modules.txt for each shared object (`.so`) path it has not printed before:
#   <UTC time of the first sample that showed the path> <path>
# The file is the union of the objects the server's processes mapped, each with the time it first
# appeared, so a module loaded just before a crash shows as late.
#
# Start it with `nohup .github/infra-7577/diag-sampler.sh "$ID" "$DIR" >/dev/null 2>&1 &`.
set -u

container=${1:?the service container id}
dir=${2:?the directory for the sample files}

mkdir -p "$dir"
connections=$dir/pg-connections.txt
modules=$dir/pg-modules.txt
declare -A seen=()
next_modules=0

sample_modules() {
  local now path
  now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  while IFS= read -r path; do
    if [ -z "${seen[$path]:-}" ]; then
      seen[$path]=1
      printf '%s %s\n' "$now" "$path" >>"$modules"
    fi
  done < <(docker exec -u root "$container" sh -c 'cat /proc/[0-9]*/maps' 2>/dev/null | awk 'NF >= 6 && $6 ~ /^\// && $6 ~ /\.so(\.|$)/ { print $6 }' | sort -u)
}

while :; do
  docker exec "$container" psql -U postgres -Atc "select count(*) from pg_stat_activity" >>"$connections" 2>/dev/null
  if [ "$SECONDS" -ge "$next_modules" ]; then
    sample_modules
    next_modules=$((SECONDS + 10))
  fi
  sleep 2
done
