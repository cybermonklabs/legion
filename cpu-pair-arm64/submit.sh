#!/usr/bin/env bash
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
runner=/legion/scratch/tmp/l3830-impl.GZdSuF/legion-remote-test.sh
: "${TMPDIR:?set TMPDIR to private scratch before submission}"
: "${CPU_PAIR_BUCKET:?set CPU_PAIR_BUCKET to the existing runner input/output bucket}"
prefix=${CPU_PAIR_PREFIX:-linux/LINUX-3830/cpu-pair-arm64-$(date -u +%Y%m%dT%H%M%SZ)-$$}
work=$(mktemp -d "$TMPDIR/cpu-pair-arm64-submit.XXXXXX")
inputs=()
for name in run.sh pair.py manifest.json; do
  object="$prefix/$name"
  sum=$(sha256sum "$here/$name")
  sum=${sum%% *}
  gcloud storage cp "$here/$name" "gs://$CPU_PAIR_BUCKET/in/$object"
  metadata="$work/$name.metadata.json"
  gcloud storage objects describe "gs://$CPU_PAIR_BUCKET/in/$object" --format=json > "$metadata"
  generation=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["generation"])' "$metadata")
  inputs+=(--input "$name=$object#$generation@$sum")
  printf '%s\t%s\t%s\t%s\n' "$name" "$object" "$generation" "$sum" >> "$work/input-pins.tsv"
done
cp "$work/input-pins.tsv" "$here/submitted-input-pins.tsv"
printf 'Pinned input receipt: %s\n' "$here/submitted-input-pins.tsv"
exec bash "$runner" \
  --ref 9828ae9e0bdac3e41ee31aaa328295352b876ea6 \
  --second-ref bd820770ac4475b2a67483b2efa509722a8e97ec \
  --arch arm64 --namespace builds-linux --project linux \
  --cpus 2 --mem 8Gi --work-disk 30Gi --deadline 7200 --expect-secs 1800 \
  --title 'LINUX-3830 two unresolved CPU leaves, exact base/head native ARM64 pair' \
  --artifacts /work/tmp/cpu-pair-arm64-out \
  --out "$here/cpu-pair-arm64.client.log" \
  "${inputs[@]}" \
  --sh 'bash "$RT_INPUTS/run.sh"'
