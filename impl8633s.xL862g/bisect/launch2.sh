#!/bin/bash
set -u
cd /legion/scratch/tmp/impl8633s.xL862g/bisect
sha=$(sha256sum run2.sh | cut -c1-64)
obj="legion/INFRA-8633/bisect2-run-${sha:0:16}"
timeout 1200 gcloud storage cp -q run2.sh "gs://theorem-build-io/in/$obj" >/dev/null 2>&1 || { echo "staging failed"; exit 2; }
gen=$(timeout 600 gcloud storage objects describe "gs://theorem-build-io/in/$obj" --format='value(generation)') || { echo "describe failed"; exit 2; }
bash "$LEGION_REMOTE_TEST" --ref 77ea9a21644927fb5e4f2dc673df0ac8a0bc9d6c --owner engineering --project infra-8633 \
	--class build-nosandbox-spot --cpus 7 --mem 12Gi --deadline 5400 \
	--out bisect2.log --input "run2.sh=$obj#$gen@$sha" --sh 'bash "$RT_INPUTS/run2.sh"'
echo "exit $?"
