#!/usr/bin/env bash
# endjob.sh <job> <run>: wait for the Job on the manager to end, copy its log from
# gs://theorem-build-io/out/legion/<run>/pod.log to jobs/<run>.pod.log, print the log's last line
# (the command's exit code) and the Job's conditions, and delete the Job on the manager.
set -u
S=/legion/scratch/tmp/infra5580-r40.oU6sw6
job=$1 run=$2
export KUBECONFIG=$TMPDIR/multikueue-kubeconfig
deadline=${3:-7800}
kubectl -n builds wait --for=condition=complete "job/$job" --timeout="${deadline}s" >/dev/null 2>&1 &
complete=$!
kubectl -n builds wait --for=condition=failed "job/$job" --timeout="${deadline}s" >/dev/null 2>&1 &
failed=$!
wait -n "$complete" "$failed"
kill "$complete" "$failed" 2>/dev/null
conds=$(kubectl -n builds get "job/$job" -o jsonpath='{range .status.conditions[?(@.status=="True")]}{.type} {end}' 2>&1)
gcloud storage cat "gs://theorem-build-io/out/legion/$run/pod.log" >"$S/jobs/$run.pod.log" 2>"$S/jobs/$run.cat.err"
echo "== $job $run conditions: $conds; log lines: $(wc -l <"$S/jobs/$run.pod.log"); last: $(tail -1 "$S/jobs/$run.pod.log")"
kubectl -n builds delete "job/$job" --wait=false >/dev/null 2>&1 || echo "could not delete job/$job on the manager"
