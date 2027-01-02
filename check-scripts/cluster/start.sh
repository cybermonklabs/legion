#!/usr/bin/env bash
# start.sh <new full sha> <old full sha> <log file> ["<round> <case>" ...]: build both, seed once, run the cases on the old and the new build in turn, all on one machine of the build cluster
set -euo pipefail
new=$1 old=$2 log=$3; shift 3
here=$(cd "$(dirname "$0")" && pwd)
pack=$(tar czf - -C "$here/proof" --exclude='*.env' . | base64 -w0)
cases=$(printf '%s\n' "$@")
exec "$LEGION_REMOTE_TEST" --ref "$new" --second-ref "$old" --sh "set -e; P=/work/tmp/p; mkdir -p \$P/out; export LEGION_TREE=\$PWD; export CASES='$cases'; echo $pack | base64 -d | tar xz -C \$P; /work/bin/rt-npm-cache bun install --frozen-lockfile | tail -2; (cd \"\$RT_SECOND_ROOT\" && /work/bin/rt-npm-cache bun install --frozen-lockfile | tail -2); ln -s \$PWD/packages/dispatch/node_modules/@playwright/test \$P/playwright; bash \$P/all.sh" \
  --browser --request-limits --class ${CLASS:-build-timing-c4d} --cpus 6 --mem 16Gi --shm 2Gi --postgres-cpus 2 --deadline ${DEADLINE:-14400} --artifacts /work/tmp/p/out --out "$log"
