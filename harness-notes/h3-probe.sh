#!/usr/bin/env bash
# probe.sh OUT [FILE] [SEED INDEXES]: runs listed scenarios, or one seed's sequences by index, at the wharness tree.
out=$(realpath -m "$1")
file=${2:+$(realpath -m "$2")}
rm -f "$out"
cd /legion/scratch/tmp/infra9352.r17/wharness/packages/pi-envoy || exit 1
PROBE_FILE=$file PROBE_SEED=$3 PROBE_INDEX=$4 PROBE_OUT=$out flock /legion/scratch/tmp/infra9352.bun.lock timeout 900 \
  bun test --timeout 50000 /legion/scratch/tmp/infra9352.r17/h3/probe/probe.test.ts 2>&1 | tail -1
bun -e 'const rows = (await Bun.file(process.argv[1]).text()).split("\n").filter(Boolean).map(JSON.parse); for (const r of rows) console.log(r.index, r.name, "\n   U", JSON.stringify([...new Set(r.unexplained.map((d) => d.at + ":" + d.field))]), "N", JSON.stringify([...new Set(r.named.map((d) => d.at + ":" + d.field + "=" + d.outcome))]));' "$out"
