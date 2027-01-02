#!/usr/bin/env bash
# start-judge.sh <full commit of main> <log> <series.json>...: main's own open-docs-judge over each series, in a Job. Each series' verdict stands in the log.
set -u
commit=$1 log=$2; shift 2
d=$(mktemp -d); n=0
for s in "$@"; do n=$((n + 1)); cp "$s" "$d/series-$n.json" || exit 66; echo "series-$n is $s"; done
pack=$(tar -C "$d" -c . | gzip -9 | base64 -w0); rm -rf "$d"
((${#pack} < 100000)) || { echo "the series are too large for the command line: give them as an --input" >&2; exit 64; }
exec "${RUNNER:?}" --ref "$commit" --project "${PROJECT:?}" --cpus 4 --mem 8Gi --deadline 2400 --artifacts /work/out --out "$log" \
  --sh "d=\$(mktemp -d) && echo $pack | base64 -d | tar -xz -C \$d && mkdir -p /work/out && cd packages/envoy && go build -o \$d/loadgen ./loadtest && bad=0; for s in \$d/series-*.json; do n=\$(basename \$s .json); echo \"== \$n\"; \$d/loadgen open-docs-judge -series \$s -out /work/out/\$n || bad=1; done; exit \$bad"
