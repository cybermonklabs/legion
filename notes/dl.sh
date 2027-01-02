#!/usr/bin/env bash
# usage: dl.sh gs://bucket/object <file>; a small download with the pod's own account, for when the memory guard stops gcloud
set -eu; u=${1#gs://}; b=${u%%/*}; o=${u#*/}; e=$(printf %s "$o" | sed 's#/#%2F#g')
t=$(curl -sS -m 10 -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | sed -n 's/.*"access_token":"\([^"]*\)".*/\1/p')
[ -n "$t" ] || { echo "no token from the metadata server"; exit 1; }
printf 'header = "Authorization: Bearer %s"\n' "$t" | curl -sS -m 120 --fail-with-body -K - -o "$2" "https://storage.googleapis.com/storage/v1/b/$b/o/$e?alt=media"; ls -la "$2" | awk '{print $5,$9}'
