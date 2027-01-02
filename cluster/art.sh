#!/bin/bash
# usage: art.sh <log> <dir>: fetches the artifacts that the log names into <dir>
set -euo pipefail
o=$(grep -aoE 'stored as gs://[^,]+' "$1" | tail -1 | sed 's#stored as gs://##'); b=${o%%/*}; p=${o#*/}
mkdir -p "$2"; token=$(timeout 200 gcloud auth print-access-token 2>/dev/null)
printf 'header = "Authorization: Bearer %s"\n' "$token" | curl -sS --fail --max-time 120 -K - -o "$2/art.tar.gz" "https://storage.googleapis.com/storage/v1/b/$b/o/${p//\//%2F}?alt=media"
tar -xzf "$2/art.tar.gz" -C "$2"; find "$2" -type f
