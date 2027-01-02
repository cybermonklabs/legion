#!/usr/bin/env bash
# job.sh <pushed commit> <shard> [<shard>]: those browser shards as a Bazel Job, up to three times where no Job was made
cd /legion/scratch/tmp; export RT_TURN_ARRIVED_NS=1798621000000000000; c=$1; shift; t=(); for n in "$@"; do t+=(--bazel "//packages/dispatch:e2e_full_shard_$n"); done
for try in 1 2 3; do
  env LEGION_REMOTE_TEST=/legion/scratch/tmp/el/combined-runner/legion-remote-test.sh rt-turn/rt-turn.sh --ref "$c" --project infra "${t[@]}" --class build-nosandbox --cpus 8 --mem 24Gi --deadline 7200; s=$?
  echo "TRY $try EXIT $s"; [ $s = 70 ] || break; sleep 60
done
echo "JOB EXIT $s"
