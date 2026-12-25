#!/bin/bash
set -u
cd /legion/scratch/tmp/impl8633s.xL862g/cc
stage() {
	local f=$1 name=$2 sha obj gen
	sha=$(sha256sum "$f" | cut -c1-64)
	obj="legion/INFRA-8633/cc3-$name-${sha:0:16}"
	timeout 1200 gcloud storage cp -q "$f" "gs://theorem-build-io/in/$obj" >/dev/null 2>&1 || return 1
	gen=$(timeout 600 gcloud storage objects describe "gs://theorem-build-io/in/$obj" --format='value(generation)') || return 1
	echo "$obj#$gen@$sha"
}
diffpin=$(stage change3.diff diff) || { echo "staging the diff failed"; exit 2; }
runpin=$(stage run3.sh run) || { echo "staging the runner failed"; exit 2; }
listpin=$(stage todo.txt list) || { echo "staging the list failed"; exit 2; }
echo "pins $diffpin $runpin $listpin"
bash "$LEGION_REMOTE_TEST" --ref 77ea9a21644927fb5e4f2dc673df0ac8a0bc9d6c --owner engineering --project infra-8633 \
	--class build-nosandbox-spot --cpus 7 --mem 16Gi --deadline 7200 \
	--out cc3.log --input "change.diff=$diffpin" --input "run.sh=$runpin" --input "controls.txt=$listpin" \
	--sh 'bash "$RT_INPUTS/run.sh"'
echo "exit $?"
