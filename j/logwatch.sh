#!/usr/bin/env bash
# usage: logwatch.sh <name>...   ends when one of the named runs has stored its pod.log in the bucket, or after 50 minutes; one curl at a time, no kubectl
cd /legion/scratch/tmp/fd-tester7; [ -p w/tick6 ] || mkfifo w/tick6; exec 8<>w/tick6
run() { local l; while IFS= read -r l; do [[ $l == *': job builds/'*'; run '* ]] && { RUN=${l##*; run }; return 0; }; done < "$1.out" 2>/dev/null; return 1; }
end=$((SECONDS+3000))
while [ $SECONDS -lt $end ]; do
  T=$(curl -sS -m 5 -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token); T=${T#*\"access_token\":\"}; T=${T%%\"*}; hit=
  for n in "$@"; do run "$n" || continue; c=$(curl -sS -m 15 -o /dev/null -w '%{http_code}' -H @<(printf 'Authorization: Bearer %s' "$T") "https://storage.googleapis.com/storage/v1/b/theorem-build-io/o/out%2Flegion%2F$RUN%2Fpod.log"); [ "$c" = 200 ] && { printf '%(%H:%M:%SZ)T %s has its log: run %s\n' -1 "$n" "$RUN"; hit=1; }; LAST="$n $RUN http=$c"; done
  [ -n "$hit" ] && exit 0
  read -r -t 30 -u 8
done
echo "50 minutes are over with no stored log; last read: $LAST"
