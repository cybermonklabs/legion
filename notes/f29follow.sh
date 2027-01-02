D=/legion/scratch/tmp/fd; R=20270102T050232Z-783096936b74-39c8; J=legion-rt-tvf8d; K="kubectl --context $(kubectl config get-contexts -o name | grep multikueue | head -1) -n builds"
for _ in $(seq 1 110); do
  s=$($K get job $J -o jsonpath='{range .status.conditions[*]}{.type}={.status}:{.reason} {end}{.status.active}' 2>&1 | cut -c1-200)
  if gcloud storage cp -q gs://theorem-build-io/out/legion/$R/pod.log $D/f29.log 2>/dev/null; then break; fi
  case "$s" in *Complete=True*|*Failed=True*) sleep 30; gcloud storage cp -q gs://theorem-build-io/out/legion/$R/pod.log $D/f29.log 2>/dev/null; break;; esac
  sleep 45; done
echo "job: $s"; { echo "$R"; grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)' $D/f29.log | sed 's/  */ /g' | sort -u; grep -aE -- '--- FAIL: ' $D/f29.log | cut -c1-200 | head -12; } > $D/f29.sum; cat $D/f29.sum
bash $D/art.sh 'AccessExclusiveLockOnAHeld|ALockFormWaits|LateParentsInsert|DroppedMarks' f29
