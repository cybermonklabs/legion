B=legion/INFRA-8402.small-texts-loop; last=; end=$((SECONDS+5700))
env | grep -iE 'DATABASE|PG|NATS' | sed 's#:[^:@/]*@#:x@#' | cut -c1-160
while [ $SECONDS -lt $end ]; do
  if ! git fetch -q --depth 1 https://github.com/cybermonklabs/legion $B 2>/work/tmp/fetch.err; then echo "LOOP fetch: $(tail -1 /work/tmp/fetch.err)"; sleep 20; continue; fi
  h=$(git rev-parse FETCH_HEAD)
  if [ "$h" = "$last" ]; then sleep 6; continue; fi
  last=$h; git checkout -qf $h; echo "LOOP $h begins $(date -u +%T)"
  [ -f .job-stop ] && exit 0
  timeout 1700 bash .job.sh; echo "LOOP $h ends $? $(date -u +%T)"
done
