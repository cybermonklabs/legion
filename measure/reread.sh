#!/usr/bin/env bash
# One reading of runs measured before this commit, in a builds Job (legion-remote-test.sh --sh):
# each run's stored artifacts.tar.gz, read with this commit's measure/seed_sql.py and
# measure/read.py, one run at a time. Never merged.
#
# Usage: measure/reread.sh <out dir> <run id>...
#   Each run's reading goes to <out dir>/<run id>/ (reading.json, shapes.tsv, reading.txt).
set -euo pipefail

out=$1
shift
mkdir -p "$out"
python3 measure/seed_sql.py . "$out/seed-sql.json" > "$out/seed-sql.txt"
echo "commit $(git rev-parse HEAD)" | tee "$out/reread.txt"
echo "reader $(sha256sum measure/read.py)" | tee -a "$out/reread.txt"
for run in "$@"; do
  work=/work/reread/$run
  mkdir -p "$work" "$out/$run"
  token=$(curl -fsS -H 'Metadata-Flavor: Google' \
    "http://${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token" |
    python3 -c 'import json, sys; print(json.load(sys.stdin)["access_token"])')
  curl -fsS --retry 3 -o "$work/artifacts.tar.gz" -H @/dev/fd/3 \
    "https://storage.googleapis.com/storage/v1/b/theorem-build-io/o/out%2Flegion%2F$run%2Fartifacts.tar.gz?alt=media" 3<<EOF
Authorization: Bearer $token
EOF
  echo "$run artifacts $(sha256sum "$work/artifacts.tar.gz" | cut -d' ' -f1) $(stat -c %s "$work/artifacts.tar.gz") bytes" | tee -a "$out/reread.txt"
  tar xzf "$work/artifacts.tar.gz" -C "$work"
  rm "$work/artifacts.tar.gz"
  cp "$out/seed-sql.json" "$work/out/seed-sql.json"
  python3 measure/read.py "$work/out" "$out/$run/reading.json" --shapes "$out/$run/shapes.tsv" > "$out/$run/reading.txt" 2>&1 ||
    echo "$run reader exit $?" | tee -a "$out/reread.txt"
  rm -rf "$work"
done
