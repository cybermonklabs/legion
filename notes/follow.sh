# usage: follow.sh <name> <run> <job> <pattern>; waits for a kept job's log and writes <name>.sum
D=/legion/scratch/tmp/fd; n=$1 R=$2 J=$3; K="kubectl --context $(kubectl config get-contexts -o name | grep multikueue | head -1) -n builds"; rm -f $D/$n.log
for _ in $(seq 1 90); do
  s=$($K get job $J -o jsonpath='{range .status.conditions[*]}{.type}={.status} {end}' 2>&1 | cut -c1-200)
  case "$s" in *Complete=True*|*Failed=True*|*NotFound*) for _ in 1 2 3 4 5; do gcloud storage cp -q gs://theorem-build-io/out/legion/$R/pod.log $D/$n.log 2>/dev/null && break; sleep 15; done; break;; esac
  sleep 30; done
echo "job: $s"; { echo "$R"; grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)' $D/$n.log | sed 's/  */ /g' | sort -u; grep -aE -- '--- FAIL: ' $D/$n.log | cut -c1-200 | head -12; } > $D/$n.sum; cat $D/$n.sum; bash $D/art.sh "$4" $n
