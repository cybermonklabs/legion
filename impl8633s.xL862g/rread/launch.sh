#!/bin/bash
set -u
cd /legion/scratch/tmp/impl8633s.xL862g/rread
stage() {
	local f=$1 name=$2 sha obj gen
	sha=$(sha256sum "$f" | cut -c1-64)
	obj="legion/INFRA-8633/rread-$name-${sha:0:16}"
	timeout 1200 gcloud storage cp -q "$f" "gs://theorem-build-io/in/$obj" >/dev/null 2>&1 || return 1
	gen=$(timeout 600 gcloud storage objects describe "gs://theorem-build-io/in/$obj" --format='value(generation)') || return 1
	echo "$obj#$gen@$sha"
}
runpin=$(stage run.sh run) || { echo "staging the runner failed"; exit 2; }
diffpin=$(stage change.diff diff) || { echo "staging the diff failed"; exit 2; }
bash "$LEGION_REMOTE_TEST" --ref 77ea9a21644927fb5e4f2dc673df0ac8a0bc9d6c --owner engineering --project infra-8633 \
	--class build-nosandbox-spot --cpus 7 --mem 12Gi --deadline 5400 \
	--out rread.log --input "run.sh=$runpin" --input "change.diff=$diffpin" --sh 'bash "$RT_INPUTS/run.sh"'
echo "exit $?"
