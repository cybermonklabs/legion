#!/usr/bin/env bash
# Runs INFRA-7125's file-level scope query at commit $1 against 4c2642ad on the build route,
# writing the runner's output to $2.runner.txt and its log to $2.log. Start it with nohup.
set -u
ref=${1:?commit}
out=${2:?output prefix}
"$TMPDIR/legion-remote-test.sh" --ref "$ref" \
  --second-ref 4c2642ada30957fca36ebe9f8eb4a63e134266ab \
  --class build-nosandbox-spot --cpus 8 --mem 16Gi --artifacts /work/results \
  --out "$out.log" \
  --sh "$(cat /legion/scratch/tmp/infra-7125-predecessors.GioVKH/scope-query.sh)" \
  > "$out.runner.txt" 2>&1
echo "exit=$?" >> "$out.runner.txt"
