#!/usr/bin/env bash
# usage: job.sh <name> <script> ; runs the script at er-wt's HEAD, unpacks the artifacts; starts again where the Job never ran
set -u
head=${REF:-$(git -C "${CHECKOUT:-/legion/scratch/tmp/er-wt}" rev-parse HEAD)}
out=/legion/scratch/tmp/er-tools/out-$1; mkdir -p "$out"
for _ in 1 2 3 4 5; do
  : > "$out/log"
  timeout 3000 "$LEGION_REMOTE_TEST" --ref "$head" --mem 8Gi --cpus 7 --out "$out/log" --artifacts /work/out --sh "$(cat "$2")" > "$out/client" 2>&1
  code=$?; [ "$code" = 70 ] && ! grep -q 'runs the test' "$out/client" && sleep 5 && continue
  break
done
echo "exit $code at $head"; grep -a -o 'gs://[^ ]*artifacts.tar.gz' "$out/log" "$out/client" | sort -u | tail -2
