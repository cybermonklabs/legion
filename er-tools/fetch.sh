#!/bin/sh
# fetch.sh <gs url> <file>
set -eu
b=${1#gs://}; o=${b#*/}; b=${b%%/*}
t=$(curl -sf -H 'Metadata-Flavor: Google' 'http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token' | sed 's/.*"access_token":"\([^"]*\)".*/\1/')
[ -n "$t" ]
printf 'header = "Authorization: Bearer %s"\n' "$t" | curl -sf -K - -o "$2" "https://storage.googleapis.com/storage/v1/b/$b/o/$(printf %s "$o" | sed 's#/#%2F#g')?alt=media"
